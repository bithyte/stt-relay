package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// write puts body in a fresh config file and returns its path.
func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "whisper.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefault(t *testing.T) {
	for engine, port := range map[string]int{"whisper": 8765, "parakeet": 8766} {
		want := Config{
			Engine:      engine,
			Host:        "127.0.0.1",
			Port:        port,
			Threads:     min(8, runtime.NumCPU()),
			GPU:         true,
			MaxUploadMB: 4096,
			MaxQueue:    4,
			Whisper:     Whisper{VAD: true, MaxContext: 0, BeamSize: 5},
		}
		if got := Default(engine); got != want {
			t.Errorf("Default(%q) = %+v, want %+v", engine, got, want)
		}
	}
}

func TestLoadFillsDefaults(t *testing.T) {
	for _, engine := range []string{"whisper", "parakeet"} {
		got, err := Load(write(t, `{"engine": "`+engine+`", "model": "/m.bin"}`))
		if err != nil {
			t.Fatal(err)
		}
		want := Default(engine)
		want.Model = "/m.bin"
		if got != want {
			t.Errorf("%s: got %+v, want %+v", engine, got, want)
		}
	}
}

func TestLoadKeepsExplicitZeroes(t *testing.T) {
	got, err := Load(write(t, `{"engine": "whisper", "gpu": false, "max_queue": 0, "whisper": {"vad": false}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Default("whisper")
	want.GPU = false
	want.MaxQueue = 0
	want.Whisper.VAD = false
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestLoadRejects(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"unknown key", `{"engine": "whisper", "prot": 1}`, `"prot"`},
		{"unknown whisper key", `{"engine": "whisper", "whisper": {"beam": 1}}`, `"beam"`},
		{"unknown engine", `{"engine": "vosk"}`, "engine"},
		{"no engine", `{}`, "engine"},
		{"wrong type", `{"engine": "whisper", "port": "80"}`, "port"},
		{"empty host", `{"engine": "whisper", "host": ""}`, "host"},
		{"port too high", `{"engine": "whisper", "port": 70000}`, "port"},
		{"port zero", `{"engine": "whisper", "port": 0}`, "port"},
		{"threads", `{"engine": "whisper", "threads": 0}`, "threads"},
		{"gpu device", `{"engine": "whisper", "gpu_device": -1}`, "gpu_device"},
		{"upload", `{"engine": "whisper", "max_upload_mb": 0}`, "max_upload_mb"},
		{"queue", `{"engine": "whisper", "max_queue": -1}`, "max_queue"},
		{"max context", `{"engine": "whisper", "whisper": {"max_context": -2}}`, "whisper.max_context"},
		{"beam size", `{"engine": "whisper", "whisper": {"beam_size": 0}}`, "whisper.beam_size"},
		{"trailing object", `{"engine": "whisper"} {}`, "after top-level value"},
		{"trailing brace", `{"engine": "whisper"}}`, "after top-level value"},
		{"not JSON", `port = 1`, "invalid character"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := write(t, tt.body)
			_, err := Load(path)
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if !strings.Contains(msg, path) {
				t.Errorf("error %q does not name the file %q", msg, path)
			}
			// The temp path holds the subtest name, which would match tt.want.
			if rest := strings.ReplaceAll(msg, path, ""); !strings.Contains(rest, tt.want) {
				t.Errorf("error %q does not mention %q", rest, tt.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "whisper.json")
	_, err := Load(path)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), path) {
		t.Errorf("got %v, want a not-exist error naming %s", err, path)
	}
}

func TestSaveLoad(t *testing.T) {
	path := Path(filepath.Join(t.TempDir(), "new", "dir"), "whisper")
	want := Default("whisper")
	want.Token = "secret"
	want.GPU = false
	want.Whisper.VAD = false
	for range 2 { // the second time replaces the file
		if err := Save(path, want); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("%d files left in the config dir, want 1", len(entries))
	}
}

func TestSaveMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix file modes")
	}
	path := write(t, "{}")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, Default("whisper")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode %o, want 600", got)
	}
}

func TestPick(t *testing.T) {
	dir := t.TempDir()
	save := func(engine string) {
		if err := Save(Path(dir, engine), Default(engine)); err != nil {
			t.Fatal(err)
		}
	}
	pick := func(engine, want string) {
		t.Helper()
		got, err := Pick(dir, engine)
		if err != nil || got != want {
			t.Errorf("Pick(%q) = %q, %v; want %q", engine, got, err, want)
		}
	}
	fails := func(engine string, want ...string) {
		t.Helper()
		_, err := Pick(dir, engine)
		if err == nil {
			t.Fatalf("Pick(%q): no error", engine)
		}
		msg := strings.ReplaceAll(err.Error(), dir, "") // only the words around the path count
		for _, w := range want {
			if !strings.Contains(msg, w) {
				t.Errorf("Pick(%q): error %q does not mention %q", engine, err, w)
			}
		}
	}

	usage := func(engine string, want bool) {
		t.Helper()
		_, err := Pick(dir, engine)
		var u UsageError
		if got := errors.As(err, &u); got != want {
			t.Errorf("Pick(%q): %v is a UsageError: %t, want %t", engine, err, got, want)
		}
	}

	fails("", "stt-relay install --engine NAME")
	usage("", false)
	fails("vosk", "vosk")
	usage("vosk", true)
	pick("parakeet", filepath.Join(dir, "parakeet.json"))
	save("parakeet")
	pick("", filepath.Join(dir, "parakeet.json"))
	save("whisper")
	fails("", "whisper", "parakeet", "--engine")
	usage("", true)
	pick("whisper", filepath.Join(dir, "whisper.json"))
}
