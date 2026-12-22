package fetch

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// manifestName is the list of an unpacked directory's files, one
// "SHA256  PATH" line each, as sha256sum writes them.
const manifestName = "MANIFEST.sha256"

// Unpack extracts a .tar.gz of regular files and directories into destDir,
// which must not exist. It works in a scratch dir of its own, destDir+".tmp*",
// and renames that once it matches its manifest, so destDir is either complete
// or absent.
func Unpack(archive, destDir string) (err error) {
	destDir = filepath.Clean(destDir)
	switch _, err := os.Lstat(destDir); {
	case err == nil:
		return fmt.Errorf("unpack %s: %s already exists", archive, destDir)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destDir), 0o755); err != nil {
		return err
	}
	removeStale(destDir + ".tmp")
	tmp, err := os.MkdirTemp(filepath.Dir(destDir), filepath.Base(destDir)+".tmp*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(tmp)
		}
	}()

	manifest, err := extract(archive, tmp)
	if err != nil {
		return fmt.Errorf("unpack %s: %w", archive, err)
	}
	return publish(tmp, manifest, destDir)
}

// publish writes the manifest into tmp and renames tmp to destDir, unless a
// listed file is missing or different: another run may have been removing tmp
// while it was filled.
func publish(tmp, manifest, destDir string) error {
	if _, err := writeFile(filepath.Join(tmp, manifestName), 0o644, strings.NewReader(manifest)); err != nil {
		return err
	}
	if err := Verify(tmp); err != nil {
		return err
	}
	// MkdirTemp makes the directory private.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, destDir)
}

// extract writes the archive's entries under dir and returns the manifest.
func extract(archive, dir string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", err
	}

	var lines []string
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		name, err := cleanName(h.Name)
		if err != nil {
			return "", err
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			// Case-insensitive, as macOS and Windows file names are.
			if strings.EqualFold(name, manifestName) {
				return "", fmt.Errorf("entry %q would be overwritten by the manifest", h.Name)
			}
			perm := fs.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				perm = 0o755
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			sum, err := writeFile(target, perm, tr)
			if err != nil {
				return "", err
			}
			lines = append(lines, sum+"  "+name+"\n")
		default:
			return "", fmt.Errorf("entry %q is neither a file nor a directory", h.Name)
		}
	}
	// The tar can end before the gzip stream does. Reading the rest checks
	// the gzip trailer, which catches a cut-off archive.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", errors.New("archive has no files")
	}
	slices.SortFunc(lines, func(a, b string) int {
		return strings.Compare(a[sha256Len:], b[sha256Len:]) // by path
	})
	return strings.Join(lines, ""), nil
}

const sha256Len = 64

// cleanName accepts a slash-separated path that stays inside the directory it
// is relative to, on every OS. Backslashes and colons are refused because
// Windows reads them as separators, drives or streams.
func cleanName(name string) (string, error) {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, `\:`) || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	return path.Clean(name), nil
}

// Verify checks every file listed in dir's manifest.
func Verify(dir string) error {
	entries, err := readManifest(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		got, err := HashFile(context.Background(), e.path)
		if err != nil {
			return err
		}
		if got != e.sha256 {
			return &MismatchError{Path: e.path, Want: e.sha256, Got: got}
		}
	}
	return nil
}

// Files returns the paths of the files listed in dir's manifest.
func Files(dir string) ([]string, error) {
	entries, err := readManifest(dir)
	var files []string
	for _, e := range entries {
		files = append(files, e.path)
	}
	return files, err
}

type manifestEntry struct{ sha256, path string }

func readManifest(dir string) ([]manifestEntry, error) {
	manifest := filepath.Join(dir, manifestName)
	data, err := os.ReadFile(manifest)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s is empty", manifest)
	}
	var entries []manifestEntry
	for line := range strings.Lines(string(data)) {
		want, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "  ")
		if !ok || len(want) != sha256Len {
			return nil, fmt.Errorf("%s: bad line %q", manifest, line)
		}
		name, err := cleanName(name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", manifest, err)
		}
		entries = append(entries, manifestEntry{want, filepath.Join(dir, filepath.FromSlash(name))})
	}
	return entries, nil
}
