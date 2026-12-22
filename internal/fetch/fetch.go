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

// File makes dest hold the file at url (http, https or file) with the given
// sha256. A dest that already matches is kept without a request, and one that
// doesn't is left alone and reported as a *MismatchError. progress gets a
// line of text now and then; it may be nil.
func File(ctx context.Context, url, sha256, dest string, progress io.Writer) error {
	got, err := hashFile(dest)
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

// download streams url into dest+".part" and renames it once the hash
// matches. There's no resume: a .part left by an earlier run is truncated.
func download(ctx context.Context, url, want, dest string, progress io.Writer) (err error) {
	src, size, err := open(ctx, url)
	if err != nil {
		return err
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	defer func() {
		if err != nil {
			os.Remove(part)
		}
	}()

	var r io.Reader = &ctxReader{ctx, src}
	if progress != nil {
		r = io.TeeReader(r, &meter{w: progress, name: filepath.Base(dest), size: size})
	}
	got, err := writeFile(part, os.O_TRUNC, 0o644, r)
	if err != nil {
		return err
	}
	if got != want {
		return &MismatchError{Path: dest, Want: want, Got: got}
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

// writeFile copies r into path and returns the sha256 of what it wrote. The
// data is on disk when it returns, so a rename that follows can't outlive it.
func writeFile(path string, flag int, perm fs.FileMode, r io.Reader) (string, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|flag, perm)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r)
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

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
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
		fmt.Fprintf(m.w, "%s: %d%% (%d of %d MiB)\n", m.name, percent, m.done/mib, m.size/mib)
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
