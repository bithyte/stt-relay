package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

func TestFormats(t *testing.T) {
	e := newEnv(t, testConfig())
	render := func(format string, words bool) string {
		b, _, err := transcript.Render(sample(), format, words)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	format := func(f string) part { return field("response_format", f) }
	granularity := func(g string) part { return field("timestamp_granularities[]", g) }
	const jsonType, textType = "application/json; charset=utf-8", "text/plain; charset=utf-8"
	tests := []struct {
		name  string
		parts []part
		want  string
		ctype string
	}{
		{"default", nil, render("json", false), jsonType},
		{"empty", []part{format("")}, render("json", false), jsonType},
		{"json", []part{format("json")}, render("json", false), jsonType},
		{"text", []part{format("text")}, render("text", false), textType},
		{"srt", []part{format("srt")}, render("srt", false), textType},
		{"vtt", []part{format("vtt")}, render("vtt", false), "text/vtt; charset=utf-8"},
		{"verbose_json", []part{format("verbose_json")}, render("verbose_json", false), jsonType},
		{"segments only", []part{format("verbose_json"), granularity("segment")}, render("verbose_json", false), jsonType},
		{"words", []part{format("verbose_json"), granularity("segment"), granularity("word")}, render("verbose_json", true), jsonType},
		{"words, with spaces", []part{format(" verbose_json "), granularity(" word\r\n")}, render("verbose_json", true), jsonType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The fields may come before or after the file.
			for _, parts := range [][]part{append([]part{smallFile}, tt.parts...), append(tt.parts, smallFile)} {
				code, hdr, body := postParts(t, e, parts...)
				if code != 200 || body != tt.want {
					t.Errorf("%d\n%s\nwant\n%s", code, body, tt.want)
				}
				if got := hdr.Get("Content-Type"); got != tt.ctype {
					t.Errorf("Content-Type %q, want %q", got, tt.ctype)
				}
				if v, ok := hdr["X-Stt-Relay-Warnings"]; ok {
					t.Errorf("a warnings header without warnings: %q", v)
				}
			}
		})
	}

	before := e.runner.count()
	code, _, body := postParts(t, e, format("xml"), smallFile)
	if code != 400 || !strings.Contains(errMessage(t, body, "invalid_request_error"), "response_format") {
		t.Errorf("xml: %d %s", code, body)
	}
	if e.runner.count() != before {
		t.Error("the runner was called for an unknown format")
	}
}

func TestModelIgnored(t *testing.T) {
	e := newEnv(t, testConfig())
	code, _, body := postParts(t, e, field("model", "whisper-1"), field("response_format", "verbose_json"), smallFile)
	if code != 200 || !strings.Contains(body, `"model":"small"`) {
		t.Errorf("%d %s", code, body)
	}
}

func TestLanguage(t *testing.T) {
	e := newEnv(t, testConfig())
	for sent, want := range map[string]string{"ro": "ro", " Romanian ": "Romanian", "auto": "auto", "": "", " ": ""} {
		if code, _, body := postParts(t, e, smallFile, field("language", sent)); code != 200 {
			t.Fatalf("language %q: %d %s", sent, code, body)
		}
		if got := e.runner.last(t).language; got != want {
			t.Errorf("language %q reached the runner as %q, want %q", sent, got, want)
		}
	}
}

// An unknown language is refused at once, not after the wait for a turn.
func TestUnknownLanguage(t *testing.T) {
	e := newEnv(t, testConfig())
	release := blockingRunner(e)
	running := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	code, _, body := postParts(t, e, smallFile, field("language", "klingon"))
	if code != 400 || !strings.Contains(errMessage(t, body, "invalid_request_error"), "klingon") {
		t.Errorf("%d %s", code, body)
	}
	release()
	if code := recv(t, running); code != 200 {
		t.Errorf("the running request got %d", code)
	}
	if n := e.runner.count(); n != 1 {
		t.Errorf("the runner was called %d times, want 1", n)
	}
}

func TestUploadReachesRunner(t *testing.T) {
	e := newEnv(t, testConfig())
	payload := "RIFF\r\n\x00\x00audio\r\n--not-a-boundary\r\n\x00"
	for filename, want := range map[string]string{
		"a.webm": ".webm", "../a.b.M4A": ".M4A", "noext": "", "a.": "", "x.we;bm": "", "a.1234567890": "",
	} {
		if code, _, body := postParts(t, e, filePart(filename, []byte(payload))); code != 200 {
			t.Fatalf("%q: %d %s", filename, code, body)
		}
		if got := e.runner.last(t); got.ext != want || string(got.data) != payload {
			t.Errorf("%q: the runner saw extension %q, data %q", filename, got.ext, got.data)
		}
	}
	wantEmpty(t, e.tmp)
}

func TestMissingFile(t *testing.T) {
	e := newEnv(t, testConfig())
	for name, parts := range map[string][]part{
		"no file":    {field("model", "m")},
		"empty file": {filePart("a.wav", nil)},
	} {
		code, _, body := postParts(t, e, parts...)
		if code != 400 || !strings.Contains(errMessage(t, body, "invalid_request_error"), "file") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	wantEmpty(t, e.tmp)
}

func TestBadRequests(t *testing.T) {
	e := newEnv(t, testConfig())
	ctype, body := multipartBody(t, smallFile)
	head := "POST " + route + " HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Type: " + ctype + "\r\n"
	raw := func(rest string) func() (int, http.Header, string) {
		return func() (int, http.Header, string) { return rawRequest(t, e.addr(), head+rest) }
	}
	posted := func(ctype string, body []byte) func() (int, http.Header, string) {
		return func() (int, http.Header, string) { return post(t, e.url(), ctype, body) }
	}
	many := make([]part, maxFieldValues+1)
	for i := range many {
		many[i] = field("language", "ro")
	}
	manyType, manyBody := multipartBody(t, append(many, smallFile)...)
	longType, longField := multipartBody(t, field("prompt", strings.Repeat("a", maxFieldBytes+1)), smallFile)
	for _, tt := range []struct {
		name string
		send func() (int, http.Header, string)
		want int
	}{
		{"JSON", posted("application/json", []byte("{}")), 400},
		{"no content type", posted("", []byte("x")), 400},
		{"no boundary", posted("multipart/form-data", body), 400},
		{"garbage", posted(ctype, []byte("this is not multipart")), 400},
		{"cut short", posted(ctype, body[:len(body)-10]), 400},
		{"long field", posted(longType, longField), 400},
		{"too many values", posted(manyType, manyBody), 400},
		{"no length", raw("\r\n"), 411},
		{"length 0", raw("Content-Length: 0\r\n\r\n"), 413},
		{"no chunks", raw("Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n"), 413},
		{"bad chunk", raw("Transfer-Encoding: chunked\r\n\r\nZZZ\r\nabc\r\n0\r\n\r\n"), 400},
	} {
		code, _, body := tt.send()
		if code != tt.want {
			t.Errorf("%s: %d %s, want %d", tt.name, code, body, tt.want)
			continue
		}
		errMessage(t, body, "invalid_request_error")
	}
	if n := e.runner.count(); n != 0 {
		t.Errorf("the runner was called %d times", n)
	}
	wantEmpty(t, e.tmp)
}

func TestTooLarge(t *testing.T) {
	e := newEnv(t, testConfig())
	const limit = 1 << 20
	sized := func(n int) (string, []byte) {
		_, empty := multipartBody(t, filePart("a.wav", nil))
		return multipartBody(t, filePart("a.wav", make([]byte, n-len(empty)))) // boundaries are all as long
	}
	chunked := func(ctype string, body []byte) string {
		return fmt.Sprintf("POST %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Type: %s\r\n"+
			"Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", route, ctype, len(body), body)
	}

	ctype, body := sized(limit)
	if code, _, reply := post(t, e.url(), ctype, body); code != 200 {
		t.Errorf("at the limit: %d %s", code, reply)
	}
	if code, _, reply := rawRequest(t, e.addr(), chunked(ctype, body)); code != 200 {
		t.Errorf("chunked, at the limit: %d %s", code, reply)
	}
	ctype, body = sized(limit + 1)
	code, _, reply := rawRequest(t, e.addr(), chunked(ctype, body))
	if code != 413 {
		t.Errorf("chunked, over the limit: %d %s", code, reply)
	}
	errMessage(t, reply, "invalid_request_error")

	// With a length that is over, the answer doesn't wait for the body.
	code, _, reply = rawRequest(t, e.addr(), fmt.Sprintf("POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\nContent-Type: %s\r\n\r\n",
		route, limit+1, ctype))
	if code != 413 {
		t.Errorf("over the limit: %d %s", code, reply)
	}
	errMessage(t, reply, "invalid_request_error")
	if n := e.runner.count(); n != 2 {
		t.Errorf("the runner was called %d times, want 2", n)
	}
	wantEmpty(t, e.tmp)
}

func TestAuth(t *testing.T) {
	c := testConfig()
	c.Token = "s3cret"
	e := newEnv(t, c)
	send := func(method, path, auth string) (int, http.Header, string) {
		t.Helper()
		req := method + " " + path + " HTTP/1.1\r\nHost: x\r\n"
		if auth != "" {
			req += "Authorization: " + auth + "\r\n"
		}
		// The body is announced and never sent, so a server that wants to see
		// any of it before it answers makes this time out.
		return rawRequest(t, e.addr(), req+"Content-Type: multipart/form-data; boundary=b\r\nContent-Length: 500\r\n\r\n")
	}
	for _, target := range []string{"POST " + route, "GET /v1/info", "GET /nope", "POST /health", "GET /health/", "GET //health"} {
		method, path, _ := strings.Cut(target, " ")
		for _, auth := range []string{"", "Bearer", "Bearer ", "Bearer wrong", "Bearer s3cre", "Bearer s3cret2", "Basic s3cret", "s3cret"} {
			code, hdr, body := send(method, path, auth)
			if code != 401 || hdr.Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("%s with %q: %d, WWW-Authenticate %q", target, auth, code, hdr.Get("WWW-Authenticate"))
				continue
			}
			errMessage(t, body, "invalid_request_error")
		}
	}
	if code, _, _ := rawRequest(t, e.addr(), "GET /health HTTP/1.1\r\nHost: x\r\n\r\n"); code != 200 {
		t.Errorf("GET /health: %d", code)
	}

	for _, auth := range []string{"Bearer s3cret", "bearer s3cret"} {
		ctype, body := multipartBody(t, smallFile)
		req, _ := http.NewRequest("POST", e.url(), strings.NewReader(string(body)))
		req.Header.Set("Content-Type", ctype)
		req.Header.Set("Authorization", auth)
		if code, _, body := do(t, req); code != 200 {
			t.Errorf("%q: %d %s", auth, code, body)
		}
	}
	if strings.Contains(e.logs.String(), "s3cret") {
		t.Errorf("the token is in the log:\n%s", e.logs)
	}
}

func TestHealth(t *testing.T) {
	e := newEnv(t, testConfig())
	release := blockingRunner(e)
	running := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	req, _ := http.NewRequest("GET", e.ts.URL+"/health", nil)
	if code, _, body := do(t, req); code != 200 || body != `{"status":"ok"}` {
		t.Errorf("%d %s", code, body)
	}
	release()
	recv(t, running)
}

func TestNotFound(t *testing.T) {
	e := newEnv(t, testConfig())
	for _, target := range []string{"GET /", "POST /x", "GET " + route, "POST /health", "POST /v1/info"} {
		method, path, _ := strings.Cut(target, " ")
		req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader("x"))
		code, _, body := do(t, req)
		if code != 404 {
			t.Errorf("%s: %d, want 404", target, code)
			continue
		}
		errMessage(t, body, "invalid_request_error")
	}
}

func TestInfo(t *testing.T) {
	e := newEnv(t, testConfig())
	for _, gpu := range []string{"Vulkan0", ""} {
		e.runner.gpu = gpu
		req, _ := http.NewRequest("GET", e.ts.URL+"/v1/info", nil)
		code, _, body := do(t, req)
		var got map[string]any
		if err := json.Unmarshal([]byte(body), &got); code != 200 || err != nil {
			t.Fatalf("%d %s", code, body)
		}
		want := map[string]any{
			"engine": "whisper", "model": "small", "target": "linux-x64-cpu", "version": "1.2.3",
			"engine_version": "v1.9.6", "gpu": gpu != "", "gpu_device": gpu,
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %v\nwant %v", got, want)
		}
	}
}

func TestWarnings(t *testing.T) {
	e := newEnv(t, testConfig())
	warnings := []string{"possible loop: \"Mulțumesc\n𝄞\" 7 times", "nearly empty\x7f"}
	e.runner.script = func(context.Context) (transcript.Transcript, error) {
		tr := sample()
		tr.Warnings = warnings
		return tr, nil
	}
	const want = `["possible loop: \"Mul\u021bumesc\n\ud834\udd1e\" 7 times","nearly empty\u007f"]`
	for _, format := range []string{"json", "text", "verbose_json", "srt", "vtt"} {
		code, hdr, body := postParts(t, e, field("response_format", format), smallFile)
		if code != 200 {
			t.Fatalf("%s: %d %s", format, code, body)
		}
		got := hdr.Get("X-Stt-Relay-Warnings")
		if got != want {
			t.Errorf("%s: header\n%s\nwant\n%s", format, got, want)
		}
		var decoded []string
		if err := json.Unmarshal([]byte(got), &decoded); err != nil || !reflect.DeepEqual(decoded, warnings) {
			t.Errorf("%s: the header decodes to %q, %v", format, decoded, err)
		}
		if format == "verbose_json" {
			var v struct{ Warnings []string }
			if err := json.Unmarshal([]byte(body), &v); err != nil || !reflect.DeepEqual(v.Warnings, warnings) {
				t.Errorf("warnings %q, %v", v.Warnings, err)
			}
		}
	}
}

func TestManyWarnings(t *testing.T) {
	e := newEnv(t, testConfig())
	var warnings []string
	for i := range headerWarnings + 5 {
		warnings = append(warnings, fmt.Sprintf("warning %d", i))
	}
	e.runner.script = func(context.Context) (transcript.Transcript, error) {
		tr := sample()
		tr.Warnings = warnings
		return tr, nil
	}
	_, hdr, body := postParts(t, e, field("response_format", "verbose_json"), smallFile)
	var header []string
	if err := json.Unmarshal([]byte(hdr.Get("X-Stt-Relay-Warnings")), &header); err != nil || !reflect.DeepEqual(header, warnings[:headerWarnings]) {
		t.Errorf("header %q, %v", header, err)
	}
	var v struct{ Warnings []string }
	if err := json.Unmarshal([]byte(body), &v); err != nil || !reflect.DeepEqual(v.Warnings, warnings) {
		t.Errorf("body %q, %v", v.Warnings, err)
	}
}

func TestRunnerErrors(t *testing.T) {
	e := newEnv(t, testConfig())
	fail := func(err error) (int, string) {
		e.runner.script = func(context.Context) (transcript.Transcript, error) { return transcript.Transcript{}, err }
		code, _, body := postParts(t, e, filePart("private.m4a", []byte("x")))
		wantEmpty(t, e.tmp)
		return code, body
	}
	code, body := fail(fmt.Errorf("wrapped: %w", engine.InputError{Msg: "could not decode audio"}))
	if msg := errMessage(t, body, "invalid_request_error"); code != 400 || msg != "could not decode audio" {
		t.Errorf("input error: %d %q", code, msg)
	}
	code, body = fail(errors.New("open /home/me/x: exploded"))
	if msg := errMessage(t, body, "server_error"); code != 500 || msg != "transcription failed" {
		t.Errorf("other error: %d %q", code, msg)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "open /home/me/x: exploded") || strings.Contains(logs, "private") {
		t.Errorf("log:\n%s", logs)
	}
}

// The log says how it went, but not what was said or in which file.
func TestLogIsDiscreet(t *testing.T) {
	e := newEnv(t, testConfig())
	postParts(t, e, filePart("private.m4a", []byte("0123456789")))
	logs := e.logs.String()
	if strings.Contains(logs, "Salut") || strings.Contains(logs, "private") {
		t.Errorf("log:\n%s", logs)
	}
	if !strings.HasPrefix(logs, "10 bytes, 4.0 s of audio, ") || !strings.HasSuffix(logs, ", 2 words, 0 warnings\n") {
		t.Errorf("log:\n%s", logs)
	}

	e.runner.script = func(context.Context) (transcript.Transcript, error) {
		return transcript.Transcript{Duration: 4, Text: "こんにちは。"}, nil
	}
	postParts(t, e, smallFile)
	if logs := e.logs.String(); !strings.HasSuffix(logs, ", 5 words, 0 warnings\n") {
		t.Errorf("log:\n%s", logs)
	}
}

// blockingRunner makes the runner wait for release or its context.
func blockingRunner(e *env) (release func()) {
	ch := make(chan struct{})
	e.runner.script = func(ctx context.Context) (transcript.Transcript, error) {
		select {
		case <-ch:
			return sample(), nil
		case <-ctx.Done():
			return transcript.Transcript{}, ctx.Err()
		}
	}
	return func() { close(ch) }
}

func TestQueue(t *testing.T) {
	c := testConfig()
	c.MaxQueue = 1
	e := newEnv(t, c)
	release := blockingRunner(e)
	a := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	b := startPost(t, context.Background(), e.url())
	e.wait(t, "waiting") // A's
	e.wait(t, "waiting") // B's: now one runs and one waits

	code, hdr, body := postParts(t, e, smallFile)
	if code != 503 || hdr.Get("Retry-After") != "5" {
		t.Errorf("third request: %d, Retry-After %q", code, hdr.Get("Retry-After"))
	}
	errMessage(t, body, "server_error")
	if n := e.runner.count(); n != 1 {
		t.Errorf("%d transcriptions at once", n)
	}

	release()
	if a, b := recv(t, a), recv(t, b); a != 200 || b != 200 {
		t.Errorf("the first two got %d and %d", a, b)
	}
	wantEmpty(t, e.tmp)
}

// A place is taken before the body is read, so an upload counts too.
func TestQueueCountsUploads(t *testing.T) {
	c := testConfig()
	c.MaxQueue = 0
	e := newEnv(t, c)
	stuckUpload(t, e)
	if code, hdr, _ := postParts(t, e, smallFile); code != 503 || hdr.Get("Retry-After") != "5" {
		t.Errorf("%d, Retry-After %q", code, hdr.Get("Retry-After"))
	}
}

// stuckUpload sends half an upload and returns once it has its place.
func stuckUpload(t *testing.T, e *env) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", e.addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctype, body := multipartBody(t, filePart("a.wav", make([]byte, 1000)))
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\nContent-Type: %s\r\n\r\n%s",
		route, len(body), ctype, body[:len(body)/2])
	e.wait(t, "entered")
	return conn
}

func TestClientGone(t *testing.T) {
	c := testConfig()
	c.MaxQueue = 0
	e := newEnv(t, c)
	cancelled := make(chan error, 1)
	e.runner.script = func(ctx context.Context) (transcript.Transcript, error) {
		<-ctx.Done()
		cancelled <- ctx.Err()
		return transcript.Transcript{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	gone := startPost(t, ctx, e.url())
	recv(t, e.runner.started)
	cancel()
	if err := recv(t, cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("the runner's context ended with %v", err)
	}
	recv(t, gone)
	e.wait(t, "done")
	wantEmpty(t, e.tmp)

	e.runner.script = nil
	if code, _, body := postParts(t, e, smallFile); code != 200 {
		t.Errorf("the next request: %d %s", code, body)
	}
}

func TestClientGoneFromQueue(t *testing.T) {
	c := testConfig()
	c.MaxQueue = 1
	e := newEnv(t, c)
	release := blockingRunner(e)
	a := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	ctx, cancel := context.WithCancel(context.Background())
	startPost(t, ctx, e.url())
	e.wait(t, "waiting") // A's
	e.wait(t, "waiting") // B's
	cancel()
	e.wait(t, "done") // B's

	third := startPost(t, context.Background(), e.url())
	e.wait(t, "waiting") // it got B's place
	release()
	if a, third := recv(t, a), recv(t, third); a != 200 || third != 200 {
		t.Errorf("the other two got %d and %d", a, third)
	}
	if n := e.runner.count(); n != 2 {
		t.Errorf("the runner was called %d times, want 2", n)
	}
}

func TestClientGoneMidUpload(t *testing.T) {
	e := newEnv(t, testConfig())
	stuckUpload(t, e).Close()
	e.wait(t, "done")
	if n := e.runner.count(); n != 0 {
		t.Errorf("the runner was called %d times", n)
	}
	wantEmpty(t, e.tmp)
}

// Shutdown ends requests at every stage, and none leaves its upload behind.
func TestShutdown(t *testing.T) {
	c := testConfig()
	c.MaxQueue = 2
	e := newEnv(t, c)
	blockingRunner(e)
	running := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	queued := startPost(t, context.Background(), e.url())
	e.wait(t, "waiting")
	e.wait(t, "waiting")
	uploading := stuckUpload(t, e)

	if !e.srv.Shutdown(patience) {
		t.Fatal("Shutdown gave up waiting")
	}
	wantEmpty(t, e.tmp) // before the replies: the process may exit now
	if a, b := recv(t, running), recv(t, queued); a != 503 || b != 503 {
		t.Errorf("the running one got %d, the queued one %d", a, b)
	}
	if code, _, _ := readResponse(t, uploading); code != 503 {
		t.Errorf("the upload got %d", code)
	}
	code, _, body := postParts(t, e, smallFile)
	if code != 503 || !strings.Contains(errMessage(t, body, "server_error"), "shutting down") {
		t.Errorf("after Shutdown: %d %s", code, body)
	}
	if n := e.runner.count(); n != 1 {
		t.Errorf("the runner was called %d times, want 1", n)
	}
}

func TestShutdownGivesUp(t *testing.T) {
	e := newEnv(t, testConfig())
	release := make(chan struct{})
	e.runner.script = func(context.Context) (transcript.Transcript, error) {
		<-release // whatever its context says
		return sample(), nil
	}
	stuck := startPost(t, context.Background(), e.url())
	recv(t, e.runner.started)
	if e.srv.Shutdown(10 * time.Millisecond) {
		t.Error("Shutdown says all requests ended")
	}
	close(release)
	recv(t, stuck)
}

// A request can win its turn after Shutdown began but before its own context
// is cancelled. It must not start.
func TestNoStartDuringShutdown(t *testing.T) {
	e := newEnv(t, testConfig())
	e.srv.hook = func(ev string) {
		if ev == "waiting" {
			e.srv.cancelRoot()
		}
	}
	if code, _, body := postParts(t, e, smallFile); code != 503 {
		t.Errorf("%d %s", code, body)
	}
	if n := e.runner.count(); n != 0 {
		t.Errorf("the runner was called %d times", n)
	}
}
