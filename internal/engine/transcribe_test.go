package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/transcript"
)

// upload is what a fake engine got.
type upload struct {
	path     string
	form     map[string][]string
	filename string
	content  string
}

// readUpload reads a transcription request like the engines do, to the end.
func readUpload(t *testing.T, r *http.Request) upload {
	t.Helper()
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		t.Errorf("bad request: %v", err)
		return upload{}
	}
	u := upload{path: r.URL.Path, form: r.MultipartForm.Value}
	files := r.MultipartForm.File["file"]
	if len(files) != 1 {
		t.Errorf("%d files sent, want 1", len(files))
		return u
	}
	u.filename = files[0].Filename
	f, err := files[0].Open()
	if err != nil {
		t.Error(err)
		return u
	}
	defer f.Close()
	content, _ := io.ReadAll(f)
	u.content = string(content)
	return u
}

// fakeProcess is a Process whose engine is handler, without a child.
func fakeProcess(t *testing.T, engine string, handler http.HandlerFunc) *Process {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &Process{
		url:      srv.URL,
		tmpDir:   t.TempDir(),
		done:     make(chan struct{}),
		engine:   engine,
		model:    "some-model",
		language: "auto",
	}
}

// answer is a handler that reads the request and sends a fixed reply.
func answer(t *testing.T, status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		readUpload(t, r)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func inputFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "talk.mp3")
	if err := os.WriteFile(path, []byte("audio bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func transcribe(t *testing.T, p *Process) transcript.Transcript {
	t.Helper()
	got, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func wantSegments(t *testing.T, got, want []transcript.Segment) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("segments\ngot  %+v\nwant %+v", got, want)
	}
}

func wantWords(t *testing.T, got, want []transcript.Word) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("words\ngot  %+v\nwant %+v", got, want)
	}
}

func isInputError(err error) bool {
	var in InputError
	return errors.As(err, &in)
}

// The child answers with the language it was sent, so this covers the way
// from the config through Start too.
func TestLanguageDefault(t *testing.T) {
	for _, tt := range []struct{ config, input, want string }{
		{"", "", "auto"},
		{"ro", "", "ro"},
		{"Romanian", "", "ro"},
		{"ro", "en", "en"},
		{"ro", "English", "en"},
		{"ro", "auto", "auto"},
	} {
		t.Run(tt.config+"+"+tt.input, func(t *testing.T) {
			c, _ := enginetest.Config(t, "healthy")
			c.Language = tt.config
			p := start(t, t.Context(), c, io.Discard)
			got, err := p.Transcribe(t.Context(), Input{Path: inputFile(t), Language: tt.input})
			if err != nil {
				t.Fatal(err)
			}
			if got.Text != "language "+tt.want {
				t.Errorf("the engine got %q, want %q", got.Text, tt.want)
			}
		})
	}
}

func TestUnknownLanguage(t *testing.T) {
	p := fakeProcess(t, "whisper", func(w http.ResponseWriter, r *http.Request) {
		t.Error("the engine was asked")
	})
	_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t), Language: "xx"})
	if !isInputError(err) || !strings.Contains(err.Error(), `"xx"`) {
		t.Errorf("got %v, want an InputError that names xx", err)
	}
}

func TestUnknownConfigLanguage(t *testing.T) {
	c, tmp := enginetest.Config(t, "healthy")
	c.Language = "xx"
	_, err := Start(t.Context(), c, io.Discard)
	if err == nil || isInputError(err) || !strings.Contains(err.Error(), `"xx"`) {
		t.Errorf("got %v, want a plain error that names xx", err)
	}
	wantEmpty(t, tmp)
}

func TestRequest(t *testing.T) {
	for _, tt := range []struct {
		engine, language, path string
		form                   map[string][]string
	}{
		{"whisper", "", "/inference",
			map[string][]string{"response_format": {"verbose_json"}, "language": {"auto"}}},
		{"whisper", "Romanian", "/inference",
			map[string][]string{"response_format": {"verbose_json"}, "language": {"ro"}}},
		{"parakeet", "", "/v1/audio/transcriptions",
			map[string][]string{"response_format": {"verbose_json"}, "timestamp_granularities[]": {"word"}}},
		{"parakeet", "Romanian", "/v1/audio/transcriptions",
			map[string][]string{"response_format": {"verbose_json"}, "timestamp_granularities[]": {"word"}, "language": {"ro"}}},
	} {
		t.Run(tt.engine+" "+tt.language, func(t *testing.T) {
			var got upload
			p := fakeProcess(t, tt.engine, func(w http.ResponseWriter, r *http.Request) {
				got = readUpload(t, r)
				io.WriteString(w, `{"segments":[]}`)
			})
			if _, err := p.Transcribe(t.Context(), Input{Path: inputFile(t), Language: tt.language}); err != nil {
				t.Fatal(err)
			}
			want := upload{path: tt.path, form: tt.form, filename: "audio.mp3", content: "audio bytes"}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestUploadName(t *testing.T) {
	for _, tt := range []struct {
		in   Input
		want string
	}{
		{Input{Path: "/a/talk.MP4"}, "audio.MP4"},
		{Input{Path: "/tmp/upload-1", Filename: `Lecția 1 "intro".mp3`}, "audio.mp3"},
		{Input{Path: "/tmp/upload-1.bin", Filename: "a\r\nb.wav"}, "audio.wav"},
		{Input{Path: "/a/x", Filename: "x.m\"p\n3"}, "audio"},
		{Input{Path: "/a/x", Filename: "x.lecția"}, "audio"},
		{Input{Path: "/a/x", Filename: "x.tenletters"}, "audio"},
		{Input{Path: "/a.d/x"}, "audio"},
		{Input{Path: "/a/x."}, "audio"},
	} {
		if got := uploadName(tt.in); got != tt.want {
			t.Errorf("%+v is sent as %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestWhisperBadAudio(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"ffmpeg fails", 500, `{"error":"FFmpeg conversion failed."}`},
		{"unreadable WAV", 400, "Invalid request"}, // its error handler replaces the body
	} {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			p := fakeProcess(t, "whisper", func(w http.ResponseWriter, r *http.Request) {
				if err := os.WriteFile(filepath.Join(tmp, "whisper-server-1.wav"), nil, 0o600); err != nil {
					t.Error(err)
				}
				answer(t, tt.status, tt.body)(w, r)
			})
			p.tmpDir = tmp
			_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
			if err != (InputError{"could not decode audio"}) {
				t.Errorf("got %#v", err)
			}
			wantEmpty(t, tmp)
		})
	}
}

func TestParakeet(t *testing.T) {
	got := transcribe(t, fakeProcess(t, "parakeet", answer(t, 200, fixture(t, "parakeet.json"))))
	want := transcript.Transcript{
		Task:     "transcribe",
		Language: "ro",
		Duration: 126,
		Text:     "Hi. Bună ziua. Mulțumesc frumos.",
		Segments: []transcript.Segment{
			{ID: 0, Start: 0, End: 3.2, Text: "Hi."},
			{ID: 1, Start: 120, End: 121, Text: "Bună ziua."},
			{ID: 2, Start: 122.123, End: 123.7, Text: "Mulțumesc frumos."},
		},
		Words: []transcript.Word{
			{Word: "Hi.", Start: 0, End: 3.2},
			{Word: "Bună", Start: 120, End: 120.4},
			{Word: "ziua.", Start: 120.5, End: 121},
			{Word: "Mulțumesc", Start: 122.123, End: 123},
			{Word: "frumos.", Start: 123.1, End: 123.7},
		},
		Engine:   "parakeet",
		Model:    "some-model",
		Warnings: []string{"suspected empty: 5 words in 00:02:06.000 of audio"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestParakeetRejects(t *testing.T) {
	for _, status := range []int{400, 413} {
		p := fakeProcess(t, "parakeet", answer(t, status, `{"error":{"message":"audio is empty","type":"invalid_request_error"}}`))
		_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
		if err != (InputError{"audio is empty"}) {
			t.Errorf("%d gives %#v", status, err)
		}
	}
}

func TestEngineFails(t *testing.T) {
	for _, tt := range []struct {
		name, engine string
		status       int
		body         string
		want         string
	}{
		{"whisper", "whisper", 500, `{"error":"failed to process audio"}`, "whisper-server answered 500: failed to process audio"},
		{"whisper exception", "whisper", 500, "500 Internal Server Error\nbad alloc", "whisper-server answered 500: 500 Internal Server Error bad alloc"},
		{"parakeet", "parakeet", 500, `{"error":{"message":"transcription failed","type":"server_error"}}`, "parakeet-server answered 500: transcription failed"},
		{"parakeet is busy", "parakeet", 503, `{"error":{"message":"too many requests waiting, retry later","type":"server_error"}}`, "parakeet-server answered 503: too many requests waiting, retry later"},
		{"long", "whisper", 500, strings.Repeat("ă", 5000), "whisper-server answered 500: " + strings.Repeat("ă", 200) + "..."},
		{"empty", "whisper", 500, "", "whisper-server answered 500: no message"},
		{"other JSON", "whisper", 502, `{"error":{"code":7}}`, `whisper-server answered 502: {"error":{"code":7}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := fakeProcess(t, tt.engine, answer(t, tt.status, tt.body))
			_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
			if err == nil || isInputError(err) || err.Error() != tt.want {
				t.Errorf("got %#v, want a plain error: %s", err, tt.want)
			}
		})
	}
}

// Neither may pass for an empty transcript.
func TestStrangeReply(t *testing.T) {
	for _, engine := range []string{"whisper", "parakeet"} {
		for _, body := range []string{"", "<html>", `{"text":"hi"}`, `{"segments":[`} {
			p := fakeProcess(t, engine, answer(t, 200, body))
			got, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
			if err == nil || isInputError(err) {
				t.Errorf("%s, %q: got %+v, %v, want a plain error", engine, body, got, err)
			}
		}
	}
}

func TestEngineAndModelSet(t *testing.T) {
	c, _ := enginetest.Config(t, "loop")
	c.ModelName = "large-v3"
	p := start(t, t.Context(), c, io.Discard)
	got := transcribe(t, p)
	if got.Engine != "whisper" || got.Model != "large-v3" {
		t.Errorf("engine %q, model %q", got.Engine, got.Model)
	}
	if want := transcript.Check(got); len(want) == 0 || !slices.Equal(got.Warnings, want) {
		t.Errorf("warnings %q, want %q and not none", got.Warnings, want)
	}
}

func TestInputFileFails(t *testing.T) {
	for _, tt := range []struct {
		name, path string
	}{
		{"missing", filepath.Join(t.TempDir(), "gone.mp3")},
		{"unreadable", t.TempDir()}, // a directory opens, but doesn't read
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := fakeProcess(t, "parakeet", func(w http.ResponseWriter, r *http.Request) {
				// What it says about half a request isn't the reason.
				io.Copy(io.Discard, r.Body)
				w.WriteHeader(400)
			})
			_, err := p.Transcribe(t.Context(), Input{Path: tt.path})
			var pathErr *os.PathError
			if !errors.As(err, &pathErr) || isInputError(err) || strings.Contains(err.Error(), "parakeet-server") {
				t.Errorf("got %v, want the file's error alone", err)
			}
		})
	}
}

// bigFile is more than the connection can buffer.
func bigFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.wav")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(64 << 20); err != nil {
		t.Fatal(err)
	}
	return path
}

// within fails the test if f takes longer than d.
func within(t *testing.T, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("still waiting after %v", d)
	}
}

// wantClosed fails if this process still has the file at path open, where
// that can be told.
func wantClosed(t *testing.T, path string) {
	t.Helper()
	fds, _ := os.ReadDir("/proc/self/fd") // Linux
	for _, fd := range fds {
		if target, _ := os.Readlink("/proc/self/fd/" + fd.Name()); target == path {
			t.Errorf("%s is still open", path)
		}
	}
	if err := os.Remove(path); err != nil { // Windows
		t.Error(err)
	}
}

// The engine answers without reading the file.
func TestEarlyAnswer(t *testing.T) {
	p := fakeProcess(t, "parakeet", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"message":"server is shutting down"}}`)
	})
	path := bigFile(t)
	within(t, 20*time.Second, func() {
		_, err := p.Transcribe(t.Context(), Input{Path: path})
		if err == nil || !strings.Contains(err.Error(), "server is shutting down") {
			t.Errorf("got %v, want the engine's message", err)
		}
	})
	wantClosed(t, path)
}

// stuckProcess has an engine that closes asked when it has a request, and never
// answers. It reads the request first if read is set.
func stuckProcess(t *testing.T, read bool) (p *Process, asked chan struct{}) {
	t.Helper()
	asked = make(chan struct{})
	release := make(chan struct{})
	p = fakeProcess(t, "whisper", func(w http.ResponseWriter, r *http.Request) {
		if read {
			readUpload(t, r)
		}
		close(asked)
		<-release
	})
	t.Cleanup(func() { close(release) }) // before the server's Close, which waits for the handler
	return p, asked
}

func TestCancelled(t *testing.T) {
	for _, tt := range []struct {
		name string
		read bool // else it's cancelled in the middle of the upload
	}{{"while transcribing", true}, {"while uploading", false}} {
		t.Run(tt.name, func(t *testing.T) {
			p, asked := stuckProcess(t, tt.read)
			path := inputFile(t)
			if !tt.read {
				path = bigFile(t)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() {
				<-asked
				cancel()
			}()
			within(t, 10*time.Second, func() {
				if _, err := p.Transcribe(ctx, Input{Path: path}); !errors.Is(err, context.Canceled) {
					t.Errorf("got %v, want context.Canceled", err)
				}
			})
			wantClosed(t, path)
		})
	}
}

func TestCrashMidRequest(t *testing.T) {
	c, tmp := enginetest.Config(t, "crash")
	p := start(t, t.Context(), c, io.Discard)
	within(t, 20*time.Second, func() {
		_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
		if err == nil || isInputError(err) || !strings.Contains(err.Error(), "whisper-server exited") ||
			!strings.Contains(err.Error(), "exit status 3") {
			t.Errorf("got %v, want an error that says it exited, and how", err)
		}
	})
	// The next request must not go to this one.
	if !p.exited() {
		t.Error("Done is still open")
	}
	wantEmpty(t, tmp)
}

// An ffmpeg that the engine started can keep the connection open after the
// engine is gone.
func TestCrashWithOpenConnection(t *testing.T) {
	p, asked := stuckProcess(t, true)
	go func() {
		<-asked
		close(p.done)
	}()
	within(t, 10*time.Second, func() {
		_, err := p.Transcribe(t.Context(), Input{Path: inputFile(t)})
		if err == nil || !strings.Contains(err.Error(), "whisper-server exited") {
			t.Errorf("got %v, want an error that says it exited", err)
		}
	})
}

// segmentsJSON is a whisper reply with the given segments.
func segmentsJSON(t *testing.T, segs ...whisperSegment) string {
	t.Helper()
	type word struct {
		Word  string   `json:"word"`
		Start *float64 `json:"start,omitempty"`
		End   *float64 `json:"end,omitempty"`
	}
	type segment struct {
		ID    int     `json:"id"`
		Text  string  `json:"text"`
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Words []word  `json:"words,omitempty"`
	}
	out := []segment{}
	text := ""
	for i, s := range segs {
		seg := segment{ID: i, Text: s.Text, Start: s.Start, End: s.End}
		for _, w := range s.Words {
			seg.Words = append(seg.Words, word(w))
		}
		out = append(out, seg)
		text += s.Text + "\n"
	}
	b, err := json.Marshal(map[string]any{
		"task": "transcribe", "language": "romanian", "duration": 60.0, "text": text, "segments": out,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tok is one entry of a whisper segment's words.
func tok(word string, start, end float64) whisperToken {
	return whisperToken{Word: word, Start: &start, End: &end}
}

func whisper(t *testing.T, segs ...whisperSegment) transcript.Transcript {
	t.Helper()
	return transcribe(t, fakeProcess(t, "whisper", answer(t, 200, segmentsJSON(t, segs...))))
}
