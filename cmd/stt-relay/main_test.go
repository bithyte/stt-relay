package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/lock"
)

func writeFile(t *testing.T, path string, body []byte) lock.Model {
	t.Helper()
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash // C:/x
	}
	sum := sha256.Sum256(body)
	u := url.URL{Scheme: "file", Path: slash}
	return lock.Model{URL: u.String(), SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)), File: filepath.Base(path)}
}

func archive(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// testEnv is a machine with temp dirs and file:// pins: no network and nothing
// of the user's. The lock file it returns lists the engine pins.
func testEnv(t *testing.T) (env, string) {
	t.Helper()
	src, data, conf := t.TempDir(), t.TempDir(), t.TempDir()
	var lines string
	var pins []lock.Artifact
	for _, a := range []struct{ name, target, bin string }{
		{"whisper", "linux-x64-cpu", "whisper-server"},
		{"ffmpeg", "linux-x64", "ffmpeg"},
	} {
		p := writeFile(t, filepath.Join(src, a.name+".tar.gz"), archive(t, a.bin))
		pins = append(pins, lock.Artifact{Name: a.name, Target: a.target, Version: "v1", URL: p.URL, SHA256: p.SHA256})
		lines += fmt.Sprintf("%s %s v1 %s %s\n", a.name, a.target, p.URL, p.SHA256)
	}
	lockFile := filepath.Join(src, "engines.lock")
	writeFile(t, lockFile, []byte(lines))

	model := func(engine, name string) lock.Model {
		m := writeFile(t, filepath.Join(src, name+".bin"), []byte(name))
		m.Engine, m.Name = engine, name
		return m
	}
	return env{
		engines:   pins,
		models:    []lock.Model{model("whisper", "small"), model("whisper", "big"), model("vad", "silero"), model("parakeet", "tdt")},
		detect:    func() (string, error) { return "linux-x64-cpu", nil },
		dataDir:   func() (string, error) { return data, nil },
		configDir: func() (string, error) { return conf, nil },
	}, lockFile
}

func runTest(ctx context.Context, e env, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(ctx, args, e, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestExitCodes(t *testing.T) {
	broken := func() (string, error) { return "", errors.New("no NVIDIA driver found") }
	tests := []struct {
		name   string
		args   string
		change func(*env)
		code   int
		want   string // on stderr
	}{
		{name: "no arguments", args: "", code: 2, want: "usage:"},
		{name: "unknown command", args: "frobnicate", code: 2, want: "usage:"},
		{name: "version with more", args: "--version x", code: 2, want: "usage:"},
		{name: "help", args: "-h", code: 0, want: "install"},
		{name: "install help", args: "install -h", code: 0, want: "-engines-lock"},
		{name: "unknown flag", args: "install --frob", code: 2, want: "frob"},
		{name: "stray argument", args: "install --engine whisper --model small extra", code: 2, want: `"extra"`},
		{name: "no engine", args: "install", code: 2, want: "whisper or parakeet"},
		{name: "unknown engine", args: "install --engine x", code: 2, want: "whisper or parakeet"},
		{name: "no model", args: "install --engine whisper", code: 2, want: "  big"},
		{name: "unknown model", args: "install --engine whisper --model huge", code: 2, want: "  small"},
		{name: "no model, unsupported machine", args: "install --engine whisper",
			change: func(e *env) { e.detect = broken }, code: 2, want: "  small"},
		{name: "unsupported machine", args: "install --engine whisper --model small",
			change: func(e *env) { e.detect = broken }, code: 1, want: "NVIDIA"},
		{name: "unknown target", args: "install --engine whisper --model small --target amiga", code: 2, want: "linux-x64-vulkan"},
		{name: "parakeet on Windows", args: "install --engine parakeet --target windows-x64-cuda12", code: 1, want: "no parakeet build for Windows"},
		{name: "no pins", args: "install --engine whisper --model small",
			change: func(e *env) { e.engines = nil }, code: 1, want: "--engines-lock"},
		{name: "no lock file", args: "install --engine whisper --model small --engines-lock nope.lock", code: 1, want: "nope.lock"},
		{name: "no data dir", args: "install --engine whisper --model small",
			change: func(e *env) { e.dataDir = func() (string, error) { return "", errors.New("no home") } }, code: 1, want: "no home"},
		{name: "serve help", args: "serve -h", code: 0, want: "-token"},
		{name: "serve, stray argument", args: "serve x", code: 2, want: `"x"`},
		{name: "serve, nothing installed", args: "serve", code: 1, want: "run `stt-relay install --engine NAME`"},
		{name: "serve, engine not installed", args: "serve --engine whisper", code: 1, want: "run `stt-relay install --engine whisper`"},
		{name: "serve, no such config", args: "serve --config nope.json", code: 1, want: "nope.json"},
		{name: "serve, unknown engine", args: "serve --engine x", code: 2, want: "whisper, parakeet"},
		{name: "serve, port not a number", args: "serve --port x", code: 2, want: "-port"},
		{name: "serve, port 0", args: "serve --port 0", code: 2, want: "-port"},
		{name: "serve, port too high", args: "serve --port 65536", code: 2, want: "-port"},
		{name: "serve, empty host", args: "serve --host=", code: 2, want: "-host"},
		{name: "serve, empty token", args: "serve --token=", code: 2, want: "-token"},
		{name: "transcribe help", args: "transcribe -h", code: 0, want: "FILE..."},
		{name: "transcribe, no files", args: "transcribe", code: 2, want: "no files"},
		{name: "transcribe, unknown flag", args: "transcribe x.mp3 --frob", code: 2, want: "frob"},
		{name: "transcribe, nothing installed", args: "transcribe x.mp3", code: 1, want: "run `stt-relay install --engine NAME`"},
		{name: "transcribe, unknown engine", args: "transcribe --engine x x.mp3", code: 2, want: "whisper, parakeet"},
		{name: "transcribe, unknown format", args: "transcribe --format srt,doc x.mp3", code: 2, want: `"doc"`},
		{name: "transcribe, empty format", args: "transcribe --format json, x.mp3", code: 2, want: "json, srt and txt"},
		{name: "transcribe, empty out", args: "transcribe --out= x.mp3", code: 2, want: "-out"},
		{name: "transcribe, same outputs", args: "transcribe a/x.mp4 b/x.mp4 --out dir", code: 2, want: "a/x.mp4 and b/x.mp4"},
		{name: "transcribe, unknown language", args: "transcribe --language klingon x.mp3", code: 2, want: `"klingon"`},
		{name: "transcribe, model without server", args: "transcribe --model small x.mp3", code: 2, want: "--model"},
		{name: "transcribe, token without server", args: "transcribe --token hunter2 x.mp3", code: 2, want: "--token"},
		{name: "transcribe, engine with server", args: "transcribe --server http://h --engine whisper x.mp3", code: 2, want: "--engine"},
		{name: "transcribe, config with server", args: "transcribe --server http://h --config c.json x.mp3", code: 2, want: "--config"},
		{name: "transcribe, empty server", args: "transcribe --server= x.mp3", code: 2, want: "-server"},
		{name: "transcribe, bad server", args: "transcribe --server h:1 x.mp3", code: 2, want: "http://"},
		{name: "doctor help", args: "doctor -h", code: 0, want: "-engine"},
		{name: "doctor, stray argument", args: "doctor x", code: 2, want: `"x"`},
		{name: "doctor, nothing installed", args: "doctor", code: 1, want: "run `stt-relay install --engine NAME`"},
		{name: "doctor, unknown engine", args: "doctor --engine x", code: 2, want: "whisper, parakeet"},
		{name: "no config dir", args: "install --engine whisper --model small",
			change: func(e *env) { e.configDir = func() (string, error) { return "", errors.New("no home") } }, code: 1, want: "no home"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _ := testEnv(t)
			if tt.change != nil {
				tt.change(&e)
			}
			code, _, stderr := runTest(context.Background(), e, strings.Fields(tt.args)...)
			if code != tt.code {
				t.Errorf("exit %d, want %d\n%s", code, tt.code, stderr)
			}
			if !strings.Contains(stderr, tt.want) {
				t.Errorf("stderr lacks %q:\n%s", tt.want, stderr)
			}
		})
	}
}

func TestVersion(t *testing.T) {
	code, stdout, _ := runTest(context.Background(), env{}, "--version")
	if code != 0 || stdout != "stt-relay dev\n" {
		t.Errorf("exit %d, output %q", code, stdout)
	}
}

func TestInstall(t *testing.T) {
	e, _ := testEnv(t)
	code, _, stderr := runTest(context.Background(), e, "install", "--engine", "whisper", "--model", "small")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	dir, _ := e.configDir()
	if _, err := os.Stat(filepath.Join(dir, "whisper.json")); err != nil {
		t.Error(err)
	}
}

func TestInstallFlags(t *testing.T) {
	e, lockFile := testEnv(t)
	e.engines = nil // the file replaces them
	e.detect = func() (string, error) { return "", errors.New("must not be asked") }
	e.configDir = e.detect
	config := filepath.Join(t.TempDir(), "my.json")
	code, stdout, stderr := runTest(context.Background(), e, "install", "--engine", "whisper", "--model", "small",
		"--target", "linux-x64-cpu", "--config", config, "--engines-lock", lockFile)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, stderr)
	}
	if !strings.Contains(stdout, config) {
		t.Errorf("output does not name %s:\n%s", config, stdout)
	}
	if _, err := os.Stat(config); err != nil {
		t.Error(err)
	}
}

// Another model doesn't move an engine to another build. The one detected may
// have changed, or not be what the user chose.
func TestInstallKeepsTarget(t *testing.T) {
	e, _ := testEnv(t)
	for _, a := range e.engines {
		if a.Name == "whisper" {
			a.Target = "linux-x64-vulkan"
			e.engines = append(e.engines, a)
		}
	}
	dir, _ := e.configDir()
	path := config.Path(dir, "whisper")
	for _, step := range []struct{ detected, flags, want string }{
		{"linux-x64-cpu", "", "linux-x64-cpu"},
		{"linux-x64-vulkan", "", "linux-x64-cpu"},
		{"linux-x64-cpu", "--target linux-x64-vulkan", "linux-x64-vulkan"},
		{"", "", "linux-x64-vulkan"}, // nothing is detected if it isn't needed
	} {
		e.detect = func() (string, error) {
			if step.detected == "" {
				return "", errors.New("must not be asked")
			}
			return step.detected, nil
		}
		args := append([]string{"install", "--engine", "whisper", "--model", "small"}, strings.Fields(step.flags)...)
		code, stdout, stderr := runTest(context.Background(), e, args...)
		if code != 0 {
			t.Fatalf("%+v: exit %d\n%s", step, code, stderr)
		}
		c, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if c.Target != step.want {
			t.Errorf("%+v: installed %s", step, c.Target)
		}
		if told := strings.Contains(stdout, "keeping target "+step.want); told != (step.flags == "" && step.want != step.detected) {
			t.Errorf("%+v: it says\n%s", step, stdout)
		}
	}

	// A broken config is told about, not taken for none.
	writeFile(t, path, []byte("{"))
	if code, _, stderr := runTest(context.Background(), e, "install", "--engine", "whisper", "--model", "small"); code != 1 || !strings.Contains(stderr, path) {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

func TestInstallInterrupted(t *testing.T) {
	e, _ := testEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, _, stderr := runTest(ctx, e, "install", "--engine", "whisper", "--model", "small")
	if code != 1 || !strings.Contains(stderr, "canceled") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

// installed is a machine whose only engine is whisper, with c as its config.
func installed(t *testing.T, c config.Config) env {
	t.Helper()
	dir := t.TempDir()
	if err := config.Save(config.Path(dir, "whisper"), c); err != nil {
		t.Fatal(err)
	}
	return env{configDir: func() (string, error) { return dir, nil }}
}

// serving is a running serve command.
type serving struct {
	url    string
	stderr *enginetest.Log
	stop   context.CancelFunc
	exit   chan int
}

// startServe saves c as the whisper config and runs serve on a free port.
func startServe(t *testing.T, c config.Config, args ...string) *serving {
	t.Helper()
	e := installed(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	port := freePort(t)
	s := &serving{url: "http://127.0.0.1:" + port, stderr: enginetest.NewLog(), stop: cancel, exit: make(chan int, 1)}
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		s.exit <- run(ctx, append([]string{"serve", "--port", port}, args...), e, io.Discard, s.stderr)
	}()
	t.Cleanup(func() {
		cancel()
		// Or the engine may outlive the test binary, which Windows can't delete then.
		select {
		case <-gone:
		case <-time.After(20 * time.Second):
			t.Error("serve is still running")
		}
	})
	return s
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func (s *serving) wantExit(t *testing.T, want int) {
	t.Helper()
	select {
	case code := <-s.exit:
		if code != want {
			t.Errorf("exit %d, want %d\n%s", code, want, s.stderr)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("serve is still running\n%s", s.stderr)
	}
}

// do sends a request once serve listens. The code is 0 if there's no answer.
func (s *serving) do(t *testing.T, method, path, token string, upload bool) (int, string) {
	t.Helper()
	s.stderr.Wait(t, "listening on", 1)
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	if upload {
		part, _ := w.CreateFormFile("file", "a.wav")
		part.Write([]byte("x"))
	}
	w.Close()
	req, err := http.NewRequest(method, s.url+path, &form)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err.Error()
	}
	return resp.StatusCode, string(body)
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("%v left in %s", entries, dir)
	}
}

const transcriptions = "/v1/audio/transcriptions"

func TestServe(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	c, tmp := enginetest.Config(t, "healthy")
	c.ModelName, c.Language = "small", "ro"
	s := startServe(t, c)
	if code, body := s.do(t, "GET", "/v1/info", "", false); code != 200 || !strings.Contains(body, `"version":"dev"`) ||
		!strings.Contains(body, `"gpu_device":"Vulkan0"`) {
		t.Errorf("info: %d %s", code, body)
	}
	if code, body := s.do(t, "POST", transcriptions, "", true); code != 200 || body != `{"text":"language ro"}` {
		t.Errorf("transcription: %d %s", code, body)
	}
	s.stop()
	s.wantExit(t, 0)
	wantEmpty(t, tmp)
	if strings.Contains(s.stderr.String(), "no token") {
		t.Errorf("a warning about the token on loopback:\n%s", s.stderr)
	}
}

func TestServeStoppedWhileTranscribing(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	c, tmp := enginetest.Config(t, "hang")
	s := startServe(t, c)
	s.stderr.Wait(t, "listening on", 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if code, body := s.do(t, "POST", transcriptions, "", true); code != 503 {
			t.Errorf("%d %s", code, body)
		}
	}()
	s.stderr.Wait(t, "hanging", 1)
	s.stop()
	s.wantExit(t, 0)
	<-done
	wantEmpty(t, tmp)
}

func TestServeStoppedWhileLoading(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	c, tmp := enginetest.Config(t, "loading")
	s := startServe(t, c)
	s.stderr.Wait(t, "Vulkan0", 1)
	s.stop()
	s.wantExit(t, 0)
	wantEmpty(t, tmp)
}

func TestServeToken(t *testing.T) {
	for _, tt := range []struct {
		name, flag, env, want string
	}{
		{"flag", "from-flag", "from-env", "from-flag"},
		{"environment", "", "from-env", "from-env"},
		{"config", "", "", "from-config"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("STT_RELAY_TOKEN", tt.env)
			c, _ := enginetest.Config(t, "healthy")
			c.Token = "from-config"
			var args []string
			if tt.flag != "" {
				args = []string{"--token", tt.flag}
			}
			s := startServe(t, c, args...)
			for _, token := range []string{"from-flag", "from-env", "from-config"} {
				want := 401
				if token == tt.want {
					want = 200
				}
				if code, _ := s.do(t, "GET", "/v1/info", token, false); code != want {
					t.Errorf("%s: %d, want %d", token, code, want)
				}
			}
			s.stop()
			s.wantExit(t, 0)
			if strings.Contains(s.stderr.String(), "from-") {
				t.Errorf("a token is in the log:\n%s", s.stderr)
			}
		})
	}
}

func TestServeWarnsWithoutToken(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	for _, token := range []string{"", "secret"} {
		c, _ := enginetest.Config(t, "healthy")
		c.Token = token
		s := startServe(t, c, "--host", "0.0.0.0")
		s.do(t, "GET", "/health", "", false)
		s.stop()
		s.wantExit(t, 0)
		if got := strings.Contains(s.stderr.String(), "no token"); got != (token == "") {
			t.Errorf("token %q, warned: %t\n%s", token, got, s.stderr)
		}
	}
}

func TestServeEngineFails(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	t.Run("at first", func(t *testing.T) {
		c, tmp := enginetest.Config(t, "badflag")
		s := startServe(t, c)
		s.wantExit(t, 1)
		if !strings.Contains(s.stderr.String(), "whisper-server exited before it was ready") {
			t.Errorf("stderr:\n%s", s.stderr)
		}
		wantEmpty(t, tmp)
	})
	t.Run("later", func(t *testing.T) {
		c, tmp := enginetest.Config(t, "crash")
		s := startServe(t, c)
		if code, body := s.do(t, "POST", transcriptions, "", true); code != 500 {
			t.Errorf("the request that crashed it: %d %s", code, body)
		}
		enginetest.SetMode(t, "badflag")
		// 503 if serve is quicker to shut down than to answer.
		if code, body := s.do(t, "POST", transcriptions, "", true); code != 500 && code != 503 {
			t.Errorf("the next: %d %s", code, body)
		}
		s.wantExit(t, 1)
		wantEmpty(t, tmp)
	})
}

func TestServePortTaken(t *testing.T) {
	t.Setenv("STT_RELAY_TOKEN", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, tmp := enginetest.Config(t, "healthy")
	c.Port = ln.Addr().(*net.TCPAddr).Port
	path := filepath.Join(t.TempDir(), "my.json")
	if err := config.Save(path, c); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runTest(context.Background(), env{}, "serve", "--config", path)
	if code != 1 || !strings.Contains(stderr, strconv.Itoa(c.Port)) || strings.Contains(stderr, "Vulkan0") {
		t.Errorf("exit %d\n%s", code, stderr) // Vulkan0 would mean that the engine was started first
	}
	wantEmpty(t, tmp)

	code, _, stderr = runTest(context.Background(), env{}, "serve", "--config", path, "--engine", "parakeet")
	if code != 2 || !strings.Contains(stderr, "is for whisper") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}

func TestDoctor(t *testing.T) {
	// Nothing of this config is installed but the engine binary, so the checks
	// fail and nothing is run.
	c, _ := enginetest.Config(t, "healthy")
	e := installed(t, c)
	code, stdout, stderr := runTest(t.Context(), e, "doctor")
	if code != 1 || !strings.Contains(stdout, "FAIL engine files:") || !strings.Contains(stdout, "FAIL self-test: not run") ||
		!strings.Contains(stderr, "checks failed") {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}

	path := filepath.Join(t.TempDir(), "my.json")
	if err := config.Save(path, c); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runTest(t.Context(), env{}, "doctor", "--config", path, "--engine", "whisper")
	if code != 1 || !strings.Contains(stdout, "FAIL engine files:") {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
}
