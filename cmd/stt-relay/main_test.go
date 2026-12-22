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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		{name: "no engine", args: "install", code: 1, want: "whisper or parakeet"},
		{name: "unknown engine", args: "install --engine x", code: 1, want: "whisper or parakeet"},
		{name: "no model", args: "install --engine whisper", code: 2, want: "  big"},
		{name: "unknown model", args: "install --engine whisper --model huge", code: 2, want: "  small"},
		{name: "no model, unsupported machine", args: "install --engine whisper",
			change: func(e *env) { e.detect = broken }, code: 2, want: "  small"},
		{name: "unsupported machine", args: "install --engine whisper --model small",
			change: func(e *env) { e.detect = broken }, code: 1, want: "NVIDIA"},
		{name: "unknown target", args: "install --engine whisper --model small --target amiga", code: 1, want: "linux-x64-vulkan"},
		{name: "parakeet on mac", args: "install --engine parakeet --target darwin-arm64-metal", code: 1, want: "issues/3"},
		{name: "no pins", args: "install --engine whisper --model small",
			change: func(e *env) { e.engines = nil }, code: 1, want: "--engines-lock"},
		{name: "no lock file", args: "install --engine whisper --model small --engines-lock nope.lock", code: 1, want: "nope.lock"},
		{name: "no data dir", args: "install --engine whisper --model small",
			change: func(e *env) { e.dataDir = func() (string, error) { return "", errors.New("no home") } }, code: 1, want: "no home"},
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

func TestInstallInterrupted(t *testing.T) {
	e, _ := testEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, _, stderr := runTest(ctx, e, "install", "--engine", "whisper", "--model", "small")
	if code != 1 || !strings.Contains(stderr, "canceled") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
}
