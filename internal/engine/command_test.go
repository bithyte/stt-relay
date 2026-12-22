package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bithyte/stt-relay/internal/config"
)

func TestCommand(t *testing.T) {
	whisper := config.Default("whisper")
	whisper.Model = "/m/large.bin"
	whisper.VADModel = "/m/vad.bin"
	whisper.Threads = 6
	parakeet := config.Default("parakeet")
	parakeet.Model = "/m/tdt.bin"
	parakeet.Threads = 6

	const whisperBase = "--host 127.0.0.1 --port 4321 -m /m/large.bin -t 6 --convert --tmp-dir /tmp/x -bs 5 -mc 0 -ml 100000 -nlp"
	const parakeetBase = "--host 127.0.0.1 --port 4321 --model /m/tdt.bin --threads 6 --tmp-dir /tmp/x --max-upload-mb 4096"
	tests := []struct {
		name   string
		base   config.Config
		change func(*config.Config)
		want   string
	}{
		{"whisper", whisper, func(c *config.Config) {},
			whisperBase + " -l auto --vad -vm /m/vad.bin -dev 0"},
		{"whisper without VAD", whisper, func(c *config.Config) { c.Whisper.VAD = false },
			whisperBase + " -l auto -dev 0"},
		{"whisper without GPU", whisper, func(c *config.Config) { c.GPU = false; c.GPUDevice = 1 },
			whisperBase + " -l auto --vad -vm /m/vad.bin -ng"},
		{"whisper in Romanian", whisper, func(c *config.Config) { c.Language = "ro" },
			whisperBase + " -l ro --vad -vm /m/vad.bin -dev 0"},
		{"whisper, language by name", whisper, func(c *config.Config) { c.Language = "Romanian" },
			whisperBase + " -l ro --vad -vm /m/vad.bin -dev 0"},
		{"whisper, own values", whisper, func(c *config.Config) {
			c.GPUDevice = 2
			c.Whisper = config.Whisper{MaxContext: -1, BeamSize: 3}
		}, strings.NewReplacer("-bs 5", "-bs 3", "-mc 0", "-mc -1").Replace(whisperBase) + " -l auto -dev 2"},
		{"parakeet", parakeet, func(c *config.Config) {}, parakeetBase + " --gpu-device 0"},
		{"parakeet without GPU", parakeet, func(c *config.Config) { c.GPU = false }, parakeetBase + " --no-gpu"},
		{"parakeet, own values", parakeet, func(c *config.Config) { c.GPUDevice = 1; c.MaxUploadMB = 50; c.Language = "ro" },
			strings.Replace(parakeetBase, "4096", "50", 1) + " --gpu-device 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.base
			tt.change(&c)
			args, _ := Command(c, 4321, "/tmp/x")
			if want := strings.Fields(tt.want); !slices.Equal(args, want) {
				t.Errorf("got  %q\nwant %q", args, want)
			}
		})
	}
}

func TestCommandEnv(t *testing.T) {
	t.Setenv("PATH", "/old")
	t.Setenv("STT_TEST_OTHER", "kept")
	c := config.Default("whisper")
	c.FFmpegDir = filepath.Join("opt", "ffmpeg")
	_, env := Command(c, 1, "")
	for _, want := range []string{"PATH=" + c.FFmpegDir + string(os.PathListSeparator) + "/old", "STT_TEST_OTHER=kept"} {
		// Windows may spell it Path.
		if !slices.ContainsFunc(env, func(kv string) bool { return strings.EqualFold(kv, want) }) {
			t.Errorf("%q is not in %q", want, env)
		}
	}
}

func TestPrependPath(t *testing.T) {
	sep := string(os.PathListSeparator)
	tests := []struct {
		name     string
		foldCase bool
		dir      string
		env      []string
		want     []string
	}{
		{"in place", false, "/ff", []string{"A=1", "PATH=/a", "B=2"}, []string{"A=1", "PATH=/ff" + sep + "/a", "B=2"}},
		{"Windows spelling", true, "/ff", []string{"=C:=C:/x", "Path=/a", "B=2"}, []string{"=C:=C:/x", "Path=/ff" + sep + "/a", "B=2"}},
		{"Unix is case-sensitive", false, "/ff", []string{"Path=/p", "PATH=/a"}, []string{"Path=/p", "PATH=/ff" + sep + "/a"}},
		{"Windows duplicate", true, "/ff", []string{"Path=/a", "PATH=/b"}, []string{"Path=/ff" + sep + "/a"}},
		{"unset", false, "/ff", []string{"A=1"}, []string{"A=1", "PATH=/ff"}},
		// An empty entry in PATH is the current directory.
		{"empty", false, "/ff", []string{"PATH="}, []string{"PATH=/ff"}},
		{"no dir", false, "", []string{"PATH=/a"}, []string{"PATH=/a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := prependPath(tt.env, tt.dir, tt.foldCase); !slices.Equal(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
