package server

import (
	"context"
	"errors"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/transcript"
)

var _ Runner = (*Supervisor)(nil)

// ready is in the fake engine's log once per engine that got to listen.
const ready = "using Vulkan0 backend"

func supervise(t *testing.T, c config.Config) (*Supervisor, *enginetest.Log) {
	t.Helper()
	logs := enginetest.NewLog()
	s, err := NewSupervisor(t.Context(), c, logs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, logs
}

func input(t *testing.T) engine.Input {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.wav")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return engine.Input{Path: path, Language: "ro"}
}

type result struct {
	t   transcript.Transcript
	err error
}

func transcribe(s *Supervisor, ctx context.Context, in engine.Input) <-chan result {
	ch := make(chan result, 1)
	go func() {
		t, err := s.Transcribe(ctx, in)
		ch <- result{t, err}
	}()
	return ch
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestSupervisorRestarts(t *testing.T) {
	c, tmp := enginetest.Config(t, "crash")
	s, logs := supervise(t, c)
	if got := s.GPU(); got != "Vulkan0" {
		t.Errorf("GPU %q", got)
	}
	srv := New(c, "", s)
	srv.Log = log.New(logs, "", 0)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	send := func() (int, string) {
		t.Helper()
		ctype, body := multipartBody(t, smallFile, field("response_format", "text"), field("language", "ro"))
		code, _, reply := post(t, ts.URL+route, ctype, body)
		return code, reply
	}

	// The request that meets the crash fails, and isn't tried again.
	code, body := send()
	if code != 500 || errMessage(t, body, "server_error") != "transcription failed" {
		t.Fatalf("%d %s", code, body)
	}
	if n := strings.Count(logs.String(), ready); n != 1 {
		t.Errorf("%d engines, want 1", n)
	}
	enginetest.SetMode(t, "healthy")
	for range 2 {
		if code, body := send(); code != 200 || body != "language ro\n" {
			t.Fatalf("after the crash: %d %q", code, body)
		}
	}
	if n := strings.Count(logs.String(), ready); n != 2 {
		t.Errorf("%d engines, want 2", n)
	}

	// Now one that never starts again.
	s.engine.Load().Stop()
	enginetest.SetMode(t, "badflag")
	if isClosed(s.Failed()) {
		t.Fatal("Failed is closed too early")
	}
	for range 2 {
		if code, body := send(); code != 500 || errMessage(t, body, "server_error") != "transcription failed" {
			t.Fatalf("%d %s", code, body)
		}
		if !isClosed(s.Failed()) {
			t.Fatal("Failed is still open")
		}
	}
	if n := strings.Count(logs.String(), "stt-relay: starting the engine again"); n != 1+maxStarts {
		t.Errorf("%d restarts, want %d", n, 1+maxStarts)
	}
	wantEmpty(t, tmp)
}

// Requests that find the engine dead share the one that replaces it.
func TestSupervisorRestartsOnce(t *testing.T) {
	c, _ := enginetest.Config(t, "crash")
	s, logs := supervise(t, c)
	in := input(t)
	if r := recv(t, transcribe(s, t.Context(), in)); r.err == nil {
		t.Fatal("no error from the request that crashed the engine")
	}
	enginetest.SetMode(t, "healthy")
	first, second := transcribe(s, t.Context(), in), transcribe(s, t.Context(), in)
	for _, ch := range []<-chan result{first, second} {
		if r := recv(t, ch); r.err != nil || r.t.Text != "language ro" {
			t.Errorf("%q, error %v", r.t.Text, r.err)
		}
	}
	if n := strings.Count(logs.String(), ready); n != 2 {
		t.Errorf("%d engines, want 2", n)
	}
}

// Only failures in a row count.
func TestSupervisorTriesAgain(t *testing.T) {
	c, _ := enginetest.Config(t, "healthy")
	logs := enginetest.NewLog()
	failures := 0
	logs.Hook = func(line string) {
		if !strings.Contains(line, "didn't start") {
			return
		}
		if failures++; failures%(maxStarts-1) == 0 {
			os.Setenv("STT_FAKE_ENGINE", "healthy")
		}
	}
	s, err := NewSupervisor(t.Context(), c, logs)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 {
		s.engine.Load().Stop()
		enginetest.SetMode(t, "badflag")
		if _, err := s.Transcribe(t.Context(), input(t)); err != nil {
			t.Fatal(err)
		}
	}
	if failures != 2*(maxStarts-1) {
		t.Errorf("%d failures", failures)
	}
	if isClosed(s.Failed()) {
		t.Error("Failed is closed")
	}
}

func TestSupervisorFirstStartFails(t *testing.T) {
	c, tmp := enginetest.Config(t, "badflag")
	logs := enginetest.NewLog()
	_, err := NewSupervisor(t.Context(), c, logs)
	if err == nil || !strings.Contains(err.Error(), "--nope") {
		t.Errorf("error %v", err)
	}
	if n := strings.Count(logs.String(), "unknown argument"); n != 1 {
		t.Errorf("%d tries, want 1", n)
	}
	wantEmpty(t, tmp)
}

func TestSupervisorOneAtATime(t *testing.T) {
	c, _ := enginetest.Config(t, "hang")
	s, logs := supervise(t, c)
	in := input(t)
	ctx, cancel := context.WithCancel(t.Context())
	first := transcribe(s, ctx, in)
	logs.Wait(t, "hanging", 1)

	// The second doesn't reach the engine, and can give up.
	ctx2, cancel2 := context.WithCancel(t.Context())
	second := transcribe(s, ctx2, in)
	cancel2()
	if r := recv(t, second); !errors.Is(r.err, context.Canceled) {
		t.Errorf("the second ended with %v", r.err)
	}
	if len(s.slot) != 1 {
		t.Error("the first lost its slot")
	}

	third := transcribe(s, t.Context(), in)
	cancel()
	if r := recv(t, first); !errors.Is(r.err, context.Canceled) {
		t.Errorf("the first ended with %v", r.err)
	}
	logs.Wait(t, "hanging", 2) // the third's turn, on the same engine
	if n := strings.Count(logs.String(), ready); n != 1 {
		t.Errorf("%d engines, want 1", n)
	}
	s.Close()
	if r := recv(t, third); r.err == nil {
		t.Error("the third got a transcript from an engine that was stopped")
	}
}

// A request that leaves while the engine starts doesn't end the start. Close
// does, and that isn't a failure, not even in the last try.
func TestSupervisorCancelDuringRestart(t *testing.T) {
	c, tmp := enginetest.Config(t, "healthy")
	logs := enginetest.NewLog()
	failures := 0
	logs.Hook = func(line string) {
		if strings.Contains(line, "didn't start") {
			if failures++; failures == maxStarts-1 {
				os.Setenv("STT_FAKE_ENGINE", "loading")
			}
		}
	}
	s, err := NewSupervisor(t.Context(), c, logs)
	if err != nil {
		t.Fatal(err)
	}
	in := input(t)
	s.engine.Load().Stop()
	enginetest.SetMode(t, "badflag")
	ctx, cancel := context.WithCancel(t.Context())
	first := transcribe(s, ctx, in)
	logs.Wait(t, ready, 2)
	cancel()
	if r := recv(t, first); !errors.Is(r.err, context.Canceled) {
		t.Errorf("the first ended with %v", r.err)
	}
	if len(s.slot) != 1 {
		t.Error("the start was given up")
	}
	second := transcribe(s, t.Context(), in)

	closed := make(chan bool, 1)
	go func() { s.Close(); closed <- true }()
	recv(t, closed)
	if r := recv(t, second); r.err == nil {
		t.Error("the second got a transcript from an engine that never started")
	}
	if isClosed(s.Failed()) {
		t.Error("Failed is closed")
	}
	if n := strings.Count(logs.String(), ready); n != 2 {
		t.Errorf("%d engines, want 2", n)
	}
	wantEmpty(t, tmp)
}

func TestSupervisorClose(t *testing.T) {
	c, tmp := enginetest.Config(t, "hang")
	s, logs := supervise(t, c)
	running := transcribe(s, t.Context(), input(t))
	logs.Wait(t, "hanging", 1)
	s.Close()
	wantEmpty(t, tmp)
	if r := recv(t, running); r.err == nil {
		t.Error("no error for the running request")
	}
	s.Close() // again does nothing
	if _, err := s.Transcribe(t.Context(), input(t)); err == nil {
		t.Error("no error after Close")
	}
	if isClosed(s.Failed()) {
		t.Error("Failed is closed")
	}
	if n := strings.Count(logs.String(), ready); n != 1 {
		t.Errorf("%d engines, want 1", n)
	}
}
