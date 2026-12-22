// Package fetch downloads and unpacks pinned files. Nothing it writes gets
// its final name before it is complete and, for downloads, hash-checked.
package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// MismatchError says a file doesn't have the sha256 it is pinned to.
type MismatchError struct {
	Path string
	Want string
	Got  string
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("%s: sha256 is %s, want %s", e.Path, e.Got, e.Want)
}

// badDownloadError is a *MismatchError about downloaded bytes, which never
// reached Path.
type badDownloadError struct{ mismatch MismatchError }

func (e *badDownloadError) Error() string {
	return fmt.Sprintf("downloaded bytes have sha256 %s, want %s; %s not written",
		e.mismatch.Got, e.mismatch.Want, e.mismatch.Path)
}

func (e *badDownloadError) Unwrap() error { return &e.mismatch }

// File makes dest hold the file at url (http, https or file) with the given
// sha256. A dest that already matches is kept without a request, and one that
// doesn't is left alone and reported as a *MismatchError. progress gets a
// line of text now and then; it may be nil.
func File(ctx context.Context, url, sha256, dest string, progress io.Writer) error {
	got, err := HashFile(ctx, dest)
	switch {
	case err == nil && got == sha256:
		return nil
	case err == nil:
		return &MismatchError{Path: dest, Want: sha256, Got: got}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := download(ctx, url, sha256, dest, progress); err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	return nil
}

// download streams url into a scratch file of its own, dest+".part*", and
// renames it once the hash matches. There's no resume: scratch files of
// earlier runs are removed. A run still going loses its file that way and
// fails at the rename.
func download(ctx context.Context, url, want, dest string, progress io.Writer) (err error) {
	src, size, err := open(ctx, url)
	if err != nil {
		return err
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	removeStale(dest + ".part")
	f, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".part*")
	if err != nil {
		return err
	}
	part := f.Name()
	defer func() {
		if err != nil {
			f.Close() // a second Close after writeClose is harmless
			os.Remove(part)
		}
	}()

	var r io.Reader = &ctxReader{ctx, src}
	if progress != nil {
		r = io.TeeReader(r, &meter{w: progress, name: filepath.Base(dest), size: size})
	}
	got, err := writeClose(f, r)
	if err != nil {
		return err
	}
	if got != want {
		return &badDownloadError{MismatchError{Path: dest, Want: want, Got: got}}
	}
	// CreateTemp makes the file private.
	if err := os.Chmod(part, 0o644); err != nil {
		return err
	}
	return os.Rename(part, dest)
}

// open returns the content at rawURL and its size, -1 if unknown.
func open(ctx context.Context, rawURL string) (io.ReadCloser, int64, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, err
	}
	if u.Scheme == "file" {
		return openFile(u)
	}
	// No client timeout: a model takes as long as it takes, and ctx cancels.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	// The pin is of the stored bytes, so no transparent decompression.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, 0, fmt.Errorf("HTTP status %s", resp.Status)
	}
	return resp.Body, resp.ContentLength, nil
}

func openFile(u *url.URL) (io.ReadCloser, int64, error) {
	path, err := filePath(u, runtime.GOOS)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// filePath turns a file URL into a path on goos.
func filePath(u *url.URL, goos string) (string, error) {
	if u.Host != "" && u.Host != "localhost" {
		return "", fmt.Errorf("file URL names another host, %q", u.Host)
	}
	if goos == "windows" {
		return strings.TrimPrefix(u.Path, "/"), nil // /C:/x
	}
	return u.Path, nil
}

// writeFile creates path, which must not exist, and fills it from r as
// writeClose does.
func writeFile(path string, perm fs.FileMode, r io.Reader) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	return writeClose(f, r)
}

// writeClose copies r into f, closes it and returns the sha256 of what it
// wrote. The data is on disk when it returns, so a rename that follows can't
// outlive it.
func writeClose(f *os.File, r io.Reader) (string, error) {
	h := sha256.New()
	_, err := io.Copy(io.MultiWriter(f, h), r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// removeStale removes what earlier runs left: everything next to prefix whose
// name starts like it. It's best effort. Each one is renamed first, which is
// atomic, so a run that is still going can't publish something half removed.
func removeStale(prefix string) {
	dir, base := filepath.Dir(prefix), filepath.Base(prefix)
	entries, _ := os.ReadDir(dir) // not a glob: dir may hold [ or *
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), base) {
			continue
		}
		old := filepath.Join(dir, e.Name())
		if os.Rename(old, old+".old") == nil {
			os.RemoveAll(old + ".old")
		}
	}
}

// HashFile returns the sha256 of a file, in hex. A model takes a while, so it
// stops when ctx is done.
func HashFile(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, &ctxReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ctxReader stops a copy when ctx is done. HTTP bodies do that themselves,
// files don't.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// meter counts what passes through and reports every 10 %, or every 100 MiB
// when the size is unknown.
type meter struct {
	w          io.Writer
	name       string
	size       int64
	done, next int64 // next is the count that triggers a line
}

func (m *meter) Write(p []byte) (int, error) {
	const mib = 1 << 20
	m.done += int64(len(p))
	if m.done < m.next {
		return len(p), nil
	}
	// A failed progress line is no reason to fail the download.
	if m.size > 0 {
		percent := m.done * 100 / m.size
		unit, unitName := int64(mib), "MiB"
		if m.size < mib {
			unit, unitName = 1<<10, "KiB"
		}
		fmt.Fprintf(m.w, "%s: %d%% (%d of %d %s)\n", m.name, percent, m.done/unit, m.size/unit, unitName)
		m.next = min(m.size, ((percent/10+1)*10*m.size+99)/100)
		if m.done >= m.size {
			m.next = m.done + 1
		}
	} else {
		fmt.Fprintf(m.w, "%s: %d MiB\n", m.name, m.done/mib)
		m.next = m.done + 100*mib
	}
	return len(p), nil
}
