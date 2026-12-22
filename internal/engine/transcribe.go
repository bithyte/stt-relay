package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/bithyte/stt-relay/internal/transcript"
)

const (
	exitWait     = 2 * time.Second // for the engine to be gone after its connection broke
	messageBytes = 64 << 10        // read of an error reply
	messageRunes = 200             // quoted of its message
)

// uploadClient has no timeout, a transcription takes as long as it takes. It
// keeps no connections open, for the reason healthClient doesn't.
var uploadClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// Input is a file to transcribe.
type Input struct {
	Path     string // the file to read
	Language string // a code, an English name or auto; "" is the config's language
}

// InputError is a failure that's the caller's fault, such as a file that isn't
// audio. It is returned as a value, not a pointer, and may be wrapped in what
// ffmpeg says about it.
type InputError struct{ Msg string }

func (e InputError) Error() string { return e.Msg }

// Transcribe converts a file to WAV, sends that to the engine and returns what
// it heard, checked for loops and emptiness. It ends early if ctx is cancelled,
// with ctx's error, or if the engine exits. By the time it returns the input
// file is closed.
//
// The caller must not run two at a time on one Process: the engine's temp dir
// is emptied after each.
func (p *Process) Transcribe(ctx context.Context, in Input) (transcript.Transcript, error) {
	language, ok := languageCode(cmp.Or(in.Language, p.language))
	if !ok {
		return transcript.Transcript{}, InputError{fmt.Sprintf("unknown language %.40q", in.Language)}
	}
	defer p.cleanTmp()
	wav, err := p.decode(ctx, in.Path)
	if err != nil {
		return transcript.Transcript{}, err
	}
	status, body, err := p.post(ctx, language, wav)
	if err != nil {
		return transcript.Transcript{}, err
	}
	if status != http.StatusOK {
		return transcript.Transcript{}, p.replyError(status, body)
	}
	var t transcript.Transcript
	if p.engine == "parakeet" {
		t, err = transcript.Parse(body) // it has the shape already
	} else {
		t, err = parseWhisper(body, language)
	}
	if err != nil {
		return transcript.Transcript{}, fmt.Errorf("can't use %s-server's reply: %w", p.engine, err)
	}
	t.Engine, t.Model = p.engine, p.model
	t.Warnings = transcript.Check(t)
	return t, nil
}

// request returns where the engine takes files, and the form fields to send.
func (p *Process) request(language string) (route string, fields [][2]string) {
	fields = [][2]string{{"response_format", "verbose_json"}}
	if p.engine != "parakeet" {
		return "/inference", append(fields, [2]string{"language", language})
	}
	fields = append(fields, [2]string{"timestamp_granularities[]", "word"})
	if language != "auto" { // it would be echoed as the language
		fields = append(fields, [2]string{"language", language})
	}
	return "/v1/audio/transcriptions", fields
}

// post uploads the WAV file and returns the engine's answer, whatever its status.
func (p *Process) post(ctx context.Context, language, wav string) (status int, body []byte, err error) {
	f, err := os.Open(wav)
	if err != nil && isClosed(p.gone) { // and the temp dir with it
		<-p.done
		return 0, nil, p.exitError()
	}
	if err != nil {
		return 0, nil, err
	}
	route, fields := p.request(language)
	pr, pw := io.Pipe()
	form := multipart.NewWriter(pw)
	sent := make(chan error, 1)
	go func() {
		err := writeForm(form, fields, f)
		pw.CloseWithError(err) // nil is EOF
		sent <- err
	}()

	status, body, err = p.roundTrip(ctx, p.url+route, form.FormDataContentType(), pr)
	// The engine may have answered early or be gone, so make the goroutine end.
	pr.Close()
	f.Close()
	sendErr := <-sent
	if ctx.Err() != nil && err != nil {
		return 0, nil, ctx.Err()
	}
	// If the file couldn't be read, what the engine says about half a request
	// doesn't matter. The other two come from the Closes above.
	if sendErr != nil && !errors.Is(sendErr, io.ErrClosedPipe) && !errors.Is(sendErr, os.ErrClosed) {
		return 0, nil, sendErr
	}
	if err == nil {
		return status, body, nil
	}
	// The connection breaks a moment before the engine counts as exited.
	select {
	case <-p.done:
		return 0, nil, p.exitError()
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case <-time.After(exitWait):
		return 0, nil, fmt.Errorf("%s-server: %w", p.engine, err)
	}
}

// exitError is for a request that the engine didn't live through. Done must be
// closed.
func (p *Process) exitError() error {
	return fmt.Errorf("%s-server exited during the request (%v)", p.engine, p.state)
}

// untilGone returns a context that ends with ctx or when the engine exits.
func (p *Process) untilGone(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-p.gone:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// roundTrip sends one request and reads the answer. It gives up when the
// engine exits, since an ffmpeg started by it can keep the connection open.
func (p *Process) roundTrip(ctx context.Context, url, contentType string, form io.Reader) (status int, body []byte, err error) {
	ctx, cancel := p.untilGone(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, form)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := uploadClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var r io.Reader = resp.Body
	if resp.StatusCode != http.StatusOK {
		r = io.LimitReader(r, messageBytes)
	}
	body, err = io.ReadAll(r)
	return resp.StatusCode, body, err
}

func writeForm(form *multipart.Writer, fields [][2]string, file io.Reader) error {
	for _, f := range fields {
		if err := form.WriteField(f[0], f[1]); err != nil {
			return err
		}
	}
	part, err := form.CreateFormFile("file", "audio.wav")
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, file); err != nil {
		return err
	}
	return form.Close()
}

// replyError turns an answer other than 200 into an error.
func (p *Process) replyError(status int, body []byte) error {
	msg := ErrorMessage(body)
	if p.engine == "parakeet" {
		if status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge {
			return InputError{msg}
		}
	} else if status == http.StatusBadRequest {
		// The WAV has no samples. The message is always "Invalid request".
		return InputError{"audio is empty"}
	}
	return fmt.Errorf("%s-server answered %d: %s", p.engine, status, msg)
}

// ErrorMessage returns the message in an error reply, on one line and cut
// short. whisper-server sends {"error":"..."} or plain text, parakeet-server and
// other servers with OpenAI's API {"error":{"message":"..."}}.
func ErrorMessage(body []byte) string {
	msg := string(body)
	var reply struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &reply) == nil {
		var text string
		var object struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(reply.Error, &text) == nil && text != "" {
			msg = text
		} else if json.Unmarshal(reply.Error, &object) == nil && object.Message != "" {
			msg = object.Message
		}
	}
	return shorten(msg)
}

// shorten returns msg on one line, cut short.
func shorten(msg string) string {
	msg = strings.Join(strings.Fields(strings.ToValidUTF8(msg, "?")), " ")
	if r := []rune(msg); len(r) > messageRunes {
		msg = string(r[:messageRunes]) + "..."
	}
	return cmp.Or(msg, "no message")
}
