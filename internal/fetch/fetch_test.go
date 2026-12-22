package fetch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

var payload = bytes.Repeat([]byte("model bytes "), 10000)

func hashOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// serve answers every request with body and counts the requests.
func serve(t *testing.T, body []byte) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s.URL, &requests
}

func wantContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: %d bytes that differ from the %d wanted", path, len(got), len(want))
	}
}

func wantAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s exists (Lstat error: %v)", path, err)
	}
}

func fileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // C:/x
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func TestFileDownloads(t *testing.T) {
	u, _ := serve(t, payload)
	dest := filepath.Join(t.TempDir(), "models", "m.bin")
	var progress bytes.Buffer
	if err := File(context.Background(), u, hashOf(payload), dest, &progress); err != nil {
		t.Fatal(err)
	}
	wantContent(t, dest, payload)
	wantAbsent(t, dest+".part")
	if !strings.Contains(progress.String(), "m.bin: 100%") {
		t.Errorf("progress = %q, want it to reach 100%%", progress.String())
	}
}

func TestFileKeepsMatching(t *testing.T) {
	u, requests := serve(t, payload)
	dest := filepath.Join(t.TempDir(), "m.bin")
	if err := os.WriteFile(dest, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := File(context.Background(), u, hashOf(payload), dest, nil); err != nil {
		t.Fatal(err)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests, want 0", n)
	}
}

func TestFileNeverOverwritesMismatch(t *testing.T) {
	u, requests := serve(t, payload)
	dest := filepath.Join(t.TempDir(), "m.bin")
	other := []byte("something else")
	if err := os.WriteFile(dest, other, 0o644); err != nil {
		t.Fatal(err)
	}
	err := File(context.Background(), u, hashOf(payload), dest, nil)
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("err = %v, want *MismatchError", err)
	}
	if *mismatch != (MismatchError{Path: dest, Want: hashOf(payload), Got: hashOf(other)}) {
		t.Errorf("mismatch = %+v", *mismatch)
	}
	wantContent(t, dest, other)
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests, want 0", n)
	}
}

func TestFileBadHash(t *testing.T) {
	u, _ := serve(t, []byte("wrong bytes"))
	dest := filepath.Join(t.TempDir(), "m.bin")
	err := File(context.Background(), u, hashOf(payload), dest, nil)
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("err = %v, want *MismatchError", err)
	}
	if !strings.Contains(err.Error(), u) {
		t.Errorf("err = %v, want it to name the URL", err)
	}
	wantAbsent(t, dest)
	wantAbsent(t, dest+".part")
}

func TestFileInterrupted(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Promising more than is written makes the server close the connection.
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Write(payload[:len(payload)/2])
	}))
	defer broken.Close()
	dest := filepath.Join(t.TempDir(), "m.bin")
	if err := File(context.Background(), broken.URL, hashOf(payload), dest, nil); err == nil {
		t.Fatal("no error from a cut-off download")
	}
	wantAbsent(t, dest)

	// What a killed process leaves behind, longer than the real file.
	if err := os.WriteFile(dest+".part", bytes.Repeat([]byte("x"), 2*len(payload)), 0o644); err != nil {
		t.Fatal(err)
	}
	u, _ := serve(t, payload)
	if err := File(context.Background(), u, hashOf(payload), dest, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, dest, payload)
	wantAbsent(t, dest+".part")
}

func TestFileStatus(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	dest := filepath.Join(t.TempDir(), "m.bin")
	err := File(context.Background(), s.URL, hashOf(payload), dest, nil)
	if err == nil || !strings.Contains(err.Error(), s.URL) || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v, want it to name the URL and status", err)
	}
	wantAbsent(t, dest)
	wantAbsent(t, dest+".part")
}

func TestFileCancelled(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	u, _ := serve(t, payload)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, from := range []string{u, fileURL(src)} {
		dest := filepath.Join(t.TempDir(), "m.bin")
		if err := File(ctx, from, hashOf(payload), dest, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: err = %v, want context.Canceled", from, err)
		}
		wantAbsent(t, dest)
	}
}

func TestFileURL(t *testing.T) {
	src := filepath.Join(t.TempDir(), "with space.bin")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "m.bin")
	if err := File(context.Background(), fileURL(src), hashOf(payload), dest, nil); err != nil {
		t.Fatal(err)
	}
	wantContent(t, dest, payload)

	dest = filepath.Join(t.TempDir(), "m.bin")
	err := File(context.Background(), fileURL(src), hashOf([]byte("other")), dest, nil)
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("err = %v, want *MismatchError", err)
	}
	wantAbsent(t, dest)
}

func TestFilePath(t *testing.T) {
	for _, c := range []struct{ url, goos, want string }{
		{"file:///tmp/a%20b", "linux", "/tmp/a b"},
		{"file://localhost/tmp/a", "linux", "/tmp/a"},
		{"file:///C:/x/y", "windows", "C:/x/y"},
		{"file://otherhost/tmp/a", "linux", ""},
	} {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		got, err := filePath(u, c.goos)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("filePath(%s, %s) = %q, %v, want %q", c.url, c.goos, got, err, c.want)
		}
	}
}
