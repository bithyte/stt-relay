// Package integration runs the built stt-relay with an installed engine. Every
// test skips unless STT_RELAY_BIN is set; `make integration ENGINE=...` sets
// it and looks for the install in dist/xdg.
//
//	STT_RELAY_BIN  the stt-relay binary
//	ENGINE         whisper or parakeet, which must be installed
//	STT_RELAY_JFK  whisper.cpp's samples/jfk.wav
//	STT_RELAY_RO   a clip in Romanian, for whisper; without it that test skips
package integration

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/platform"
	"github.com/bithyte/stt-relay/internal/transcript"
)

const (
	silence  = 20              // seconds before the late clip
	waitTime = 5 * time.Minute // for a command, or for serve to be ready
)

var binPath, engineName, jfkPath, roPath string

func TestMain(m *testing.M) {
	binPath, engineName = os.Getenv("STT_RELAY_BIN"), os.Getenv("ENGINE")
	jfkPath, roPath = os.Getenv("STT_RELAY_JFK"), os.Getenv("STT_RELAY_RO")
	if binPath != "" && (jfkPath == "" || engineName != "whisper" && engineName != "parakeet") {
		fmt.Fprintln(os.Stderr, "set ENGINE to whisper or parakeet, and STT_RELAY_JFK")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func requireBin(t *testing.T) {
	t.Helper()
	if binPath == "" {
		t.Skip("STT_RELAY_BIN is not set, run make integration ENGINE=...")
	}
}

// transcribe runs the command on file and returns its exit code, what it
// printed, and the dir its outputs are in.
func transcribe(t *testing.T, file string, flags ...string) (code int, output, dir string) {
	t.Helper()
	dir = t.TempDir()
	args := append([]string{"transcribe", "--out", dir}, flags...)
	cmd := exec.CommandContext(t.Context(), binPath, append(args, file)...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // so it stops its engine
	timer := time.AfterFunc(waitTime, func() { cmd.Cancel() })
	defer timer.Stop()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	t.Logf("%v:\n%s", cmd.Args[1:], out)
	return cmd.ProcessState.ExitCode(), string(out), dir
}

// mustTranscribe runs transcribe and returns the JSON it wrote.
func mustTranscribe(t *testing.T, file string, flags ...string) transcript.Transcript {
	t.Helper()
	code, _, dir := transcribe(t, file, flags...)
	if code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
	name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	data, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".srt", ".txt"} {
		if fi, err := os.Stat(filepath.Join(dir, name+ext)); err != nil || fi.Size() == 0 {
			t.Errorf("no %s output (%v)", ext, err)
		}
	}
	tr, err := transcript.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Segments) == 0 || len(tr.Words) == 0 || tr.Engine != engineName {
		t.Errorf("%d segments, %d words and engine %q", len(tr.Segments), len(tr.Words), tr.Engine)
	}
	return tr
}

func checkJFK(t *testing.T, tr transcript.Transcript) {
	t.Helper()
	if text := strings.ToLower(tr.Text); !strings.Contains(text, "what you can do for your country") {
		t.Errorf("wrong text %q", tr.Text)
	}
}

func TestLocal(t *testing.T) {
	requireBin(t)
	checkJFK(t, mustTranscribe(t, jfkPath, "--engine", engineName))
}

func TestServer(t *testing.T) {
	requireBin(t)
	local := mustTranscribe(t, jfkPath, "--engine", engineName)
	url := serve(t)
	remote := mustTranscribe(t, jfkPath, "--server", url)
	checkJFK(t, remote)
	if remote.Text != local.Text {
		t.Errorf("the server's text is %q, the local one %q", remote.Text, local.Text)
	}
}

// serve starts a server, which is stopped when the test ends, and returns its
// base URL.
func serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close()

	cmd := exec.Command(binPath, "serve", "--engine", engineName, "--port", strconv.Itoa(addr.Port))
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan bool, 1)
	drained := make(chan struct{})
	var log bytes.Buffer // read it after drained
	go func() {
		defer close(drained)
		lines := bufio.NewScanner(stderr)
		for lines.Scan() {
			fmt.Fprintln(&log, lines.Text())
			if strings.Contains(lines.Text(), "listening on") {
				ready <- true
			}
		}
		close(ready)
		if err := lines.Err(); err != nil { // such as a line that's too long
			fmt.Fprintln(&log, "reading serve's output:", err)
			io.Copy(&log, stderr) // or serve would block at its next line
		}
	}()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		killer := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
		defer killer.Stop()
		<-drained
		if err := cmd.Wait(); err != nil {
			t.Errorf("serve ended with %v after SIGTERM, want exit code 0", err)
		}
		if t.Failed() {
			t.Logf("serve printed:\n%s", log.String())
		}
	})
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("serve exited before it was ready")
		}
	case <-time.After(waitTime):
		t.Fatal("serve isn't ready")
	}
	return "http://" + addr.String()
}

func TestAfterSilence(t *testing.T) {
	requireBin(t)
	path := filepath.Join(t.TempDir(), "late.wav")
	writeLate(t, path)
	tr := mustTranscribe(t, path, "--engine", engineName)
	checkJFK(t, tr)
	for _, s := range tr.Segments {
		if s.Start < silence || s.End <= s.Start {
			t.Errorf("segment %q is from %.2f to %.2f, the speech starts at %d", s.Text, s.Start, s.End, silence)
		}
	}
	for _, w := range tr.Words {
		if w.Start < silence || w.End < w.Start {
			t.Errorf("word %q is from %.2f to %.2f, the speech starts at %d", w.Word, w.Start, w.End, silence)
		}
	}
}

// writeLate writes jfk behind 20 s of silence.
func writeLate(t *testing.T, path string) {
	t.Helper()
	jfk, err := os.ReadFile(jfkPath)
	if err != nil {
		t.Fatal(err)
	}
	// jfk.wav is 16 kHz mono with 16 bits per sample.
	head, samples, ok := bytes.Cut(jfk, []byte("data"))
	if !ok || len(samples) < 4 || binary.LittleEndian.Uint32(head[24:]) != 16000 || binary.LittleEndian.Uint16(head[32:]) != 2 {
		t.Fatalf("%s isn't the WAV file it should be", jfkPath)
	}
	samples = append(make([]byte, silence*16000*2), samples[4:]...)
	wav := bytes.Clone(head)
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(head)+len(samples)))
	wav = append(wav, "data"...)
	wav = binary.LittleEndian.AppendUint32(wav, uint32(len(samples)))
	if err := os.WriteFile(path, append(wav, samples...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRomanian(t *testing.T) {
	requireBin(t)
	if engineName != "whisper" {
		t.Skip("only whisper translates when it isn't told the language")
	}
	if roPath == "" {
		t.Skip("STT_RELAY_RO is not set")
	}
	tr := mustTranscribe(t, roPath, "--engine", engineName)
	if !strings.ContainsAny(tr.Text, "ășț") || tr.Language != "ro" {
		t.Errorf("language %q and text %q, want Romanian", tr.Language, tr.Text)
	}
}

func TestGarbage(t *testing.T) {
	requireBin(t)
	path := filepath.Join(t.TempDir(), "garbage.mp3")
	if err := os.WriteFile(path, bytes.Repeat([]byte("this is not audio\n"), 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	code, output, dir := transcribe(t, path, "--engine", engineName)
	if code != 1 || !strings.Contains(output, "garbage.mp3") {
		t.Errorf("exit code %d, want 1 and a message that names the file", code)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Errorf("it left %v (%v)", entries, err)
	}
}

// ffmpeg runs the installed ffmpeg, without what Transcribe does to hold it back,
// and returns what it printed.
func ffmpeg(t *testing.T, args ...string) string {
	t.Helper()
	dir, err := platform.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(config.Path(dir, engineName))
	if err != nil {
		t.Fatal(err)
	}
	bin, err := engine.FFmpegBin(c.FFmpegDir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), bin, append([]string{"-nostdin", "-v", "error"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", args, err, out)
	}
	return string(out)
}

// A playlist can name any file of the server's. Its transcript must not go to
// whoever uploads that.
func TestPlaylist(t *testing.T) {
	requireBin(t)
	private, uploads := t.TempDir(), t.TempDir()
	m4a, aac := filepath.Join(private, "private.m4a"), filepath.Join(private, "private.aac")
	ffmpeg(t, "-i", jfkPath, "-c:a", "aac", m4a)
	ffmpeg(t, "-i", jfkPath, "-c:a", "aac", aac)
	dash := `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT11S"
profiles="urn:mpeg:dash:profile:isoff-on-demand:2011">
<Period duration="PT11S"><AdaptationSet mimeType="audio/mp4" contentType="audio"><Representation id="0" bandwidth="64000">
<BaseURL>` + m4a + `</BaseURL></Representation></AdaptationSet></Period></MPD>`
	hls := "#EXTM3U\n#EXT-X-TARGETDURATION:11\n#EXTINF:11,\n" + aac + "\n#EXT-X-ENDLIST\n"
	hasDASH := strings.Contains(ffmpeg(t, "-demuxers"), " dash ") // our macOS build has no libxml2 for it
	url := serve(t)
	for name, content := range map[string]string{"dash.mpd": dash, "dash.wav": dash, "hls.m3u8": hls} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(uploads, name)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if content != dash || hasDASH {
				ffmpeg(t, "-i", path, "-f", "null", "-") // or the test would prove nothing
			}
			code, output, dir := transcribe(t, path, "--server", url)
			if code != 1 || !strings.Contains(output, "could not decode audio") {
				t.Errorf("exit code %d, want 1 and an error about the audio", code)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
				t.Errorf("it left %v (%v)", entries, err)
			}
		})
	}
}
