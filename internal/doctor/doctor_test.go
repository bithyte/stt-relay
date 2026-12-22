package doctor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/lock"
)

// The test binary also plays ffmpeg, under that name.
func TestMain(m *testing.M) {
	if strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe") == "ffmpeg" {
		if mark := os.Getenv("STT_FFMPEG_RAN"); mark != "" {
			self, _ := os.Executable() // os.Args[0] may be a bare name
			os.WriteFile(mark, []byte(self), 0o644)
		}
		if os.Getenv("STT_FFMPEG_BROKEN") != "" {
			fmt.Fprintln(os.Stderr, "error while loading shared libraries: libavcodec.so")
			os.Exit(127)
		}
		fmt.Println("ffmpeg version n7.1-test Copyright (c) the FFmpeg developers\nbuilt with gcc")
		os.Exit(0)
	}
	enginetest.Main(m)
}

var exe = map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]

func hashOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func write(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
}

// installDir makes a dir as fetch.Unpack leaves it, with this test binary under
// the given name, and returns the dir and the binary.
func installDir(t *testing.T, name string) (dir, bin string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	bin = filepath.Join(dir, name+exe)
	write(t, bin, body)
	write(t, filepath.Join(dir, "lib"), []byte("lib"))
	var manifest string
	for _, f := range []string{name + exe, "lib"} {
		manifest += hashOf(t, filepath.Join(dir, f)) + "  " + f + "\n"
	}
	write(t, filepath.Join(dir, "MANIFEST.sha256"), []byte(manifest))
	return dir, bin
}

type fixture struct {
	c      config.Config
	models []lock.Model
	tmp    string // where temp dirs go; empty in the end
	mark   string // written by our ffmpeg when it runs
}

// newFixture is a good install, with an engine that runs in the given mode.
func newFixture(t *testing.T, mode string) *fixture {
	t.Helper()
	c, tmp := enginetest.Config(t, mode)
	f := &fixture{c: c, tmp: tmp, mark: filepath.Join(t.TempDir(), "ran")}
	t.Setenv("STT_FFMPEG_RAN", f.mark)
	f.c.Target = "linux-x64-vulkan"
	f.c.EngineDir, f.c.EngineBin = installDir(t, "whisper-server")
	f.c.FFmpegDir, _ = installDir(t, "ffmpeg")
	models := t.TempDir()
	for _, m := range []struct {
		dst        *string
		engine, id string
	}{{&f.c.Model, "whisper", "small"}, {&f.c.VADModel, "vad", "silero"}} {
		*m.dst = filepath.Join(models, m.id+".bin")
		write(t, *m.dst, []byte(m.id))
		f.models = append(f.models, lock.Model{Engine: m.engine, Name: m.id, File: m.id + ".bin", SHA256: hashOf(t, *m.dst)})
	}
	return f
}

var names = []string{"engine files", "ffmpeg files", "model", "VAD model", "ffmpeg", "engine start", "gpu", "self-test"}

// run runs the doctor and returns its lines by check, after making sure they
// are the checks in want, in that order.
func (f *fixture) run(t *testing.T, fails bool, want ...string) (map[string]string, string) {
	t.Helper()
	var out bytes.Buffer
	err := Run(t.Context(), f.c, f.models, &out)
	if (err != nil) != fails {
		t.Errorf("error %v, want one: %t\n%s", err, fails, &out)
	}
	lines := map[string]string{}
	var got []string
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, " ") {
			continue // quoted output
		}
		line = strings.TrimSuffix(line, "\n")
		name, _, ok := strings.Cut(line[min(5, len(line)):], ": ")
		if !ok || !strings.HasPrefix(line, "ok   ") && !strings.HasPrefix(line, "FAIL ") {
			t.Errorf("line %q", line)
		}
		lines[name] = line
		got = append(got, name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("checks %q, want %q\n%s", got, want, &out)
	}
	entries, err := os.ReadDir(f.tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "stt-relay-") {
			t.Errorf("%s is left", e.Name())
		}
	}
	return lines, out.String()
}

// wantLines checks that each check's line starts with "ok" or "FAIL" and holds
// the text.
func wantLines(t *testing.T, lines map[string]string, want map[string][2]string) {
	t.Helper()
	for name, w := range want {
		if line := lines[name]; !strings.HasPrefix(line, w[0]+" ") || !strings.Contains(line, w[1]) {
			t.Errorf("%s: %q, want %s with %q", name, line, w[0], w[1])
		}
	}
}

func TestAllGood(t *testing.T) {
	f := newFixture(t, "healthy")
	lines, out := f.run(t, false, names...)
	if strings.Contains(out, "wasn't verified") {
		t.Errorf("engine_bin is inside engine_dir:\n%s", out)
	}
	wantLines(t, lines, map[string][2]string{
		"engine files": {"ok", f.c.EngineDir},
		"ffmpeg files": {"ok", f.c.FFmpegDir},
		"model":        {"ok", f.c.Model},
		"VAD model":    {"ok", f.c.VADModel},
		"ffmpeg":       {"ok", filepath.Join(f.c.FFmpegDir, "ffmpeg"+exe) + ", version n7.1-test"},
		"engine start": {"ok", f.c.EngineBin},
		"gpu":          {"ok", "Vulkan0"},
		"self-test":    {"ok", ""},
	})
	if strings.Contains(out, "compute buffer") {
		t.Errorf("the engine's output is shown:\n%s", out)
	}
}

func TestModels(t *testing.T) {
	t.Run("tampered", func(t *testing.T) {
		f := newFixture(t, "healthy")
		write(t, f.c.Model, []byte("other"))
		lines, _ := f.run(t, true, names...)
		wantLines(t, lines, map[string][2]string{
			"model":     {"FAIL", "sha256"},
			"VAD model": {"ok", ""},
			"self-test": {"ok", ""},
		})
	})
	t.Run("missing", func(t *testing.T) {
		f := newFixture(t, "healthy")
		os.Remove(f.c.Model)
		f.c.VADModel = ""
		lines, _ := f.run(t, true, names...)
		wantLines(t, lines, map[string][2]string{
			"model":     {"FAIL", f.c.Model},
			"VAD model": {"FAIL", "vad_model"},
		})
	})
	t.Run("not pinned", func(t *testing.T) {
		f := newFixture(t, "healthy")
		f.c.Model = filepath.Join(t.TempDir(), "mine.bin")
		write(t, f.c.Model, []byte("mine"))
		lines, _ := f.run(t, false, names...)
		wantLines(t, lines, map[string][2]string{"model": {"ok", "not pinned"}})
	})
}

func TestNoVADLine(t *testing.T) {
	without := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == "VAD model" })
	t.Run("VAD off", func(t *testing.T) {
		f := newFixture(t, "healthy")
		f.c.Whisper.VAD = false
		f.run(t, false, without...)
	})
	t.Run("parakeet", func(t *testing.T) {
		f := newFixture(t, "healthy")
		f.c.Engine = "parakeet"
		f.run(t, true, without...) // the fake doesn't answer as parakeet-server
	})
}

func TestGPU(t *testing.T) {
	for _, tt := range []struct {
		name, mode, target string
		gpu                bool
		want               [2]string
	}{
		{"on the CPU", "cpu", "linux-x64-vulkan", true, [2]string{"FAIL", ""}},
		{"a CPU build", "cpu", "linux-x64-cpu", true, [2]string{"ok", "CPU build"}},
		{"turned off", "cpu", "linux-x64-vulkan", false, [2]string{"ok", "turned off"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, tt.mode)
			f.c.Target, f.c.GPU = tt.target, tt.gpu
			lines, _ := f.run(t, tt.want[0] == "FAIL", names...)
			wantLines(t, lines, map[string][2]string{"gpu": tt.want, "self-test": {"ok", ""}})
			if tt.want[0] == "FAIL" && lines["gpu"] != "FAIL gpu: engine is running on the CPU" {
				t.Errorf("gpu: %q", lines["gpu"])
			}
		})
	}
}

func TestBadEngineDir(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, f *fixture) string{
		"tampered": func(t *testing.T, f *fixture) string {
			write(t, filepath.Join(f.c.EngineDir, "lib"), []byte("other"))
			return "remove " + f.c.EngineDir
		},
		"no manifest": func(t *testing.T, f *fixture) string {
			os.Remove(filepath.Join(f.c.EngineDir, "MANIFEST.sha256"))
			return "run install again"
		},
		"no binary": func(t *testing.T, f *fixture) string {
			f.c.EngineBin += "-gone"
			return "run install again"
		},
		"not in the config": func(t *testing.T, f *fixture) string {
			f.c.EngineDir = ""
			return "engine_dir"
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "healthy")
			want := breakIt(t, f)
			lines, _ := f.run(t, true, names...)
			wantLines(t, lines, map[string][2]string{
				"engine files": {"FAIL", want},
				"ffmpeg":       {"ok", ""},
				"engine start": {"FAIL", "not run"},
				"gpu":          {"FAIL", "not run"},
				"self-test":    {"FAIL", "not run"},
			})
		})
	}
}

// wantRan checks that the last ffmpeg to run was the one in dir.
func wantRan(t *testing.T, f *fixture, dir string) {
	t.Helper()
	ran, err := os.ReadFile(f.mark)
	if err != nil {
		t.Error(err)
		return
	}
	// By file, since a temp dir can be reached by more than one path.
	got, err1 := os.Stat(filepath.Dir(string(ran)))
	want, err2 := os.Stat(dir)
	if err1 != nil || err2 != nil || !os.SameFile(got, want) {
		t.Errorf("ran %s, want the ffmpeg in %s (%v, %v)", ran, dir, err1, err2)
	}
}

// A tampered ffmpeg isn't run, not even by the engine, which whisper-server
// does when it starts.
func TestBadFFmpegDir(t *testing.T) {
	f := newFixture(t, "probe")
	other, _ := installDir(t, "ffmpeg")
	t.Setenv("PATH", other)
	write(t, filepath.Join(f.c.FFmpegDir, "lib"), []byte("other"))
	lines, _ := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{
		"ffmpeg files": {"FAIL", "remove " + f.c.FFmpegDir},
		"ffmpeg":       {"FAIL", "not run"},
		"engine start": {"ok", ""},
		"gpu":          {"ok", ""},
		"self-test":    {"FAIL", "not run"},
	})
	wantRan(t, f, other)
}

// Taking ffmpeg_dir off the front of the PATH isn't enough if the user's PATH
// has it too.
func TestBadFFmpegDirOnPath(t *testing.T) {
	for name, spell := range map[string]func(t *testing.T, dir string) string{
		"as it is": func(t *testing.T, dir string) string { return dir + string(os.PathSeparator) },
		"by a link": func(t *testing.T, dir string) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(dir, link); err != nil {
				t.Skipf("can't make a symlink: %v", err)
			}
			return link
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "probe")
			other, _ := installDir(t, "ffmpeg")
			t.Setenv("PATH", spell(t, f.c.FFmpegDir)+string(os.PathListSeparator)+other)
			write(t, filepath.Join(f.c.FFmpegDir, "lib"), []byte("other"))
			lines, _ := f.run(t, true, names...)
			wantLines(t, lines, map[string][2]string{"engine start": {"ok", ""}})
			wantRan(t, f, other)
		})
	}
}

func TestBadFFmpegDirAndNoOther(t *testing.T) {
	f := newFixture(t, "probe")
	t.Setenv("PATH", f.c.FFmpegDir+string(os.PathListSeparator)+t.TempDir())
	write(t, filepath.Join(f.c.FFmpegDir, "lib"), []byte("other"))
	lines, _ := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{
		"engine start": {"FAIL", "started without ffmpeg_dir, which failed its check"},
		"gpu":          {"FAIL", "not run"},
		"self-test":    {"FAIL", "not run"},
	})
	if ran, err := os.ReadFile(f.mark); err == nil {
		t.Errorf("ran %s", ran)
	}
}

func TestEngineBinElsewhere(t *testing.T) {
	t.Run("outside engine_dir", func(t *testing.T) {
		f := newFixture(t, "healthy")
		_, f.c.EngineBin = installDir(t, "whisper-server")
		lines, _ := f.run(t, false, names...)
		wantLines(t, lines, map[string][2]string{
			"engine files": {"ok", "engine_bin " + f.c.EngineBin + " is outside it and wasn't verified"},
			"self-test":    {"ok", ""},
		})
	})
	t.Run("not in the manifest", func(t *testing.T) {
		f := newFixture(t, "healthy")
		body, err := os.ReadFile(f.c.EngineBin)
		if err != nil {
			t.Fatal(err)
		}
		f.c.EngineBin = filepath.Join(f.c.EngineDir, "sub", "mine"+exe)
		if err := os.Mkdir(filepath.Dir(f.c.EngineBin), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, f.c.EngineBin, body)
		lines, _ := f.run(t, true, names...)
		wantLines(t, lines, map[string][2]string{
			"engine files": {"FAIL", "isn't in its manifest"},
			"engine start": {"FAIL", "not run"},
		})
	})
}

func TestSystemFFmpegDoesNotHideOurs(t *testing.T) {
	f := newFixture(t, "healthy")
	system, bin := installDir(t, "ffmpeg")
	t.Setenv("PATH", system)
	f.c.FFmpegDir = t.TempDir()
	write(t, filepath.Join(f.c.FFmpegDir, "lib"), []byte("lib"))
	write(t, filepath.Join(f.c.FFmpegDir, "MANIFEST.sha256"),
		[]byte(hashOf(t, filepath.Join(f.c.FFmpegDir, "lib"))+"  lib\n"))
	lines, _ := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{"ffmpeg files": {"ok", ""}, "ffmpeg": {"FAIL", bin}})
	if _, err := os.Stat(f.mark); err == nil {
		t.Error("the system's ffmpeg was run")
	}
}

func TestFFmpegDoesNotRun(t *testing.T) {
	f := newFixture(t, "healthy")
	t.Setenv("STT_FFMPEG_BROKEN", "1")
	lines, out := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{"ffmpeg": {"FAIL", "127"}})
	if !strings.Contains(out, "libavcodec.so") {
		t.Errorf("ffmpeg's output isn't shown:\n%s", out)
	}
}

func TestEngineDoesNotStart(t *testing.T) {
	f := newFixture(t, "badflag")
	lines, out := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{
		"engine start": {"FAIL", "exited before it was ready"},
		"gpu":          {"FAIL", "not run"},
		"self-test":    {"FAIL", "not run"},
	})
	if !strings.Contains(out, "unknown argument: --nope") {
		t.Errorf("the engine's output isn't shown:\n%s", out)
	}
}

func TestSelfTestFails(t *testing.T) {
	f := newFixture(t, "crash")
	lines, out := f.run(t, true, names...)
	wantLines(t, lines, map[string][2]string{"engine start": {"ok", ""}, "self-test": {"FAIL", "exited"}})
	if strings.Count(out, "crashing") != 1 {
		t.Errorf("the engine's output isn't shown once:\n%s", out)
	}
}

func TestSilence(t *testing.T) {
	h := silence()
	if len(h) != 44+32000 || string(h[:4]) != "RIFF" || string(h[8:16]) != "WAVEfmt " || string(h[36:40]) != "data" {
		t.Fatalf("%d bytes, %q", len(h), h[:44])
	}
}

// cancelAt cancels when a line about the named check is written.
type cancelAt struct {
	name   string
	cancel context.CancelFunc
	b      bytes.Buffer
}

func (c *cancelAt) Write(p []byte) (int, error) {
	if strings.Contains(string(p), " "+c.name+": ") {
		c.cancel()
	}
	return c.b.Write(p)
}

func TestCancelled(t *testing.T) {
	// While the engine loads, and between the start and the self-test.
	for _, tt := range []struct{ mode, after string }{{"loading", "ffmpeg"}, {"healthy", "gpu"}} {
		t.Run(tt.mode, func(t *testing.T) {
			f := newFixture(t, tt.mode)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := &cancelAt{name: tt.after, cancel: cancel}
			if tt.mode == "loading" {
				out.cancel = func() { time.AfterFunc(300*time.Millisecond, cancel) }
			}
			err := Run(ctx, f.c, f.models, out)
			if err != context.Canceled {
				t.Errorf("error %v", err)
			}
			if strings.Contains(out.b.String(), "FAIL") {
				t.Errorf("an interrupted check is reported as failed:\n%s", &out.b)
			}
			entries, _ := os.ReadDir(f.tmp)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), "stt-relay-") {
					t.Errorf("%s is left, so the engine isn't stopped", e.Name())
				}
			}
		})
	}
}
