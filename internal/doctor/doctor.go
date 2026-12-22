// Package doctor is the doctor command: it checks that an installed engine and
// all it needs are in place and work.
package doctor

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/fetch"
	"github.com/bithyte/stt-relay/internal/lock"
)

const (
	ffmpegWait  = 30 * time.Second // for ffmpeg -version
	outputLines = 20               // of the engine's output, quoted if the self-test fails
)

var errNotRun = errors.New("not run")

// Run checks what c needs and writes a line per check to out, "ok" or "FAIL".
// It returns an error if a check failed, or ctx's error if that ended the run.
// Models are looked up in models by file name. A dir that fails its check has
// nothing run from it.
func Run(ctx context.Context, c config.Config, models []lock.Model, out io.Writer) error {
	r := &report{ctx: ctx, out: out}

	engineDetail, engineErr := c.EngineDir, checkDir("engine_dir", c.EngineDir)
	if engineErr == nil {
		engineDetail, engineErr = checkBinary(c)
	}
	r.check("engine files", engineDetail, engineErr)
	ffmpegErr := checkDir("ffmpeg_dir", c.FFmpegDir)
	r.check("ffmpeg files", c.FFmpegDir, ffmpegErr)

	detail, err := checkModel(ctx, "model", c.Model, models)
	r.check("model", detail, err)
	if c.Engine == "whisper" && c.Whisper.VAD {
		detail, err = checkModel(ctx, "vad_model", c.VADModel, models)
		r.check("VAD model", detail, err)
	}

	if ffmpegErr != nil {
		r.check("ffmpeg", "", fmt.Errorf("%w, the ffmpeg files failed their check", errNotRun))
	} else {
		detail, err = checkFFmpeg(ctx, c)
		r.check("ffmpeg", detail, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	r.checkEngine(c, engineErr, ffmpegErr)
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.failed > 0 {
		return fmt.Errorf("%d of the checks failed", r.failed)
	}
	return nil
}

// report writes the lines and counts the failed ones.
type report struct {
	ctx    context.Context
	out    io.Writer
	failed int
}

// check writes the line of one check: detail if err is nil, else err. A check
// that ctx cut short says nothing.
func (r *report) check(name, detail string, err error) {
	status, text := "ok  ", detail
	if err != nil {
		if r.ctx.Err() != nil {
			return
		}
		r.failed++
		status, text = "FAIL", err.Error()
	}
	// What an error quotes is indented, to tell it from the checks.
	text = strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n     ")
	fmt.Fprintf(r.out, "%s %s: %s\n", status, name, text)
}

// checkEngine starts the engine and, with it, checks the GPU and transcribes a
// second of silence.
func (r *report) checkEngine(c config.Config, engineErr, ffmpegErr error) {
	output := &tail{}
	var p *engine.Process
	var err error
	if engineErr != nil {
		err = fmt.Errorf("%w, the engine files failed their check", errNotRun)
	} else {
		var notOnPath []string
		if ffmpegErr != nil {
			// The engine may run ffmpeg as it starts.
			notOnPath = []string{c.FFmpegDir}
		}
		p, err = engine.Start(r.ctx, c, output, notOnPath...)
	}
	if err != nil {
		if ffmpegErr != nil && engineErr == nil {
			err = fmt.Errorf("started without ffmpeg_dir, which failed its check: %w", err)
		}
		r.check("engine start", "", err)
		notStarted := fmt.Errorf("%w, the engine didn't start", errNotRun)
		r.check("gpu", "", notStarted)
		r.check("self-test", "", notStarted)
		return
	}
	defer p.Stop()
	r.check("engine start", c.EngineBin, nil)

	detail, err := checkGPU(c, p.GPU())
	r.check("gpu", detail, err)

	if ffmpegErr != nil {
		r.check("self-test", "", fmt.Errorf("%w, the ffmpeg files failed their check", errNotRun))
		return
	}
	err = selfTest(r.ctx, p)
	if err != nil {
		p.Stop() // then output is complete, and nobody writes to it
		if len(output.lines) > 0 {
			err = fmt.Errorf("%w\nthe engine's last output:\n%s", err, strings.Join(output.lines, ""))
		}
	}
	r.check("self-test", "transcribed 1 s of silence", err)
}

// checkDir verifies an installed dir against its manifest. key is its name in
// the config.
func checkDir(key, dir string) error {
	if dir == "" {
		return fmt.Errorf("the config has no %s, run install again", key)
	}
	switch _, err := os.Stat(dir); {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s doesn't exist, run install again", dir)
	case err != nil:
		return err
	}
	// Without its manifest or a listed file, the dir has to go too: install
	// doesn't write into one.
	if err := fetch.Verify(dir); err != nil {
		return fmt.Errorf("%w; remove %s and run install again", err, dir)
	}
	return nil
}

// checkBinary checks that engine_bin, which is what gets run, is one of the
// files that engine_dir's check covered. One outside that dir is the user's own
// build, which detail says.
func checkBinary(c config.Config) (detail string, err error) {
	bin, err := os.Stat(c.EngineBin)
	if err != nil {
		return "", fmt.Errorf("the engine binary: %w; remove %s and run install again", err, c.EngineDir)
	}
	files, err := fetch.Files(c.EngineDir)
	if err != nil {
		return "", err
	}
	for _, file := range files {
		if fi, err := os.Stat(file); err == nil && os.SameFile(fi, bin) {
			return c.EngineDir, nil
		}
	}
	inside, err := isInside(c.EngineBin, c.EngineDir)
	if err != nil {
		return "", err
	}
	if inside {
		return "", fmt.Errorf("engine_bin %s is in %s but isn't in its manifest; remove the dir and run install again",
			c.EngineBin, c.EngineDir)
	}
	return fmt.Sprintf("%s; engine_bin %s is outside it and wasn't verified", c.EngineDir, c.EngineBin), nil
}

// isInside reports whether path is somewhere below dir, by whatever names the
// two are reached.
func isInside(path, dir string) (bool, error) {
	want, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	if path, err = filepath.Abs(path); err != nil {
		return false, err
	}
	for {
		parent := filepath.Dir(path)
		if parent == path {
			return false, nil
		}
		path = parent
		if fi, err := os.Stat(path); err == nil && os.SameFile(fi, want) {
			return true, nil
		}
	}
}

// checkModel checks the model file at path, which the config calls key. One
// that isn't in models is the user's own, and only has to be there.
func checkModel(ctx context.Context, key, path string, models []lock.Model) (detail string, err error) {
	if path == "" {
		return "", fmt.Errorf("the config has no %s, run install again", key)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a file", path)
	}
	i := slices.IndexFunc(models, func(m lock.Model) bool { return m.File == filepath.Base(path) })
	if i < 0 {
		return path + " (not pinned in models.lock, so its content isn't checked)", nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx, f}); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != models[i].SHA256 {
		err := &fetch.MismatchError{Path: path, Want: models[i].SHA256, Got: got}
		return "", fmt.Errorf("%w; remove it and run install again", err)
	}
	return path, nil
}

// ctxReader stops the hashing of a model, which takes a while, when ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

// checkFFmpeg finds ffmpeg as the engine would, and runs it if it's ours.
func checkFFmpeg(ctx context.Context, c config.Config) (detail string, err error) {
	_, env := engine.Command(c, 0, "")
	path := findFFmpeg(env)
	if path == "" {
		return "", fmt.Errorf("there is no ffmpeg in %s; remove it and run install again", c.FFmpegDir)
	}
	found, err1 := os.Stat(filepath.Dir(path))
	ours, err2 := os.Stat(c.FFmpegDir)
	if err := errors.Join(err1, err2); err != nil {
		return "", err
	}
	if !os.SameFile(found, ours) {
		return "", fmt.Errorf("the engine would run %s, there is none in %s; remove that and run install again",
			path, c.FFmpegDir)
	}

	ctx, cancel := context.WithTimeout(ctx, ffmpegWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-version")
	cmd.Env = env
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s -version: %w\n%s", path, err, out)
	}
	// The first line is "ffmpeg version V Copyright ...".
	line, _, _ := strings.Cut(string(out), "\n")
	if f := strings.Fields(line); len(f) > 2 && f[1] == "version" {
		line = "version " + f[2]
	}
	return path + ", " + strings.TrimSpace(line), nil
}

// findFFmpeg returns the first ffmpeg on env's PATH, or "". exec.LookPath
// alone would search our own PATH.
func findFFmpeg(env []string) string {
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		if key != "PATH" && !(runtime.GOOS == "windows" && strings.EqualFold(key, "PATH")) {
			continue
		}
		for _, dir := range filepath.SplitList(value) {
			if dir == "" {
				dir = "."
			}
			// Not Join, which would drop the "." and leave a bare name.
			if path, err := exec.LookPath(dir + string(os.PathSeparator) + "ffmpeg"); err == nil {
				return path
			}
		}
		break
	}
	return ""
}

// checkGPU judges the device that the engine said it runs on.
func checkGPU(c config.Config, device string) (detail string, err error) {
	switch {
	case !c.GPU:
		return "turned off in the config", nil
	case strings.HasSuffix(c.Target, "-cpu"):
		return c.Target + " is a CPU build", nil
	case device == "":
		return "", errors.New("engine is running on the CPU")
	}
	return device, nil
}

// selfTest transcribes a second of silence. What it warns about doesn't matter.
func selfTest(ctx context.Context, p *engine.Process) (err error) {
	dir, err := os.MkdirTemp("", "stt-relay-doctor-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "silence.wav")
	if err := os.WriteFile(path, silence(), 0o600); err != nil {
		return err
	}
	_, err = p.Transcribe(ctx, engine.Input{Path: path})
	return err
}

// silence is a WAV file of 1 s of 16 kHz mono 16-bit silence.
func silence() []byte {
	const rate, sampleBytes = 16000, 2
	const size = rate * sampleBytes
	le := binary.LittleEndian
	b := le.AppendUint32([]byte("RIFF"), 36+size)
	b = le.AppendUint32(append(b, "WAVEfmt "...), 16) // the size of fmt
	b = le.AppendUint16(b, 1)                         // PCM
	b = le.AppendUint16(b, 1)                         // channels
	b = le.AppendUint32(b, rate)
	b = le.AppendUint32(b, rate*sampleBytes) // per second
	b = le.AppendUint16(b, sampleBytes)      // per frame
	b = le.AppendUint16(b, 8*sampleBytes)    // bits per sample
	b = le.AppendUint32(append(b, "data"...), size)
	return append(b, make([]byte, size)...)
}

// tail keeps the last lines of an engine's output, which engine.Start writes a
// line at a time. Read them only after Stop.
type tail struct{ lines []string }

func (t *tail) Write(p []byte) (int, error) {
	t.lines = append(t.lines, string(p))
	if len(t.lines) > outputLines {
		t.lines = t.lines[1:]
	}
	return len(p), nil
}
