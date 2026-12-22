package client

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

func serve(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

// answers returns a server that sends the same answer to everybody.
func answers(t *testing.T, status int, body string) *httptest.Server {
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
}

const plainReply = `{"task":"transcribe","language":"romanian","duration":10,"text":"da da da da da","segments":[` +
	`{"id":1,"start":0,"end":1,"text":" da"},{"id":2,"start":1,"end":2,"text":" da"},{"id":3,"start":2,"end":3,"text":" da"},` +
	`{"id":4,"start":3,"end":4,"text":" da"},{"id":5,"start":4,"end":5,"text":" da"}]}`

func TestRemotePlainServer(t *testing.T) {
	path := touch(t, t.TempDir(), "talk.MP3")[0]
	for _, tt := range []struct {
		name string
		r    Remote
		in   engine.Input
		auth string
		want map[string][]string
	}{
		{"bare", Remote{}, engine.Input{Path: path}, "", map[string][]string{
			"response_format": {"verbose_json"}, "timestamp_granularities[]": {"word", "segment"},
		}},
		{"all", Remote{Token: "secret", Model: "whisper-1"}, engine.Input{Path: path, Language: "tlh"}, "Bearer secret", map[string][]string{
			"response_format": {"verbose_json"}, "timestamp_granularities[]": {"word", "segment"},
			"model": {"whisper-1"}, "language": {"tlh"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/audio/transcriptions" {
					t.Errorf("%s %s", r.Method, r.URL)
				}
				if r.ContentLength <= 0 {
					t.Error("no Content-Length, which some servers insist on")
				}
				if got := r.Header.Get("Authorization"); got != tt.auth {
					t.Errorf("Authorization %q, want %q", got, tt.auth)
				}
				file, head, err := r.FormFile("file")
				if err != nil {
					t.Error(err)
					return
				}
				if data, _ := io.ReadAll(file); string(data) != "content of talk.MP3" || head.Filename != "audio.MP3" {
					t.Errorf("file %q with %q", head.Filename, data)
				}
				if got := map[string][]string(r.MultipartForm.Value); !reflect.DeepEqual(got, tt.want) {
					t.Errorf("fields %v, want %v", got, tt.want)
				}
				io.WriteString(w, plainReply)
			}))
			tt.r.URL = ts.URL
			got, err := tt.r.Transcribe(t.Context(), tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Warnings, []string{loopWarning}) {
				t.Errorf("warnings %q", got.Warnings)
			}
			if len(got.Segments) != 5 || got.Segments[0] != (transcript.Segment{ID: 0, Start: 0, End: 1, Text: "da"}) {
				t.Errorf("segments %+v", got.Segments)
			}
		})
	}
}

// What the server has found already isn't told twice.
func TestRemoteWarnings(t *testing.T) {
	body := strings.TrimSuffix(plainReply, "}") + `,"warnings":["its own",` + strings.ReplaceAll(`"suspected loop: 'da' 5 times in a row from 00:00:00.000"`, "'", `\"`) + `]}`
	got, err := Remote{URL: answers(t, 200, body).URL}.Transcribe(t.Context(), engine.Input{Path: touch(t, t.TempDir(), "a.mp3")[0]})
	if want := []string{"its own", loopWarning}; err != nil || !reflect.DeepEqual(got.Warnings, want) {
		t.Errorf("warnings %q, error %v", got.Warnings, err)
	}
}

func TestRemoteURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://h:1":                "http://h:1",
		"http://h:1/":               "http://h:1",
		"https://h/v1":              "https://h",
		"https://h/v1/":             "https://h",
		"HTTP://h/stt/v1//":         "http://h/stt",
		"http://[::1]:8765":         "http://[::1]:8765",
		"":                          "",
		"h:1":                       "",
		"192.0.2.10:8765":           "",
		"ftp://h":                   "",
		"http://":                   "",
		"http://user:hunter2@h":     "",
		"http://h/?key=hunter2":     "",
		"http://h/#hunter2":         "",
		"http://h:port?key=hunter2": "",
	} {
		got, err := baseURL(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q gives %q, %v", in, got, err)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("a secret is in %q", err)
		}
		if (CheckURL(in) == nil) != (err == nil) {
			t.Errorf("CheckURL doesn't agree on %q", in)
		}
	}
}

func TestRemoteErrors(t *testing.T) {
	const token = "s3cret-token"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := "http://" + ln.Addr().String()
	ln.Close()
	hangup := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler)
	}))
	// Bigger than the buffers between the two, as nobody reads the upload.
	big := filepath.Join(t.TempDir(), "big.mp3")
	if err := os.WriteFile(big, make([]byte, 20<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, url string
		want      []string
	}{
		{"401", answers(t, 401, `{"error":{"message":"missing or wrong token"}}`).URL, []string{"401", "missing or wrong token"}},
		{"503", answers(t, 503, `{"error":{"message":"too many requests waiting,\n retry later"}}`).URL, []string{"503", "too many requests waiting, retry later"}},
		{"echoes the token", answers(t, 401, `{"error":{"message":"`+strings.Repeat("x", 195)+token+` is wrong"}}`).URL, []string{"401"}},
		{"long page", answers(t, 502, strings.Repeat("<p>oh no\x1b[2J</p>\n", 100)).URL, []string{"502", "oh no"}},
		{"refused", refused, []string{"refused"}},
		{"hangs up", hangup.URL, []string{"without an answer"}},
		{"not verbose", answers(t, 200, `{"text":"hello"}`).URL, []string{"no segments"}},
		{"not JSON", answers(t, 200, `hello`).URL, []string{"reply"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, log := batch(&fake{})
			b.Start = func(context.Context) (Transcriber, error) { return Remote{URL: tt.url + "/v1", Token: token}, nil }
			wantRun(t, b, 1, big)
			var line string
			for _, l := range strings.Split(log.String(), "\n") {
				if strings.Contains(l, tt.url) {
					line += l
				}
			}
			for _, want := range tt.want {
				if !strings.Contains(line, want) {
					t.Errorf("%q isn't on the line with the URL:\n%s", want, log)
				}
			}
			if strings.Contains(log.String(), "s3cre") || strings.Contains(log.String(), "\x1b") || log.Len() > 1000 {
				t.Errorf("a token, a control character or too much:\n%q", log)
			}
		})
	}
}

// The size that counts is the one in memory, after decompression.
func TestRemoteHugeReply(t *testing.T) {
	old := maxReply
	maxReply = 1 << 20
	defer func() { maxReply = old }()
	path := filepath.Join(t.TempDir(), "a.mp3")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	const reply = `{"duration":1,"text":"hi","segments":[{"text":"hi","start":0,"end":1}]}`
	for extra, ok := range map[int]bool{0: true, 1: false} {
		body := reply + strings.Repeat(" ", int(maxReply)-len(reply)+extra)
		srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			io.WriteString(gz, body)
			gz.Close()
		}))
		_, err := Remote{URL: srv.URL}.Transcribe(t.Context(), engine.Input{Path: path})
		if ok && err != nil {
			t.Errorf("exactly the limit: %v", err)
		}
		if !ok && (err == nil || !strings.Contains(err.Error(), "the server's reply is over 1 MiB")) {
			t.Errorf("a byte over the limit: %v", err)
		}
	}
}

// A redirect could take the token to another host.
func TestRemoteRedirect(t *testing.T) {
	other := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("it was followed, with the token %q", r.Header.Get("Authorization"))
	}))
	path := touch(t, t.TempDir(), "a.mp3")[0]
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		ts := serve(t, http.RedirectHandler(other.URL+"/v1/audio/transcriptions", status))
		_, err := Remote{URL: ts.URL, Token: "secret"}.Transcribe(t.Context(), engine.Input{Path: path})
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(status)) || !strings.Contains(err.Error(), other.URL) {
			t.Errorf("%d: error %v", status, err)
		}
	}
}

func TestRemoteCancel(t *testing.T) {
	arrived := make(chan struct{})
	left := make(chan struct{})
	ts := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(arrived)
		<-r.Context().Done()
		close(left)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-arrived; cancel() }()
	_, err := Remote{URL: ts.URL}.Transcribe(ctx, engine.Input{Path: touch(t, t.TempDir(), "a.mp3")[0]})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
	<-left
}
