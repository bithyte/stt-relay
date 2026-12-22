package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/transcript"
)

func TestMain(m *testing.M) { enginetest.Main(m) }

const patience = 20 * time.Second

func sample() transcript.Transcript {
	return transcript.Transcript{
		Task: "transcribe", Language: "ro", Duration: 4, Text: "Salut lume.",
		Segments: []transcript.Segment{{ID: 0, Start: 0, End: 2, Text: "Salut lume."}},
		Words:    []transcript.Word{{Word: "Salut", Start: 0, End: 1}, {Word: "lume.", Start: 1, End: 2}},
		Engine:   "whisper", Model: "small",
	}
}

// call is what the fake runner saw.
type call struct {
	ext, language string
	data          []byte
}

// fakeRunner records uploads and runs a script. started gets a value when a
// Transcribe begins; script, when set, replaces the default answer.
type fakeRunner struct {
	mu      sync.Mutex
	calls   []call
	started chan struct{}
	script  func(ctx context.Context) (transcript.Transcript, error)
	gpu     string
}

func (f *fakeRunner) GPU() string { return f.gpu }

func (f *fakeRunner) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	data, err := os.ReadFile(in.Path)
	if err != nil {
		return transcript.Transcript{}, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, call{filepath.Ext(in.Path), in.Language, data})
	f.mu.Unlock()
	f.started <- struct{}{}
	if f.script != nil {
		return f.script(ctx)
	}
	return sample(), nil
}

func (f *fakeRunner) last(t *testing.T) call {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("the runner was never called")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type env struct {
	srv    *Server
	ts     *httptest.Server
	tmp    string
	logs   *enginetest.Log
	runner *fakeRunner
	events chan string
}

func testConfig() config.Config {
	c := config.Default("whisper")
	c.Target, c.Version, c.ModelName = "linux-x64-cpu", "v1.9.6", "small"
	c.MaxUploadMB = 1
	return c
}

// newEnv starts a server over a fake runner. Events from the server's hook are
// delivered on env.events, which is buffered, so the server never blocks.
func newEnv(t *testing.T, c config.Config) *env {
	t.Helper()
	e := &env{
		tmp: t.TempDir(), logs: enginetest.NewLog(), events: make(chan string, 1000),
		runner: &fakeRunner{started: make(chan struct{}, 100)},
	}
	t.Setenv("TMPDIR", e.tmp)
	t.Setenv("TMP", e.tmp) // Windows
	e.srv = New(c, "1.2.3", e.runner)
	e.srv.Log = log.New(e.logs, "", 0)
	e.srv.hook = func(ev string) { e.events <- ev }
	e.ts = httptest.NewServer(e.srv.Handler())
	t.Cleanup(e.ts.Close)
	return e
}

// wait blocks until the hook delivers ev, skipping other events.
func (e *env) wait(t *testing.T, ev string) {
	t.Helper()
	timeout := time.After(patience)
	for {
		select {
		case got := <-e.events:
			if got == ev {
				return
			}
		case <-timeout:
			t.Fatalf("timed out waiting for event %q", ev)
		}
	}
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

func (e *env) url() string  { return e.ts.URL + route }
func (e *env) addr() string { return e.ts.Listener.Addr().String() }

type part struct {
	name, filename string
	data           []byte
}

func field(name, value string) part { return part{name: name, data: []byte(value)} }
func filePart(filename string, data []byte) part {
	return part{name: "file", filename: filename, data: data}
}

var smallFile = filePart("a.wav", []byte("x"))

// multipartBody builds a body with the parts in the given order.
func multipartBody(t *testing.T, parts ...part) (contentType string, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		var dst io.Writer
		var err error
		if p.filename != "" {
			dst, err = w.CreateFormFile(p.name, p.filename)
		} else {
			dst, err = w.CreateFormField(p.name)
		}
		if err != nil {
			t.Fatal(err)
		}
		dst.Write(p.data)
	}
	w.Close()
	return w.FormDataContentType(), buf.Bytes()
}

func post(t *testing.T, url, ctype string, body []byte) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	return do(t, req)
}

func do(t *testing.T, req *http.Request) (int, http.Header, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

// postParts posts a normal multipart request.
func postParts(t *testing.T, e *env, parts ...part) (int, http.Header, string) {
	t.Helper()
	ctype, body := multipartBody(t, parts...)
	return post(t, e.url(), ctype, body)
}

// startPost sends a small valid upload in the background and returns a channel
// with the status code, 0 on a transport error.
func startPost(t *testing.T, ctx context.Context, url string) <-chan int {
	t.Helper()
	ch := make(chan int, 1)
	ctype, body := multipartBody(t, smallFile)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", ctype)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- 0
			return
		}
		resp.Body.Close()
		ch <- resp.StatusCode
	}()
	return ch
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(patience):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

// rawRequest sends raw bytes and reads one response.
func rawRequest(t *testing.T, addr, req string) (int, http.Header, string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	return readResponse(t, conn)
}

func readResponse(t *testing.T, conn net.Conn) (int, http.Header, string) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(patience))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// errMessage decodes the error body and checks its shape.
func errMessage(t *testing.T, body, wantType string) string {
	t.Helper()
	var v struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("error body %q is not JSON: %v", body, err)
	}
	if v.Error.Type != wantType || v.Error.Message == "" {
		t.Fatalf("error body %q: want type %q and a message", body, wantType)
	}
	return v.Error.Message
}
