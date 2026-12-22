package fetch

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type entry struct {
	name string
	body string
	mode int64
	kind byte // tar.TypeReg if zero
	link string
}

func tarGz(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.kind, Linkname: e.link}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeArchive(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func engineArchive(t *testing.T) []byte {
	t.Helper()
	noise := make([]byte, 100_000) // incompressible, so truncation cuts file data
	rand.NewChaCha8([32]byte{}).Read(noise)
	return tarGz(t,
		entry{name: "./", kind: tar.TypeDir, mode: 0o755},
		entry{name: "./server", body: "binary", mode: 0o755},
		entry{name: "lib/", kind: tar.TypeDir, mode: 0o755},
		entry{name: "lib/libx.so", body: string(noise)},
		entry{name: "share/LICENSE", body: "MIT"}, // no directory entry of its own
	)
}

func unpacked(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "engines", "e")
	if err := Unpack(writeArchive(t, engineArchive(t)), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestUnpack(t *testing.T) {
	dir := unpacked(t)
	wantContent(t, filepath.Join(dir, "server"), []byte("binary"))
	wantAbsent(t, dir+".tmp")
	wantContent(t, filepath.Join(dir, "share", "LICENSE"), []byte("MIT"))

	manifest, err := os.ReadFile(filepath.Join(dir, "MANIFEST.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		hashOf([]byte("binary")) + "  server\n",
		hashOf([]byte("MIT")) + "  share/LICENSE\n",
		"  lib/libx.so\n",
	} {
		if !strings.Contains(string(manifest), line) {
			t.Errorf("manifest lacks %q:\n%s", line, manifest)
		}
	}

	if runtime.GOOS == "windows" {
		return // no executable bit
	}
	for name, exec := range map[string]bool{"server": true, "share/LICENSE": false} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode()&0o100 != 0; got != exec {
			t.Errorf("%s: mode %v, executable = %v, want %v", name, info.Mode(), got, exec)
		}
	}
}

func TestUnpackInterrupted(t *testing.T) {
	full := engineArchive(t)
	dir := filepath.Join(t.TempDir(), "e")
	// Cut in the middle of the data, and just short of the gzip trailer.
	for _, n := range []int{len(full) / 2, len(full) - 4} {
		if err := Unpack(writeArchive(t, full[:n]), dir); err == nil {
			t.Fatalf("no error for %d of %d bytes", n, len(full))
		}
		wantAbsent(t, dir)
		wantAbsent(t, dir+".tmp")
	}

	// Killed processes leave their scratch dirs behind.
	for _, tmp := range []string{dir + ".tmp", dir + ".tmp123"} {
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"server", "stale"} {
			if err := os.WriteFile(filepath.Join(tmp, name), []byte("half"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := Unpack(writeArchive(t, full), dir); err != nil {
		t.Fatal(err)
	}
	wantContent(t, filepath.Join(dir, "server"), []byte("binary"))
	wantAbsent(t, filepath.Join(dir, "stale"))
	wantOnly(t, filepath.Dir(dir), "e")
	wantMode(t, dir, 0o755)
}

func TestUnpackKeepsExisting(t *testing.T) {
	dir := t.TempDir() // empty, which a bare rename would replace on Unix
	if err := Unpack(writeArchive(t, engineArchive(t)), dir); err == nil {
		t.Fatal("no error for an existing destination")
	}
	wantAbsent(t, filepath.Join(dir, "server"))
	wantAbsent(t, dir+".tmp")
}

func TestUnpackRejects(t *testing.T) {
	ok := entry{name: "ok", body: "fine"}
	cases := map[string][]entry{
		"parent":            {ok, {name: "../x", body: "x"}},
		"nested parent":     {ok, {name: "a/../../x", body: "x"}},
		"absolute":          {ok, {name: "/abs", body: "x"}},
		"backslash":         {ok, {name: `..\x`, body: "x"}},
		"drive":             {ok, {name: "C:/x", body: "x"}},
		"drive relative":    {ok, {name: "C:x", body: "x"}},
		"newline":           {ok, {name: "a\nb", body: "x"}},
		"symlink":           {ok, {name: "l", kind: tar.TypeSymlink, link: "../x"}},
		"hardlink":          {ok, {name: "l", kind: tar.TypeLink, link: "ok"}},
		"fifo":              {ok, {name: "p", kind: tar.TypeFifo}},
		"own manifest":      {ok, {name: "manifest.sha256", body: "x"}},
		"duplicate":         {ok, {name: "./ok", body: "other"}},
		"no files":          {{name: "d/", kind: tar.TypeDir}},
		"file as directory": {ok, {name: "ok/x", body: "x"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := Unpack(writeArchive(t, tarGz(t, entries...)), filepath.Join(root, "d")); err == nil {
				t.Error("no error")
			}
			left, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range left {
				t.Errorf("left behind: %s", e.Name())
			}
		})
	}
}

func TestVerify(t *testing.T) {
	if err := Verify(unpacked(t)); err != nil {
		t.Fatal(err)
	}

	for name, damage := range map[string]func(path string) error{
		"changed": func(path string) error { return os.WriteFile(path, []byte("MIU"), 0o644) },
		"missing": os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			dir := unpacked(t)
			if err := damage(filepath.Join(dir, "share", "LICENSE")); err != nil {
				t.Fatal(err)
			}
			err := Verify(dir)
			if err == nil || !strings.Contains(err.Error(), "LICENSE") {
				t.Errorf("err = %v, want it to name the file", err)
			}
		})
	}

	t.Run("no manifest", func(t *testing.T) {
		if Verify(t.TempDir()) == nil {
			t.Error("no error")
		}
	})
	t.Run("empty manifest", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "MANIFEST.sha256"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if Verify(dir) == nil {
			t.Error("no error")
		}
	})
}

// What a second run removing our scratch dir mid-extraction would leave: the
// tree made again without the earlier files, and the full manifest.
func TestPublishMissingFile(t *testing.T) {
	root := t.TempDir()
	tmp, dir := filepath.Join(root, "e.tmp1"), filepath.Join(root, "e")
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "b"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := hashOf([]byte("a")) + "  a\n" + hashOf([]byte("b")) + "  b\n"
	if err := publish(tmp, manifest, dir); err == nil {
		t.Error("no error")
	}
	wantAbsent(t, dir)
}
