package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/engine/enginetest"
)

// neverAsked is a Process whose engine must not get a request.
func neverAsked(t *testing.T) *Process {
	return fakeProcess(t, "whisper", func(w http.ResponseWriter, r *http.Request) { t.Error("the engine was asked") })
}

func TestDecodeArgs(t *testing.T) {
	args := decodeArgs("concat:in", "out")
	input := slices.Index(args, "-i")
	if input < 0 || args[input+1] != "file:concat:in" || args[len(args)-1] != "file:out" {
		t.Fatalf("args %q", args)
	}
	// They are for the input only if they come before it.
	for flag, want := range map[string]string{"-protocol_whitelist": "file", "-format_whitelist": containers} {
		if i := slices.Index(args[:input], flag); i < 0 || args[i+1] != want {
			t.Errorf("no %s %s before -i in %q", flag, want, args)
		}
	}
	for _, name := range strings.Split(containers, ",") {
		// These open what a file names, or a device.
		if slices.Contains([]string{"dash", "hls", "concat", "imf", "image2", "webm_dash_manifest", "sdp", "rtsp", "vobsub",
			"vapoursynth", "lavfi", "libgme", "ffmetadata", ""}, name) {
			t.Errorf("%q is on the list", name)
		}
	}
}

func TestDecodeFails(t *testing.T) {
	for _, tt := range []struct {
		mode, msg string // msg is "" if it isn't the input's fault
		want      string
	}{
		{"garbage", "could not decode audio", "could not decode audio: moov atom not found"},
		{"playlist", "could not decode audio", "could not decode audio: its format isn't one that ffmpeg may read here"},
		{"noaudio", "the file has no audio", "the file has no audio"},
		{"full", "", "Error submitting a packet to the muxer: No space left on device"},
		{"broken", "", "error while loading shared libraries"},
		{"killed", "", "ffmpeg failed"},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			enginetest.SetFFmpeg(t, tt.mode)
			p := neverAsked(t)
			_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
			if err == nil || !strings.Contains(err.Error(), tt.want) || len(err.Error()) > 300 || strings.Contains(err.Error(), "\n") {
				t.Errorf("got %v, want %q", err, tt.want)
			}
			var in InputError
			if errors.As(err, &in) != (tt.msg != "") || in.Msg != tt.msg {
				t.Errorf("got InputError %q, want %q", in.Msg, tt.msg)
			}
			wantEmpty(t, p.tmpDir)
		})
	}
}

func TestNoFFmpeg(t *testing.T) {
	// The one on PATH isn't a replacement.
	t.Setenv("PATH", enginetest.FFmpegDir())
	mark := filepath.Join(t.TempDir(), "ran")
	t.Setenv(enginetest.FFmpegRan, mark)
	for name, dir := range map[string]string{"none in ffmpeg_dir": t.TempDir(), "no ffmpeg_dir": ""} {
		t.Run(name, func(t *testing.T) {
			p := neverAsked(t)
			p.ffmpegDir = dir
			if _, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)}); err == nil || isInputError(err) {
				t.Errorf("got %v, want a plain error", err)
			}
			if _, err := os.Stat(mark); err == nil {
				t.Error("the ffmpeg on PATH ran")
			}
		})
	}
}

func TestTooLong(t *testing.T) {
	old := maxWAV
	maxWAV = 15
	defer func() { maxWAV = old }()
	p := neverAsked(t)
	if _, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)}); !isInputError(err) {
		t.Errorf("got %v, want an InputError", err)
	}
	wantEmpty(t, p.tmpDir)
}

// hanging returns a Process, and a channel that closes once its ffmpeg runs and
// doesn't end.
func hanging(t *testing.T, p *Process) chan struct{} {
	t.Helper()
	enginetest.SetFFmpeg(t, "hang")
	running := make(chan struct{})
	go func() {
		for t.Context().Err() == nil {
			if fi, err := os.Stat(filepath.Join(p.tmpDir, "audio.wav")); err == nil && fi.Size() > 0 {
				close(running)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return running
}

func TestCancelledWhileDecoding(t *testing.T) {
	p := neverAsked(t)
	running := hanging(t, p)
	path := inputFile(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-running
		cancel()
	}()
	within(t, 10*time.Second, func() {
		if _, err := p.Transcribe(ctx, Input{Path: path}); err != context.Canceled {
			t.Errorf("got %v, want context.Canceled", err)
		}
	})
	wantClosed(t, path)
	wantEmpty(t, p.tmpDir) // on Windows only if ffmpeg is gone
}

// The child is a real one here, for the temp dir to go with it.
func TestEngineGoneWhileDecoding(t *testing.T) {
	c, tmp := enginetest.Config(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	running := hanging(t, p)
	go func() {
		<-running
		if resp, err := http.Get(p.url + "/crash"); err == nil {
			resp.Body.Close()
		}
	}()
	within(t, 10*time.Second, func() {
		_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
		if err == nil || isInputError(err) || !strings.Contains(err.Error(), "whisper-server exited") {
			t.Errorf("got %v, want an error that says it exited", err)
		}
	})
	if !p.exited() {
		t.Error("Done is still open")
	}
	wantEmpty(t, tmp)
}

func TestStopWhileDecoding(t *testing.T) {
	c, tmp := enginetest.Config(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	running := hanging(t, p)
	failed := make(chan error, 1)
	go func() {
		_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
		failed <- err
	}()
	<-running
	within(t, 10*time.Second, func() {
		p.Stop()
		wantEmpty(t, tmp)
		if err := <-failed; err == nil {
			t.Error("no error")
		}
	})
}

// pipe returns the write end of a pipe and a path to read it by.
func pipe(t *testing.T) (*os.File, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pipes have no path there")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return w, fmt.Sprintf("/dev/fd/%d", r.Fd())
}

// It can't be read twice, and ffmpeg may have to.
func TestPipe(t *testing.T) {
	in, path := pipe(t)
	in.WriteString("piped")
	in.Close()
	var got string
	p := fakeProcess(t, "whisper", func(w http.ResponseWriter, r *http.Request) {
		got = readUpload(t, r).content
		io.WriteString(w, `{"segments":[]}`)
	})
	if _, err := p.Transcribe(t.Context(), Input{Path: path}); err != nil || got != enginetest.Decoded+"piped" {
		t.Errorf("the engine got %q, error %v", got, err)
	}
	wantEmpty(t, p.tmpDir)
}

func TestCancelledOnPipe(t *testing.T) {
	_, path := pipe(t)
	if runtime.GOOS != "linux" {
		t.Skip("Close doesn't end a Read of a pipe on macOS")
	}
	p := neverAsked(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	within(t, 10*time.Second, func() {
		if _, err := p.Transcribe(ctx, Input{Path: path}); err != context.DeadlineExceeded {
			t.Errorf("got %v, want the context's error", err)
		}
	})
	wantEmpty(t, p.tmpDir)
}

func TestSafeExt(t *testing.T) {
	for in, want := range map[string]string{
		"/a/talk.MP4":          ".MP4",
		`Lecția 1 "intro".mp3`: ".mp3",
		"a\r\nb.wav":           ".wav",
		"x.m\"p\n3":            "",
		"x.lecția":             "",
		"x.tenletters":         "",
		"/a.d/x":               "",
		"/a/x.":                "",
	} {
		if got := SafeExt(in); got != want {
			t.Errorf("%q has %q, want %q", in, got, want)
		}
	}
}
