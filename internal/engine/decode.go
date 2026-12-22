package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// containers are the ffmpeg demuxers that may read an input, by the names that
// ffmpeg -demuxers gives them. What a file is goes by its content, so without
// this list a DASH or HLS playlist, named talk.wav or not, would have ffmpeg
// transcribe any file on this machine for whoever sent it.
//
// None of these opens a second file. mov could, for a track with its samples
// elsewhere, but only with its option enable_drefs. avi reads a subtitle inside
// the file with another demuxer, which has to be on this list too.
const containers = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mp3,wav,w64,ogg,flac,aac,avi,mpegts,mpeg,asf,flv,amr,aiff,caf,ac3,eac3,au,wv"

// maxWAV is a bit less than the 4 GiB that a WAV file's header can count to, and
// 37 hours. Tests lower it.
var maxWAV int64 = 4094 << 20

const (
	ffmpegWait  = time.Second // for its stderr to close once it's killed
	ffmpegBytes = 4 << 10     // of its stderr, kept from the start and from the end
)

var safeExt = regexp.MustCompile(`^\.[A-Za-z0-9]{1,9}$`)

// SafeExt returns the extension of a file name if it's a plain one of 1 to 9
// letters or digits, else "". A name can hold anything, and its extension is
// all that ffmpeg takes a hint from.
func SafeExt(name string) string {
	if ext := filepath.Ext(name); safeExt.MatchString(ext) {
		return ext
	}
	return ""
}

// FFmpegBin is the ffmpeg in a config's ffmpeg_dir. It's a full path, so it is
// never looked up on PATH.
func FFmpegBin(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("the config has no ffmpeg_dir, run install again")
	}
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Abs(filepath.Join(dir, name))
}

// decode converts input to the 16 kHz mono WAV that both engines work on, in
// the temp dir, and returns its path. The engines would run ffmpeg on any
// content, so they don't get to see input itself.
//
// It returns an InputError if input is to blame. ctx's end and the engine's end
// it early, and by the time it returns ffmpeg is gone.
func (p *Process) decode(ctx context.Context, input string) (string, error) {
	wav := filepath.Join(p.tmpDir, "audio.wav")
	err := p.convert(ctx, input, wav)
	switch {
	case err != nil && ctx.Err() != nil:
		return "", ctx.Err()
	case isClosed(p.gone):
		<-p.done // so the caller finds it closed too
		return "", p.exitError()
	case err != nil:
		return "", err
	}
	return wav, nil
}

func (p *Process) convert(ctx context.Context, input, wav string) error {
	p.converting.Lock()
	defer p.converting.Unlock()
	ctx, cancel := p.untilGone(ctx)
	defer cancel()
	bin, err := FFmpegBin(p.ffmpegDir)
	if err != nil {
		return err
	}
	if input, err = p.seekable(ctx, input); err != nil {
		return err
	}
	if err := runFFmpeg(ctx, bin, input, wav); err != nil {
		return err
	}
	fi, err := os.Stat(wav)
	if err != nil {
		return err
	}
	if fi.Size() > maxWAV {
		return InputError{"the audio is longer than 37 hours"}
	}
	return nil
}

// seekable returns the path of input, or of a copy in the temp dir if input is
// a pipe, which can be read only once and not in any order. A file that can't
// be read is an error here, because ffmpeg's would look like bad audio.
func (p *Process) seekable(ctx context.Context, input string) (string, error) {
	f, err := os.Open(input)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if fi.Mode().IsRegular() {
		return input, nil
	}
	defer context.AfterFunc(ctx, func() { f.Close() })() // ends a Read that waits
	path := filepath.Join(p.tmpDir, "input"+SafeExt(input))
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(dst, f)
	return path, errors.Join(err, dst.Close())
}

// decodeArgs are ffmpeg's arguments to convert input to wav. The options before
// -i are for reading it, and hold for all that a demuxer opens in turn.
func decodeArgs(input, wav string) []string {
	return []string{
		"-nostdin", "-v", "error", "-y",
		"-protocol_whitelist", "file",
		"-format_whitelist", containers,
		"-i", "file:" + input, // file: because a name like concat:x is a URL to ffmpeg
		"-map", "0:a:0",
		"-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le",
		"-fs", strconv.FormatInt(maxWAV+1<<20, 10), // it stops there, without an error
		"-f", "wav", "file:" + wav,
	}
}

func runFFmpeg(ctx context.Context, bin, input, wav string) error {
	cmd := exec.CommandContext(ctx, bin, decodeArgs(input, wav)...)
	var stderr ends
	cmd.Stderr = &stderr
	cmd.WaitDelay = ffmpegWait
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return decodeError(err, stderr.String())
}

// decodeError tells whose fault it is that ffmpeg failed. It's the input's,
// unless ffmpeg didn't get to run or its complaint is about the output, such as
// a full disk.
func decodeError(err error, stderr string) error {
	says := ffmpegSays(stderr)
	var exit *exec.ExitError
	switch {
	case !errors.As(err, &exit):
		return fmt.Errorf("can't run ffmpeg: %w", err)
	case broke(exit.ProcessState), strings.Contains(stderr, "[out#"):
		return fmt.Errorf("ffmpeg failed (%w): %s", err, says)
	case strings.Contains(stderr, "matches no streams"):
		return InputError{"the file has no audio"}
	case strings.Contains(stderr, "Format not on whitelist"):
		says = "its format isn't one that ffmpeg may read here"
	}
	return fmt.Errorf("%w: %s", InputError{"could not decode audio"}, says)
}

// broke reports whether ffmpeg was killed, or its libraries weren't found. Its
// own exit codes are the low bits of an error number.
func broke(s *os.ProcessState) bool {
	code := s.ExitCode()
	return !s.Exited() || code == 126 || code == 127 ||
		runtime.GOOS == "windows" && uint32(code)>>28 == 0xC // NTSTATUS of a crash
}

// ffmpegSays returns the first line of ffmpeg's stderr, which has the reason;
// what follows is what came of it. The "[in#0 @ 0x5de...]" before it is left out.
func ffmpegSays(stderr string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(stderr), "\n")
	for strings.HasPrefix(line, "[") {
		_, rest, ok := strings.Cut(line, "] ")
		if !ok {
			break
		}
		line = rest
	}
	return shorten(line)
}

// ends keeps the first and the last ffmpegBytes written to it. A broken file can
// get ffmpeg to say a lot in between.
type ends struct{ first, last []byte }

func (e *ends) Write(p []byte) (int, error) {
	n := min(len(p), ffmpegBytes-len(e.first))
	e.first = append(e.first, p[:n]...)
	e.last = append(e.last, p[n:]...)
	if over := len(e.last) - ffmpegBytes; over > 0 {
		e.last = append(e.last[:0], e.last[over:]...)
	}
	return len(p), nil
}

func (e *ends) String() string { return string(e.first) + string(e.last) }
