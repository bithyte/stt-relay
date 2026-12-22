package client

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/bithyte/stt-relay/internal/transcript"
)

// formats are the output formats, by file extension, and what
// transcript.Render calls them.
var formats = map[string]string{"json": "verbose_json", "srt": "srt", "txt": "text"}

// job is an input file and where its outputs go.
type job struct {
	input string // as given
	base  string // the outputs' path without the extension
}

func (j job) output(format string) string { return j.base + "." + format }

// plan returns a job per file, or an error if the batch can't be run as asked.
func (b Batch) plan(files []string) ([]job, error) {
	if len(files) == 0 {
		return nil, errors.New("there are no files to transcribe")
	}
	if len(b.Formats) == 0 {
		return nil, errors.New("no format is given, there are json, srt and txt")
	}
	for _, f := range b.Formats {
		if formats[f] == "" {
			return nil, fmt.Errorf("unknown format %q, there are json, srt and txt", f)
		}
	}
	jobs := make([]job, len(files))
	bases := map[string]string{}  // to the input
	inputs := map[string]string{} // the same
	for i, file := range files {
		dir, name := filepath.Split(filepath.Clean(file))
		if stem := strings.TrimSuffix(name, filepath.Ext(name)); stem != "" {
			name = stem
		}
		if b.OutDir != "" {
			dir = b.OutDir
		}
		j := job{input: file, base: filepath.Join(dir, name)}
		key := pathKey(j.base, foldCase)
		if other, ok := bases[key]; ok {
			return nil, fmt.Errorf("the outputs of %s and %s would both be %s", other, file, j.output(b.Formats[0]))
		}
		bases[key] = file
		inputs[pathKey(file, foldCase)] = file
		jobs[i] = j
	}
	return jobs, b.checkInputs(jobs, inputs)
}

// checkInputs returns an error if an output would replace an input. inputs has
// them by pathKey.
func (b Batch) checkInputs(jobs []job, inputs map[string]string) error {
	infos := make([]os.FileInfo, len(jobs))
	for i, j := range jobs {
		infos[i], _ = os.Stat(j.input) // a missing file is told about later
	}
	// The JSON may be written without being asked for.
	for _, format := range append([]string{"json"}, b.Formats...) {
		for _, j := range jobs {
			out := j.output(format)
			input, ok := inputs[pathKey(out, foldCase)]
			if fi, err := os.Stat(out); err == nil && !ok {
				// Links can give a file more than one path.
				i := slices.IndexFunc(infos, func(in os.FileInfo) bool { return in != nil && os.SameFile(in, fi) })
				if ok = i >= 0; ok {
					input = jobs[i].input
				}
			}
			if ok {
				return fmt.Errorf("the output %s of %s would replace the input %s", out, j.input, input)
			}
		}
	}
	return nil
}

// foldCase is whether X and x are usually the same file here.
const foldCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// pathKey is equal for two spellings of a path.
func pathKey(path string, fold bool) string {
	if abs, err := filepath.Abs(path); err == nil { // it also cleans
		path = abs
	}
	if fold {
		path = strings.ToLower(path)
	}
	return path
}

// done reports whether an output is there already.
func done(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// stored returns the warnings in j's JSON file, if there is one.
func (b Batch) stored(j job) []string {
	path := j.output("json")
	if !done(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	var t transcript.Transcript
	if err == nil {
		t, err = transcript.Parse(data)
	}
	if err != nil {
		b.logf("%s: can't tell if it had warnings, %s isn't a transcript: %v", oneLine(j.input), oneLine(path), err)
	}
	return t.Warnings
}

// write writes j's outputs, or without Force the missing ones, and returns
// their paths. A run that's cut short has to leave a mark for the next: the
// JSON is last, so that it's missing, unless it's only there for its warnings.
func (b Batch) write(j job, t transcript.Transcript) (written []string, err error) {
	var order []string
	for _, f := range b.Formats {
		if f != "json" && !slices.Contains(order, f) {
			order = append(order, f)
		}
	}
	if slices.Contains(b.Formats, "json") {
		order = append(order, "json")
	} else if len(t.Warnings) > 0 {
		order = append([]string{"json"}, order...)
	}
	for _, f := range order {
		path := j.output(f)
		if !b.Force && done(path) {
			if f == "json" && len(t.Warnings) > 0 {
				b.logf("%s: %s already exists, so the warnings aren't kept", oneLine(j.input), oneLine(path))
			}
			continue
		}
		body, _, err := transcript.Render(t, formats[f], true)
		if err != nil {
			return written, err
		}
		if err := writeFile(path, body); err != nil {
			return written, err
		}
		written = append(written, path)
	}
	return written, nil
}

// writeFile writes a file through a temp file next to it, so that an output is
// either complete or not there.
func writeFile(path string, body []byte) error {
	tmp, err := createTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	_, err = tmp.Write(body)
	if err == nil {
		err = tmp.Sync()
	}
	// Windows won't rename an open file.
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// createTemp is os.CreateTemp, but the file gets the mode of a normal one.
func createTemp(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, ".stt-relay-"+rand.Text()+".tmp"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
}

// checkWritable returns an error if dir can't take new files.
func checkWritable(dir string) error {
	f, err := createTemp(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Close(), os.Remove(f.Name()))
}
