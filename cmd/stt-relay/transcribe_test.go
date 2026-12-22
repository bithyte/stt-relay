package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bithyte/stt-relay/internal/engine/enginetest"
)

// recordings creates files to transcribe in a new dir.
func recordings(t *testing.T, names ...string) (dir string, paths []string) {
	t.Helper()
	dir = t.TempDir()
	for _, name := range names {
		paths = append(paths, filepath.Join(dir, name))
		writeFile(t, filepath.Join(dir, name), []byte("x"))
	}
	return dir, paths
}

func wantText(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s: %q, error %v", path, got, err)
	}
}

func TestTranscribe(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "unused")
	c, tmp := enginetest.Config(t, "healthy")
	c.ModelName, c.Language = "small", "de"
	e := installed(t, c)
	dir, files := recordings(t, "a.mp3", "-b.mp3")
	t.Chdir(dir)
	const out = "out"
	// Flags may follow the files, but not after --.
	code, _, stderr := runTest(t.Context(), e, "transcribe", "--language", "Romanian", files[0], "--out", out, "--format", "txt, srt", "--", "-b.mp3")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	wantText(t, filepath.Join(out, "a.txt"), "language ro\n")
	wantText(t, filepath.Join(out, "-b.txt"), "language ro\n")
	if strings.Contains(stderr, "compute buffer") || !strings.Contains(stderr, "2 transcribed") {
		t.Errorf("stderr:\n%s", stderr)
	}
	wantEmpty(t, tmp)

	// All is done, so the engine isn't needed.
	enginetest.SetMode(t, "badflag")
	if code, _, stderr := runTest(t.Context(), e, "transcribe", "--out", out, "--format", "txt", files[0]); code != 0 {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

func TestTranscribeWarnings(t *testing.T) {
	c, _ := enginetest.Config(t, "loop")
	e := installed(t, c)
	_, files := recordings(t, "a.mp3")
	if code, _, stderr := runTest(t.Context(), e, "transcribe", files[0]); code != 1 || strings.Count(stderr, "suspected loop") != 1 {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	if code, _, stderr := runTest(t.Context(), e, "transcribe", "--force", "--allow-warnings", files[0]); code != 0 {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

// The engine's output is shown when something went wrong, once.
func TestTranscribeEngineFails(t *testing.T) {
	for _, tt := range []struct{ mode, want string }{
		{"badflag", "unknown argument: --nope"},
		{"crash", "crashing"},
	} {
		c, tmp := enginetest.Config(t, tt.mode)
		dir, files := recordings(t, "a.mp3")
		code, _, stderr := runTest(t.Context(), installed(t, c), "transcribe", files[0])
		if code != 1 || strings.Count(stderr, tt.want) != 1 || !strings.Contains(stderr, "1 failed: "+files[0]) {
			t.Errorf("%s: exit %d\n%s", tt.mode, code, stderr)
		}
		if strings.Contains(stderr, "no GPU found") {
			t.Errorf("%s: output from before the file:\n%s", tt.mode, stderr)
		}
		if n := strings.Count(stderr, "\n"); n > 40 {
			t.Errorf("%s: %d lines", tt.mode, n)
		}
		wantEmpty(t, tmp)
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: %v", tt.mode, entries)
		}
	}
}

// The same for an engine that dies and doesn't start again.
func TestTranscribeEngineGone(t *testing.T) {
	c, tmp := enginetest.Config(t, "crash")
	_, files := recordings(t, "a.mp3", "b.mp3", "c.mp3")
	stderr := enginetest.NewLog()
	stderr.Hook = func(line string) {
		if strings.HasPrefix(line, "running on") {
			os.Setenv("STT_FAKE_ENGINE", "badflag")
		}
	}
	code := run(t.Context(), append([]string{"transcribe"}, files...), installed(t, c), io.Discard, stderr)
	if code != 1 || strings.Count(stderr.String(), "usage 25") != 1 || !strings.Contains(stderr.String(), "3 failed") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	wantEmpty(t, tmp)
}

func TestTranscribeInterrupted(t *testing.T) {
	c, tmp := enginetest.Config(t, "hang")
	dir, files := recordings(t, "a.mp3", "b.mp3")
	ctx, cancel := context.WithCancel(t.Context())
	stderr := enginetest.NewLog()
	exit := make(chan int, 1)
	e := installed(t, c)
	go func() { exit <- run(ctx, append([]string{"transcribe"}, files...), e, io.Discard, stderr) }()
	stderr.Wait(t, "transcribing", 1)
	cancel()
	if code := <-exit; code != 1 || !strings.Contains(stderr.String(), "2 not done") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	wantEmpty(t, tmp)
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestTranscribeRemote(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	c, _ := enginetest.Config(t, "healthy")
	c.Token = "right-token"
	s := startServe(t, c)
	s.do(t, "GET", "/health", "", false)
	for _, tt := range []struct {
		name, env string
		args      []string
		code      int
	}{
		{"no token", "", nil, 1},
		{"environment", "right-token", nil, 0},
		{"flag wins", "wrong-token", []string{"--token", "right-token"}, 0},
		{"wrong flag", "right-token", []string{"--token", "wrong-token"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("STT_RELAY_TOKEN", tt.env)
			dir, files := recordings(t, "a.mp3")
			args := append([]string{"transcribe", "--server", s.url + "/v1/", "--model", "any", "--language", "ro"}, tt.args...)
			code, _, stderr := runTest(t.Context(), env{}, append(args, files...)...)
			if code != tt.code || strings.Contains(stderr, "-token") {
				t.Errorf("exit %d, want %d\n%s", code, tt.code, stderr)
			}
			if tt.code == 0 {
				wantText(t, filepath.Join(dir, "a.txt"), "language ro\n")
			} else if !strings.Contains(stderr, s.url+": the server answered 401") {
				t.Errorf("stderr:\n%s", stderr)
			}
		})
	}
}
