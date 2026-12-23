package install

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/lock"
)

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// tarGz packs name, body pairs.
func tarGz(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := 0; i < len(files); i += 2 {
		h := &tar.Header{Name: files[i], Mode: 0o755, Size: int64(len(files[i+1])), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type fixture struct {
	o        Options
	out      *bytes.Buffer
	files    map[string][]byte // what the server has, by URL path
	requests atomic.Int32
}

// newFixture serves fake pins for target and returns options that install the
// whisper model "small" into temp dirs.
func newFixture(t *testing.T, target string) *fixture {
	t.Helper()
	exe := ""
	if strings.HasPrefix(target, "windows-") {
		exe = ".exe"
	}
	f := &fixture{out: &bytes.Buffer{}, files: map[string][]byte{
		"/whisper.tar.gz":  tarGz(t, "whisper-server"+exe, "whisper binary", "libwhisper", "lib"),
		"/parakeet.tar.gz": tarGz(t, "parakeet-server"+exe, "parakeet binary"),
		"/ffmpeg.tar.gz":   tarGz(t, "ffmpeg"+exe, "ffmpeg binary"),
		"/small.bin":       []byte("small model"),
		"/big.bin":         []byte("big model"),
		"/vad.bin":         []byte("vad model"),
		"/tdt.bin":         []byte("parakeet model"),
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		body, ok := f.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)

	artifact := func(name, target, version string) lock.Artifact {
		path := "/" + name + ".tar.gz"
		return lock.Artifact{Name: name, Target: target, Version: version, URL: srv.URL + path, SHA256: hashOf(f.files[path])}
	}
	model := func(engine, name, file string) lock.Model {
		body := f.files["/"+file]
		return lock.Model{Engine: engine, Name: name, URL: srv.URL + "/" + file,
			SHA256: hashOf(body), Size: int64(len(body)), File: file}
	}
	osArch := target[:strings.LastIndex(target, "-")]
	f.o = Options{
		Engine:     "whisper",
		Model:      "small",
		Target:     target,
		DataDir:    filepath.Join(t.TempDir(), "data"),
		ConfigPath: filepath.Join(t.TempDir(), "config", "whisper.json"),
		Engines: []lock.Artifact{
			artifact("whisper", target, "v1"),
			artifact("parakeet", target, "p1"),
			artifact("ffmpeg", osArch, "8.0"),
		},
		Models: []lock.Model{
			model("whisper", "big", "big.bin"),
			model("whisper", "small", "small.bin"),
			model("vad", "silero", "vad.bin"),
			model("parakeet", "tdt", "tdt.bin"),
		},
		Out: f.out,
	}
	return f
}

// dirs returns where the whisper engine and ffmpeg go.
func (f *fixture) dirs() (engine, ffmpeg string) {
	e, ff := f.o.Engines[0], f.o.Engines[2]
	return filepath.Join(f.o.DataDir, "engines", "whisper-"+f.o.Target+"-v1-"+e.SHA256[:8]),
		filepath.Join(f.o.DataDir, "ffmpeg", ff.Target+"-8.0-"+ff.SHA256[:8])
}

func (f *fixture) run(t *testing.T) config.Config {
	t.Helper()
	c, err := Run(context.Background(), f.o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fail expects Run to fail with every one of want in the message.
func (f *fixture) fail(t *testing.T, want ...string) error {
	t.Helper()
	_, err := Run(context.Background(), f.o)
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
	return err
}

func (f *fixture) wantRequests(t *testing.T, n int32) {
	t.Helper()
	if got := f.requests.Load(); got != n {
		t.Errorf("%d requests, want %d", got, n)
	}
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s holds %q, want %q", path, got, want)
	}
}

func wantAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v, want it absent", path, err)
	}
}

func wantNoDownloads(t *testing.T, dataDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, "downloads"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("left in downloads: %s", e.Name())
	}
}

func TestInstallWhisper(t *testing.T) {
	for _, tt := range []struct{ target, exe string }{
		{"linux-x64-vulkan", ""},
		{"windows-x64-cuda12", ".exe"},
	} {
		t.Run(tt.target, func(t *testing.T) {
			f := newFixture(t, tt.target)
			got := f.run(t)
			engineDir, ffmpegDir := f.dirs()
			models := filepath.Join(f.o.DataDir, "models")

			want := config.Default("whisper")
			want.Target = tt.target
			want.Version = "v1"
			want.EngineDir = engineDir
			want.EngineBin = filepath.Join(engineDir, "whisper-server"+tt.exe)
			want.FFmpegDir = ffmpegDir
			want.ModelName = "small"
			want.Model = filepath.Join(models, "small.bin")
			want.VADModel = filepath.Join(models, "vad.bin")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
			saved, err := config.Load(f.o.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(saved, want) {
				t.Errorf("saved %+v\nwant %+v", saved, want)
			}
			wantContent(t, want.EngineBin, "whisper binary")
			wantContent(t, filepath.Join(ffmpegDir, "ffmpeg"+tt.exe), "ffmpeg binary")
			wantContent(t, want.Model, "small model")
			wantContent(t, want.VADModel, "vad model")
			wantAbsent(t, filepath.Join(models, "big.bin"))
			wantNoDownloads(t, f.o.DataDir)
			f.wantRequests(t, 4)
			for _, line := range []string{
				"small (11 B)",
				"whisper-" + tt.target + "-v1-" + f.o.Engines[0].SHA256[:8] + ".tar.gz",
				"ffmpeg-",
			} {
				if !strings.Contains(f.out.String(), line) {
					t.Errorf("output lacks %q:\n%s", line, f.out)
				}
			}
		})
	}
}

func TestInstallParakeet(t *testing.T) {
	for _, target := range []string{"linux-x64-vulkan", "linux-x64-cpu", "darwin-arm64-metal"} {
		t.Run(target, func(t *testing.T) {
			f := newFixture(t, target)
			f.o.Engine, f.o.Model = "parakeet", "" // the only model is the default
			f.o.ConfigPath = filepath.Join(t.TempDir(), "parakeet.json")
			c := f.run(t)
			if c.Target != target || c.ModelName != "tdt" || c.VADModel != "" || c.Port != 8766 || c.Version != "p1" {
				t.Errorf("got %+v", c)
			}
			wantContent(t, c.EngineBin, "parakeet binary")
			if filepath.Base(c.EngineBin) != "parakeet-server" {
				t.Errorf("binary %s", c.EngineBin)
			}
			f.wantRequests(t, 3)
		})
	}
}

func TestInstallRelativeDataDir(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	t.Chdir(t.TempDir())
	f.o.DataDir = "data"
	c := f.run(t)
	for _, p := range []string{c.EngineDir, c.EngineBin, c.FFmpegDir, c.Model, c.VADModel} {
		if !filepath.IsAbs(p) {
			t.Errorf("%s is not absolute", p)
		}
	}
}

func TestInstallTwice(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	first := f.run(t)
	f.requests.Store(0)
	f.out.Reset()
	if second := f.run(t); !reflect.DeepEqual(second, first) {
		t.Errorf("got %+v\nwant %+v", second, first)
	}
	f.wantRequests(t, 0)
	if strings.Contains(f.out.String(), "downloading") {
		t.Errorf("announces a download:\n%s", f.out)
	}
}

// A run that stopped between the download and the end of the unpack leaves the
// archive and no engine dir.
func TestInstallUnpacksDownloadedArchive(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	engineDir, _ := f.dirs()
	downloads := filepath.Join(f.o.DataDir, "downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(downloads, filepath.Base(engineDir)+".tar.gz")
	if err := os.WriteFile(archive, f.files["/whisper.tar.gz"], 0o644); err != nil {
		t.Fatal(err)
	}
	delete(f.files, "/whisper.tar.gz") // asking for it would fail
	c := f.run(t)
	wantContent(t, c.EngineBin, "whisper binary")
	f.wantRequests(t, 3) // ffmpeg and the two models
	wantNoDownloads(t, f.o.DataDir)
}

func TestInstallRemovesLeftoverArchive(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	f.run(t)
	engineDir, _ := f.dirs()
	archive := filepath.Join(f.o.DataDir, "downloads", filepath.Base(engineDir)+".tar.gz")
	if err := os.WriteFile(archive, f.files["/whisper.tar.gz"], 0o644); err != nil {
		t.Fatal(err)
	}
	f.run(t)
	wantNoDownloads(t, f.o.DataDir)
}

func TestInstallKeepsSettings(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	old := config.Default("whisper")
	old.Port, old.Token, old.Language = 9000, "secret", "ro"
	old.Whisper.VAD = false
	old.Target, old.Version = "linux-x64-vulkan", "v0"
	old.EngineDir, old.EngineBin, old.FFmpegDir = "/old/e", "/old/e/b", "/old/f"
	old.ModelName, old.Model, old.VADModel = "big", "/old/m", "/old/v"
	if err := config.Save(f.o.ConfigPath, old); err != nil {
		t.Fatal(err)
	}
	got := f.run(t)

	engineDir, ffmpegDir := f.dirs()
	want := old
	want.Target, want.Version = "linux-x64-cpu", "v1"
	want.EngineDir, want.EngineBin = engineDir, filepath.Join(engineDir, "whisper-server")
	want.FFmpegDir = ffmpegDir
	want.ModelName = "small"
	want.Model = filepath.Join(f.o.DataDir, "models", "small.bin")
	want.VADModel = filepath.Join(f.o.DataDir, "models", "vad.bin")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	saved, err := config.Load(f.o.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, want) {
		t.Errorf("saved %+v\nwant %+v", saved, want)
	}
}

func TestInstallBadConfig(t *testing.T) {
	other := config.Default("parakeet")
	for name, content := range map[string]func(path string) error{
		"broken":       func(p string) error { return os.WriteFile(p, []byte("{"), 0o600) },
		"other engine": func(p string) error { return config.Save(p, other) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "linux-x64-cpu")
			if err := os.MkdirAll(filepath.Dir(f.o.ConfigPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := content(f.o.ConfigPath); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(f.o.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			f.fail(t, f.o.ConfigPath)
			f.wantRequests(t, 0)
			wantContent(t, f.o.ConfigPath, string(before))
		})
	}
}

func TestInstallTamperedEngine(t *testing.T) {
	for _, which := range []string{"engine", "ffmpeg"} {
		t.Run(which, func(t *testing.T) {
			f := newFixture(t, "linux-x64-cpu")
			f.run(t)
			engineDir, ffmpegDir := f.dirs()
			dir, file := engineDir, filepath.Join(engineDir, "libwhisper")
			if which == "ffmpeg" {
				dir, file = ffmpegDir, filepath.Join(ffmpegDir, "ffmpeg")
			}
			if err := os.WriteFile(file, []byte("changed"), 0o755); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(f.o.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			f.requests.Store(0)
			f.o.Model = "big" // still to be downloaded, but not before the check
			f.fail(t, file, "remove "+dir)
			f.wantRequests(t, 0)
			wantContent(t, file, "changed")
			wantContent(t, f.o.ConfigPath, string(before))
		})
	}
}

func TestInstallChangedModel(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	c := f.run(t)
	if err := os.WriteFile(c.Model, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fail(t, c.Model, "remove it")
	wantContent(t, c.Model, "changed")
}

func TestInstallBadDownload(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	f.files["/whisper.tar.gz"] = []byte("something else")
	err := f.fail(t, "sha256")
	if strings.Contains(err.Error(), "remove it") {
		t.Errorf("error %q asks to remove a file that was never written", err)
	}
	engineDir, _ := f.dirs()
	wantAbsent(t, engineDir)
	wantAbsent(t, f.o.ConfigPath)
}

func TestInstallArchiveWithoutBinary(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	body := tarGz(t, "README", "no binary")
	f.files["/whisper.tar.gz"] = body
	f.o.Engines[0].SHA256 = hashOf(body)
	f.fail(t, "whisper-server")
	wantAbsent(t, f.o.ConfigPath)
}

func TestInstallCancelled(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, f.o); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	wantAbsent(t, f.o.ConfigPath)
}

func TestParakeetOnWindows(t *testing.T) {
	f := newFixture(t, "windows-x64-cuda12")
	f.o.Engine, f.o.Model = "parakeet", ""
	f.fail(t, "no parakeet build for Windows", "--engine whisper")
	f.wantRequests(t, 0)
}

func TestUnknownTarget(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	f.o.Target = "linux-arm64-cpu"
	f.fail(t, "linux-arm64-cpu", "linux-x64-vulkan, linux-x64-cpu, darwin-arm64-metal, windows-x64-cuda12")
	f.wantRequests(t, 0)
}

func TestUnknownEngine(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	for _, engine := range []string{"", "vad", "ffmpeg"} {
		f.o.Engine = engine
		f.fail(t, "whisper or parakeet")
	}
	f.wantRequests(t, 0)
}

func TestNoPins(t *testing.T) {
	f := newFixture(t, "linux-x64-cpu")
	f.o.Engines = nil
	f.fail(t, "development build", "--engines-lock")
	f.wantRequests(t, 0)
}

func TestMissingPin(t *testing.T) {
	for _, tt := range []struct {
		name string
		drop int
		want string
	}{
		{"engine", 0, "whisper"},
		{"ffmpeg", 2, "ffmpeg"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "linux-x64-cpu")
			f.o.Engines = append(f.o.Engines[:tt.drop:tt.drop], f.o.Engines[tt.drop+1:]...)
			f.fail(t, "no pinned "+tt.want, "linux-x64", "--engines-lock")
			f.wantRequests(t, 0)
		})
	}
}

func TestUnknownModel(t *testing.T) {
	for _, model := range []string{"", "huge", "silero", "tdt"} {
		t.Run("model "+model, func(t *testing.T) {
			f := newFixture(t, "linux-x64-cpu")
			// The model is checked before the target and the pins.
			f.o.Model, f.o.Target, f.o.Engines = model, "nonsense", nil
			err := f.fail(t, "big", "small")
			var me *ModelError
			if !errors.As(err, &me) {
				t.Errorf("%T is not a *ModelError", err)
			}
			for _, other := range []string{"  silero", "  tdt"} {
				if strings.Contains(err.Error(), other) {
					t.Errorf("error %q lists %q", err, other)
				}
			}
			f.wantRequests(t, 0)
		})
	}
}
