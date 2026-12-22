package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

const errorBytes = 64 << 10 // read of an error reply

// maxReply is the most that is read of a transcript, in bytes after
// decompression. The words of a day of speech fit in well under that. Tests
// lower it.
var maxReply int64 = 256 << 20

// Remote transcribes with a server that has OpenAI's API, such as stt-relay
// serve.
type Remote struct {
	URL   string // see CheckURL
	Token string // "" sends none
	Model string // "" sends none; stt-relay serve ignores it
}

// remoteClient has no timeout, a transcription takes as long as it takes. It
// uses a connection once, because a request can't be repeated if the server has
// closed an idle one. It follows no redirect, which would take the token along.
var remoteClient = func() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	return &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}()

// CheckURL returns an error if s can't be a Remote's URL: http or https, a
// host, and maybe a path, with or without /v1 at the end.
func CheckURL(s string) error {
	_, err := baseURL(s)
	return err
}

// baseURL returns s without a trailing slash or /v1.
func baseURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		// Without s, which may hold a password.
		return "", errors.New("the server's URL must look like http://192.0.2.10:8765 or https://HOST/PATH")
	}
	// These would end up in errors, and passwords in there with them.
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the server's URL can't have a user, a query or a fragment")
	}
	base := strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/")
	return strings.TrimRight(strings.TrimSuffix(base, "/v1"), "/"), nil
}

// Transcribe sends the file and returns the server's transcript, with the
// warnings of transcript.Check added if the server didn't give them. Errors are
// one line that has the URL and never the token, or ctx's error if ctx ended it.
func (r Remote) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	base, err := baseURL(r.URL)
	if err != nil {
		return transcript.Transcript{}, err
	}
	t, err := r.transcribe(ctx, base, in)
	if err == nil {
		for _, w := range transcript.Check(t) {
			if !slices.Contains(t.Warnings, w) {
				t.Warnings = append(t.Warnings, w)
			}
		}
		return t, nil
	}
	if ctx.Err() != nil {
		return transcript.Transcript{}, ctx.Err()
	}
	return transcript.Transcript{}, errors.New(oneLine(r.hide(fmt.Sprintf("%s: %v", base, err))))
}

// hide removes the token from what the server says.
func (r Remote) hide(s string) string {
	if r.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, r.Token, "[token]")
}

func (r Remote) transcribe(ctx context.Context, base string, in engine.Input) (transcript.Transcript, error) {
	f, err := os.Open(in.Path)
	if err != nil {
		return transcript.Transcript{}, err
	}
	defer f.Close()
	req, err := r.request(ctx, base, in, f)
	if err != nil {
		return transcript.Transcript{}, err
	}
	resp, err := remoteClient.Do(req)
	if err != nil {
		var inner *url.Error // it repeats the URL
		if errors.As(err, &inner) {
			err = inner.Err
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the server hung up without an answer")
		}
		return transcript.Transcript{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, errorBytes))
		if to := resp.Header.Get("Location"); to != "" && resp.StatusCode < 400 {
			body = []byte("redirects aren't followed, this one leads to " + to)
		}
		// Hidden first: the message is cut short, maybe in the middle of a token.
		msg := engine.ErrorMessage([]byte(r.hide(string(body))))
		return transcript.Transcript{}, fmt.Errorf("the server answered %d: %s", resp.StatusCode, msg)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return transcript.Transcript{}, fmt.Errorf("the reply broke off: %w", err)
	}
	if int64(len(body)) > maxReply {
		return transcript.Transcript{}, fmt.Errorf("the server's reply is over %d MiB", maxReply>>20)
	}
	t, err := transcript.Parse(body)
	if err != nil {
		return transcript.Transcript{}, fmt.Errorf("can't use the server's reply: %w", err)
	}
	return t, nil
}

// request returns the upload of f, which is read as it's sent.
func (r Remote) request(ctx context.Context, base string, in engine.Input, f *os.File) (*http.Request, error) {
	fields := [][2]string{
		{"response_format", "verbose_json"},
		{"timestamp_granularities[]", "word"},
		{"timestamp_granularities[]", "segment"},
	}
	if r.Model != "" {
		fields = append(fields, [2]string{"model", r.Model})
	}
	if in.Language != "" {
		fields = append(fields, [2]string{"language", in.Language})
	}
	// What goes before and after the file. Writing to a buffer doesn't fail.
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for _, field := range fields {
		w.WriteField(field[0], field[1])
	}
	// The server needs an extension at most, and the real name can hold anything.
	w.CreateFormFile("file", "audio"+engine.SafeExt(in.Path))
	head := bytes.Clone(form.Bytes())
	form.Reset()
	w.Close()

	body := io.MultiReader(bytes.NewReader(head), f, &form)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/audio/transcriptions", body)
	if err != nil {
		return nil, err
	}
	// Without a length it's sent in chunks, which not every server takes.
	if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
		req.ContentLength = int64(len(head)) + fi.Size() + int64(form.Len())
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	// A server that refuses, for lack of a token or because it's busy, can say
	// so before the file is on its way. Later, its answer would often be lost
	// when it closes the connection. Others start the upload, or it starts by
	// itself after a second.
	req.Header.Set("Expect", "100-continue")
	if r.Token != "" {
		req.Header.Set("Authorization", "Bearer "+r.Token)
	}
	return req, nil
}
