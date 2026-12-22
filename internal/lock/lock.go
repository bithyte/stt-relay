// Package lock reads the files that pin every download by URL and sha256.
package lock

import (
	"bufio"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bithyte/stt-relay/internal/platform"
)

// Artifact is a pinned engine or ffmpeg archive.
type Artifact struct {
	Name    string // whisper, parakeet or ffmpeg
	Target  string // e.g. linux-x64-vulkan; only OS and arch for ffmpeg
	Version string
	URL     string
	SHA256  string
}

// Model is a pinned model file.
type Model struct {
	Engine string // whisper, parakeet or vad
	Name   string
	URL    string
	SHA256 string
	Size   int64
	File   string // name on disk
}

//go:embed engines.lock
var enginesLock []byte

//go:embed models.lock
var modelsLock []byte

var (
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
	plainName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Engines returns the archives pinned in this build.
func Engines() []Artifact { return mustParse("engines.lock", enginesLock, ParseEngines) }

// Models returns the models pinned in this build.
func Models() []Model { return mustParse("models.lock", modelsLock, ParseModels) }

// mustParse panics on error: the embedded files are covered by tests.
func mustParse[T any](name string, data []byte, parse func(io.Reader) ([]T, error)) []T {
	out, err := parse(bytes.NewReader(data))
	if err != nil {
		panic(fmt.Sprintf("embedded %s: %v", name, err))
	}
	return out
}

// ParseEngines reads lines of NAME TARGET VERSION URL SHA256.
func ParseEngines(r io.Reader) ([]Artifact, error) {
	var out []Artifact
	err := eachLine(r, 5, func(f []string) error {
		out = append(out, Artifact{Name: f[0], Target: f[1], Version: f[2], URL: f[3], SHA256: f[4]})
		return errors.Join(checkArtifact(f[0], f[1], f[2]), checkPin(f[3], f[4]))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ParseModels reads lines of ENGINE NAME URL SHA256 SIZE FILE.
func ParseModels(r io.Reader) ([]Model, error) {
	var out []Model
	err := eachLine(r, 6, func(f []string) error {
		size, err := strconv.ParseInt(f[4], 10, 64)
		if err != nil || size <= 0 {
			return fmt.Errorf("size %q is not a positive integer", f[4])
		}
		out = append(out, Model{Engine: f[0], Name: f[1], URL: f[2], SHA256: f[3], Size: size, File: f[5]})
		return errors.Join(checkFileName("file", f[5]), checkPin(f[2], f[3]))
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// eachLine calls add with the fields of every line that isn't blank or a
// comment. Errors carry the line number.
func eachLine(r io.Reader, fields int, add func([]string) error) error {
	s := bufio.NewScanner(r)
	for n := 1; s.Scan(); n++ {
		line, _, _ := strings.Cut(s.Text(), "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != fields {
			return fmt.Errorf("line %d: %d fields, want %d", n, len(f), fields)
		}
		if err := add(f); err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	return s.Err()
}

// checkArtifact vets the fields that end up in directory names.
func checkArtifact(name, target, version string) error {
	targets := platform.Targets
	switch name {
	case "whisper", "parakeet":
	case "ffmpeg":
		targets = nil
		for _, t := range platform.Targets {
			targets = append(targets, platform.OSArch(t))
		}
	default:
		return fmt.Errorf("name %q is not whisper, parakeet or ffmpeg", name)
	}
	if !slices.Contains(targets, target) {
		return fmt.Errorf("%s target %q is not one of %s", name, target, strings.Join(targets, ", "))
	}
	return checkFileName("version", version)
}

// checkFileName wants s to be usable as, or in, a file name on every OS.
func checkFileName(what, s string) error {
	if !plainName.MatchString(s) || s == "." || s == ".." {
		return fmt.Errorf("%s %q is not made of letters, digits, '.', '_' and '-' only", what, s)
	}
	return nil
}

func checkPin(url, sum string) error {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "file://") {
		return fmt.Errorf("URL %q is neither https:// nor file://", url)
	}
	if !sha256Hex.MatchString(sum) {
		return fmt.Errorf("sha256 %q is not 64 lowercase hex characters", sum)
	}
	return nil
}
