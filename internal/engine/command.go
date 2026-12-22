// Package engine runs whisper-server or parakeet-server as a child process.
package engine

import (
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/bithyte/stt-relay/internal/config"
)

// Command returns the arguments and the environment to run c's engine with,
// listening on the loopback port and keeping uploads in tmpDir.
func Command(c config.Config, port int, tmpDir string) (args, env []string) {
	args = []string{"--host", "127.0.0.1", "--port", strconv.Itoa(port)}
	if c.Engine == "parakeet" {
		args = append(args, parakeetArgs(c, tmpDir)...)
	} else {
		args = append(args, whisperArgs(c, tmpDir)...)
	}
	return args, prependPath(os.Environ(), c.FFmpegDir, runtime.GOOS == "windows")
}

func whisperArgs(c config.Config, tmpDir string) []string {
	// The engine's default is en, which translates. An unknown language is
	// passed on, for the engine to refuse.
	language, _ := languageCode(cmp.Or(c.Language, "auto"))
	args := []string{
		"-m", c.Model,
		"-t", strconv.Itoa(c.Threads),
		"--convert",
		"--tmp-dir", tmpDir,
		"-bs", strconv.Itoa(c.Whisper.BeamSize),
		"-mc", strconv.Itoa(c.Whisper.MaxContext),
		"-ml", "100000", // natural segments, not wrapped at 60 characters
		"-nlp", // no extra language detection pass per reply
		"-l", language,
	}
	if c.Whisper.VAD {
		args = append(args, "--vad", "-vm", c.VADModel)
	}
	if c.GPU {
		return append(args, "-dev", strconv.Itoa(c.GPUDevice))
	}
	return append(args, "-ng")
}

func parakeetArgs(c config.Config, tmpDir string) []string {
	args := []string{
		"--model", c.Model,
		"--threads", strconv.Itoa(c.Threads),
		"--tmp-dir", tmpDir,
		// The form around a file just under our limit makes it a bit bigger.
		"--max-upload-mb", strconv.Itoa(c.MaxUploadMB + 1),
	}
	if c.GPU {
		return append(args, "--gpu-device", strconv.Itoa(c.GPUDevice))
	}
	return append(args, "--no-gpu")
}

// prependPath returns env with dir first on PATH, whose place and spelling it
// keeps. With foldCase, for Windows, "Path" is PATH too.
func prependPath(env []string, dir string, foldCase bool) []string {
	if dir == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	found := false
	for _, kv := range env {
		key, value, _ := strings.Cut(kv, "=")
		if key != "PATH" && !(foldCase && strings.EqualFold(key, "PATH")) {
			out = append(out, kv)
			continue
		}
		if found {
			continue // a second PATH could win over the first
		}
		found = true
		if value != "" { // an empty entry would be the current directory
			value = string(os.PathListSeparator) + value
		}
		out = append(out, key+"="+dir+value)
	}
	if !found {
		out = append(out, "PATH="+dir)
	}
	return out
}

// dropFromPath returns env without the PATH entries that are one of dirs.
func dropFromPath(env, dirs []string, foldCase bool) []string {
	var drop []os.FileInfo
	for _, dir := range dirs {
		if fi, err := os.Stat(dir); err == nil {
			drop = append(drop, fi)
		}
	}
	if len(drop) == 0 {
		return env
	}
	dropped := func(entry string) bool {
		fi, err := os.Stat(cmp.Or(entry, ".")) // empty is the current directory
		return err == nil && slices.ContainsFunc(drop, func(d os.FileInfo) bool { return os.SameFile(d, fi) })
	}
	out := slices.Clone(env)
	for i, kv := range out {
		key, value, _ := strings.Cut(kv, "=")
		if key == "PATH" || foldCase && strings.EqualFold(key, "PATH") {
			kept := slices.DeleteFunc(filepath.SplitList(value), dropped)
			out[i] = key + "=" + strings.Join(kept, string(os.PathListSeparator))
		}
	}
	return out
}
