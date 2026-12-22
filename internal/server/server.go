// Package server is the HTTP front end: the OpenAI-style transcription
// endpoint, the token check, the one-at-a-time queue, and the supervisor that
// keeps an engine running behind it.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

const route = "/v1/audio/transcriptions"

// headerWarnings is how many warnings go in the header. Clients and proxies
// refuse a reply whose headers are too long.
const headerWarnings = 20

// Runner transcribes files. *Supervisor is one.
type Runner interface {
	// Transcribe returns an engine.InputError if the file is to blame, and
	// ctx's error if ctx ended it.
	Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error)
	// GPU is the device in use, or "" for the CPU.
	GPU() string
}

// Server serves the API. Create it with New.
type Server struct {
	// Log gets a line per transcription and the details of errors, never a
	// transcript or the token. It's stderr unless changed before the first
	// request.
	Log *log.Logger

	c       config.Config
	version string
	runner  Runner
	gate    *gate

	root       context.Context // cancelled by Shutdown
	cancelRoot context.CancelFunc

	// hook, when set (tests only), is called with "entered", "waiting" and
	// "done" at the matching points of a transcription request.
	hook func(event string)
}

// New returns a Server that hands uploads to r. version is stt-relay's.
func New(c config.Config, version string, r Runner) *Server {
	root, cancel := context.WithCancel(context.Background())
	return &Server{
		Log:        log.New(os.Stderr, "stt-relay: ", log.LstdFlags),
		c:          c,
		version:    version,
		runner:     r,
		gate:       newGate(c.MaxQueue),
		root:       root,
		cancelRoot: cancel,
	}
}

// Handler returns the http.Handler for all routes.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// Shutdown ends all transcription requests, uploads included, and refuses new
// ones. It waits up to wait for them and reports whether they all ended, by
// when their uploads are removed. Their replies may still have to be sent.
func (s *Server) Shutdown(wait time.Duration) (idle bool) {
	s.cancelRoot()
	return s.gate.Close(wait)
}

func (s *Server) emit(event string) {
	if s.hook != nil {
		s.hook(event)
	}
}

// reply is a response to write. A nil *reply means the client is gone.
type reply struct {
	status      int
	contentType string
	body        []byte
	header      http.Header // more headers; may be nil
	closeConn   bool
}

func jsonReply(status int, v any) *reply {
	b, _ := json.Marshal(v)
	return &reply{status: status, contentType: "application/json; charset=utf-8", body: b}
}

func errReply(status int, msg string) *reply {
	typ := "invalid_request_error"
	if status >= 500 {
		typ = "server_error"
	}
	type errBody struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	return jsonReply(status, struct {
		Error errBody `json:"error"`
	}{errBody{msg, typ}})
}

// early is an errReply sent without reading the body, so the connection is
// closed after it.
func early(status int, msg string) *reply {
	rep := errReply(status, msg)
	rep.closeConn = true
	return rep
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	var rep *reply
	switch target := r.Method + " " + r.URL.Path; {
	case target == "GET /health":
		rep = jsonReply(http.StatusOK, map[string]string{"status": "ok"})
	case !s.authorized(r):
		rep = early(http.StatusUnauthorized, "missing or wrong token, send it as Authorization: Bearer TOKEN")
		rep.header = http.Header{"Www-Authenticate": {"Bearer"}}
	case target == "GET /v1/info":
		rep = s.info()
	case target == "POST "+route:
		rep = s.transcribe(w, r)
		s.emit("done")
	default:
		rep = errReply(http.StatusNotFound, "not found")
	}
	if rep == nil {
		return
	}
	h := w.Header()
	for name, values := range rep.header {
		h[name] = values
	}
	h.Set("Content-Type", rep.contentType)
	h.Set("Content-Length", strconv.Itoa(len(rep.body)))
	if rep.closeConn {
		h.Set("Connection", "close")
	}
	w.WriteHeader(rep.status)
	w.Write(rep.body)
}

// authorized reports whether r carries the token, if there is one.
func (s *Server) authorized(r *http.Request) bool {
	if s.c.Token == "" {
		return true
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	// Hashed, because ConstantTimeCompare returns at once if the lengths differ.
	got, want := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(s.c.Token))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func (s *Server) info() *reply {
	gpu := s.runner.GPU()
	return jsonReply(http.StatusOK, struct {
		Engine        string `json:"engine"`
		Model         string `json:"model"`
		Target        string `json:"target"`
		Version       string `json:"version"`
		EngineVersion string `json:"engine_version"`
		GPU           bool   `json:"gpu"`
		GPUDevice     string `json:"gpu_device"`
	}{s.c.Engine, s.c.ModelName, s.c.Target, s.version, s.c.Version, gpu != "", gpu})
}

// transcribe handles one POST to the transcription route. The upload is removed
// and the place in the queue given back before it returns, so before the
// response is written.
func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) *reply {
	limit := int64(s.c.MaxUploadMB) << 20
	switch {
	case s.root.Err() != nil:
		return shuttingDown()
	case !isMultipart(r.Header.Get("Content-Type")):
		return early(http.StatusBadRequest, "expected multipart/form-data with a boundary")
	case r.Header.Get("Content-Length") == "" && len(r.TransferEncoding) == 0:
		return early(http.StatusLengthRequired, "Content-Length or chunked encoding required")
	case r.ContentLength == 0 || r.ContentLength > limit:
		return early(http.StatusRequestEntityTooLarge, tooLargeMsg(limit))
	}

	// Take a place before reading the body: this is the 503 check, and it
	// bounds the uploads on disk to MaxQueue+1.
	t, err := s.gate.Enter()
	if err != nil {
		if s.root.Err() != nil { // Shutdown has taken the places
			return shuttingDown()
		}
		rep := early(http.StatusServiceUnavailable, "too many requests waiting, retry later")
		rep.header = http.Header{"Retry-After": {"5"}}
		return rep
	}
	defer t.Release()
	s.emit("entered")

	// ctx ends when the client leaves or Shutdown runs.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.root, cancel)()

	dir, err := os.MkdirTemp("", "stt-relay-upload-")
	if err != nil {
		s.Log.Printf("create temp dir: %v", err)
		return early(http.StatusInternalServerError, "transcription failed")
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			s.Log.Printf("remove upload: %v", err)
		}
	}()

	up, rep := s.receive(w, r, dir, limit)
	if rep != nil {
		return rep
	}
	format := up.first("response_format")
	if format == "" {
		format = "json"
	}
	if !transcript.ValidFormat(format) {
		return errReply(http.StatusBadRequest, "response_format must be one of json, text, verbose_json, srt, vtt")
	}
	language := up.first("language") // empty means the config's
	if language != "" && !engine.ValidLanguage(language) {
		return errReply(http.StatusBadRequest, fmt.Sprintf("unknown language %.40q", language))
	}
	words := false
	for _, g := range up.fields["timestamp_granularities[]"] {
		words = words || strings.TrimSpace(g) == "word"
	}

	s.emit("waiting")
	if err := t.Wait(ctx); err != nil {
		s.Log.Printf("gave up waiting: %v", err)
		return s.canceled()
	}
	// Shutdown cancels ctx asynchronously, so a waiter can win the slot after
	// it started; check the root directly before running.
	if s.root.Err() != nil {
		return s.canceled()
	}

	start := time.Now()
	res, err := s.runner.Transcribe(ctx, engine.Input{Path: up.path, Language: language})
	took := time.Since(start).Seconds()
	if err != nil {
		if ctx.Err() != nil {
			s.Log.Printf("canceled after %.1f s: %v", took, err)
			return s.canceled()
		}
		var in engine.InputError
		if errors.As(err, &in) {
			s.Log.Printf("bad input: %v", err)
			return errReply(http.StatusBadRequest, in.Msg)
		}
		s.Log.Printf("failed: %v", err)
		return errReply(http.StatusInternalServerError, "transcription failed")
	}
	body, contentType, err := transcript.Render(res, format, words)
	if err != nil {
		s.Log.Printf("render: %v", err)
		return errReply(http.StatusInternalServerError, "transcription failed")
	}
	s.Log.Printf("%d bytes, %.1f s of audio, %.1f s, %d words, %d warnings",
		up.size, res.Duration, took, transcript.CountWords(res.Text), len(res.Warnings))
	rep = &reply{status: http.StatusOK, contentType: contentType, body: body}
	if len(res.Warnings) > 0 {
		rep.header = http.Header{"X-Stt-Relay-Warnings": {asciiJSON(res.Warnings[:min(len(res.Warnings), headerWarnings)])}}
	}
	return rep
}

// receive saves the upload in dir. If that fails it returns the reply to send.
func (s *Server) receive(w http.ResponseWriter, r *http.Request, dir string, limit int64) (*upload, *reply) {
	// Cancelling a context doesn't interrupt reading the body, a deadline does.
	// It must be off again after that: later it would look like the client left.
	stop := context.AfterFunc(s.root, func() {
		http.NewResponseController(w).SetReadDeadline(time.Now())
	})
	defer stop()

	body := &countReader{r: http.MaxBytesReader(w, r.Body, limit)}
	up, err := readUpload(body, r.Header.Get("Content-Type"), dir, limit)
	if err == nil {
		return up, nil
	}
	if s.root.Err() != nil {
		return nil, shuttingDown()
	}
	if err.status == http.StatusBadRequest && body.n == 0 && (err.cause == nil || errors.Is(err.cause, io.EOF)) {
		// An empty chunked body: the same 413 as Content-Length 0.
		err = &uploadError{status: http.StatusRequestEntityTooLarge, msg: tooLargeMsg(limit)}
	}
	s.Log.Printf("upload rejected (%d): %v", err.status, err)
	return nil, early(err.status, err.msg)
}

// canceled answers a request whose context ended: 503 if the server is shutting
// down, nothing if the client left.
func (s *Server) canceled() *reply {
	if s.root.Err() != nil {
		return shuttingDown()
	}
	return nil
}

func shuttingDown() *reply {
	return early(http.StatusServiceUnavailable, "server is shutting down")
}

// asciiJSON returns v as JSON fit for a header: only printable ASCII, the rest
// as \uXXXX.
func asciiJSON(v any) string {
	b, _ := json.Marshal(v) // which escapes line breaks and the like itself
	var out bytes.Buffer
	for _, r := range string(b) {
		if r < 0x7f {
			out.WriteRune(r)
			continue
		}
		for _, u := range utf16.AppendRune(nil, r) {
			fmt.Fprintf(&out, `\u%04x`, u)
		}
	}
	return out.String()
}

// countReader counts the bytes read through it.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
