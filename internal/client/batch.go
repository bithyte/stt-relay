// Package client is the transcribe command: it runs files through an engine or
// a remote server, one after the other, and writes the results.
package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/transcript"
)

// Transcriber turns a file into a transcript that has been checked for loops
// and emptiness. *server.Supervisor and Remote are Transcribers.
type Transcriber interface {
	Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error)
}

// Batch transcribes files and writes NAME.json, NAME.srt and NAME.txt.
type Batch struct {
	// Start returns what does the work. It's called once, when the first file
	// needs it. Whatever it starts is the caller's to stop, after Run.
	Start         func(context.Context) (Transcriber, error)
	Formats       []string  // json, srt or txt
	OutDir        string    // created if missing; "" is beside each input
	Language      string    // "" leaves it to the Transcriber
	Force         bool      // transcribe and replace what exists
	AllowWarnings bool      // they don't count for the exit code
	Log           io.Writer // progress, warnings and errors
}

// Check returns an error if Run would refuse to start: for lack of files, a
// format that doesn't exist, or outputs that would replace each other or an
// input.
func (b Batch) Check(files []string) error {
	_, err := b.plan(files)
	return err
}

// Run transcribes the files in order and returns the exit code: 2 if Check
// fails, 1 if a file failed, has warnings or wasn't reached before ctx ended.
//
// Files whose outputs all exist are skipped, but their stored warnings count.
// If only some exist they are kept and the others written.
func (b Batch) Run(ctx context.Context, files []string) (exitCode int) {
	jobs, err := b.plan(files)
	if err != nil {
		b.logf("%v", err)
		return 2
	}
	if b.OutDir != "" {
		if err := os.MkdirAll(b.OutDir, 0o777); err != nil {
			b.logf("%v", err)
			return 1
		}
	}
	start := b.startOnce()
	var transcribed, skipped int
	var failed, warned []string
	for i, j := range jobs {
		name := oneLine(j.input)
		var warnings []string
		if ctx.Err() == nil {
			var skip bool
			warnings, skip, err = b.file(ctx, j, start, fmt.Sprintf("file %d of %d", i+1, len(jobs)))
			switch {
			case skip:
				skipped++
			case err == nil:
				transcribed++
			case err != errStopped:
				b.logf("%s: %s", name, j.describe(err))
				failed = append(failed, name)
			}
		}
		for _, w := range warnings {
			b.logf("%s: warning: %s", name, oneLine(w))
		}
		if len(warnings) > 0 {
			warned = append(warned, name)
		}
	}

	summary := fmt.Sprintf("%d transcribed", transcribed)
	if skipped > 0 {
		summary += fmt.Sprintf("; %d skipped", skipped)
	}
	if len(warned) > 0 {
		summary += fmt.Sprintf("; %d with warnings: %s", len(warned), strings.Join(warned, ", "))
	}
	undone := len(jobs) - transcribed - skipped - len(failed)
	if undone > 0 {
		summary += fmt.Sprintf("; stopped, %d not done", undone)
	}
	if len(failed) > 0 {
		summary += fmt.Sprintf("; %d failed: %s", len(failed), strings.Join(failed, ", "))
	}
	b.logf("%s", summary)
	if len(failed) > 0 || undone > 0 || len(warned) > 0 && !b.AllowWarnings {
		return 1
	}
	return 0
}

// startOnce returns a function that calls Start the first time and then gives
// the same answer. Only the first caller gets a failure in full, it can be long.
func (b Batch) startOnce() func(context.Context) (Transcriber, error) {
	var t Transcriber
	var failed error
	return func(ctx context.Context) (_ Transcriber, err error) {
		if t == nil && failed == nil {
			if t, err = b.Start(ctx); err != nil {
				t, failed = nil, errors.New("not tried, the start failed")
				return nil, err
			}
		}
		return t, failed
	}
}

// errStopped is for a file that ctx has ended.
var errStopped = errors.New("stopped")

// describe returns err's message to follow the input's name. It's one line,
// unless it quotes an engine's output.
func (j job) describe(err error) string {
	var path *fs.PathError
	var link *os.LinkError
	if errors.As(err, &path) && path.Path == j.input {
		return path.Err.Error()
	}
	if path != nil || errors.As(err, &link) {
		return oneLine(err.Error()) // a path can hold a line break
	}
	return err.Error()
}

// file does one job. progress goes in the log if there's something to do.
func (b Batch) file(ctx context.Context, j job, start func(context.Context) (Transcriber, error), progress string) (warnings []string, skipped bool, err error) {
	missing := false
	for _, f := range b.Formats {
		missing = missing || !done(j.output(f))
	}
	name := oneLine(j.input)
	// Even if the input itself is gone by now: there's nothing left to do for it.
	if !missing && !b.Force {
		b.logf("%s: skipped, it's done already", name)
		return b.stored(j), true, nil
	}
	// Both now, rather than after loading a model or an hour of work.
	if err := checkReadable(j.input); err != nil {
		return nil, false, err
	}
	if err := checkWritable(filepath.Dir(j.base)); err != nil {
		return nil, false, err
	}
	t, err := start(ctx)
	if err != nil && ctx.Err() != nil {
		return nil, false, errStopped
	}
	if err != nil {
		return nil, false, err
	}
	b.logf("%s: transcribing, %s", name, progress)
	began := time.Now()
	res, err := t.Transcribe(ctx, engine.Input{Path: j.input, Language: b.Language})
	if err != nil && ctx.Err() != nil {
		return nil, false, errStopped
	}
	if err != nil {
		return nil, false, err
	}
	written, err := b.write(j, res)
	if err == nil {
		b.logf("%s: %v of audio took %v, wrote %s", name, seconds(res.Duration),
			time.Since(began).Round(time.Second), oneLine(strings.Join(written, ", ")))
	}
	return res.Warnings, false, err
}

func seconds(s float64) time.Duration {
	return time.Duration(s * float64(time.Second)).Round(time.Second)
}

func checkReadable(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return errors.New("it's a directory")
	}
	if !fi.Mode().IsRegular() {
		return nil // opening a pipe twice would break it
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// logf writes to Log, without the control characters that names and a server's
// messages can hold.
func (b Batch) logf(format string, args ...any) {
	line := strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return -1
		case unicode.IsControl(r):
			return '?'
		}
		return r
	}, fmt.Sprintf(format, args...))
	fmt.Fprintf(b.Log, "%s\n", strings.TrimRight(line, "\n"))
}

// oneLine is for text that has to stay on its line.
func oneLine(s string) string { return strings.ReplaceAll(s, "\n", "?") }
