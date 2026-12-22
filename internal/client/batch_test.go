package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
	"github.com/bithyte/stt-relay/internal/server"
	"github.com/bithyte/stt-relay/internal/transcript"
)

func TestMain(m *testing.M) { enginetest.Main(m) }

var (
	_ Transcriber = (*server.Supervisor)(nil)
	_ Transcriber = Remote{}
)

func sample() transcript.Transcript {
	return transcript.Transcript{
		Task: "transcribe", Language: "ro", Duration: 2, Text: "Salut lume.",
		Segments: []transcript.Segment{{ID: 0, Start: 0, End: 2, Text: "Salut lume."}},
		Words:    []transcript.Word{{Word: "Salut", Start: 0, End: 1}, {Word: "lume.", Start: 1, End: 2}},
		Engine:   "whisper", Model: "small",
	}
}

const sampleSRT = "1\n00:00:00,000 --> 00:00:02,000\nSalut lume.\n\n"

const loopWarning = `suspected loop: "da" 5 times in a row from 00:00:00.000`

// fake is a Transcriber that answers with sample, or as script says for a
// file's base name.
type fake struct {
	starts int
	calls  []engine.Input
	script map[string]func(ctx context.Context) (transcript.Transcript, error)
}

func (f *fake) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	f.calls = append(f.calls, in)
	if s := f.script[filepath.Base(in.Path)]; s != nil {
		return s(ctx)
	}
	return sample(), nil
}

// answer makes f answer for the file called name.
func (f *fake) answer(name string, s func(ctx context.Context) (transcript.Transcript, error)) {
	if f.script == nil {
		f.script = map[string]func(ctx context.Context) (transcript.Transcript, error){}
	}
	f.script[name] = s
}

func warns(context.Context) (transcript.Transcript, error) {
	t := sample()
	t.Warnings = []string{loopWarning}
	return t, nil
}

func fails(context.Context) (transcript.Transcript, error) {
	return transcript.Transcript{}, errors.New("could not decode audio")
}

// batch returns a Batch with all formats that uses f, and its log.
func batch(f *fake) (Batch, *bytes.Buffer) {
	var log bytes.Buffer
	return Batch{
		Start:   func(context.Context) (Transcriber, error) { f.starts++; return f, nil },
		Formats: []string{"json", "srt", "txt"},
		Log:     &log,
	}, &log
}

// touch creates files with some content under dir and returns their paths.
func touch(t *testing.T, dir string, names ...string) []string {
	t.Helper()
	var paths []string
	for _, name := range names {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("content of "+name), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantFiles checks the names of all entries in dir, hidden ones too.
func wantFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s has %q, want %q", dir, got, want)
	}
}

func wantRun(t *testing.T, b Batch, want int, files ...string) {
	t.Helper()
	if got := b.Run(t.Context(), files); got != want {
		t.Errorf("exit %d, want %d\n%s", got, want, b.Log)
	}
}

func wantLog(t *testing.T, b Batch, want ...string) {
	t.Helper()
	log := b.Log.(*bytes.Buffer).String()
	for _, w := range want {
		if !strings.Contains(log, w) {
			t.Errorf("the log lacks %q:\n%s", w, log)
		}
	}
}

func TestWritesOutputs(t *testing.T) {
	in := t.TempDir()
	file := touch(t, in, "talk.mp4")[0]
	for _, out := range []string{"", filepath.Join(t.TempDir(), "new", "dir")} {
		f := &fake{}
		b, _ := batch(f)
		b.OutDir, b.Language = out, "ro"
		wantRun(t, b, 0, file)
		dir, names := in, []string{"talk.mp4", "talk.json", "talk.srt", "talk.txt"}
		if out != "" {
			dir, names = out, names[1:]
		}
		wantFiles(t, dir, names...)
		words, _, _ := transcript.Render(sample(), "verbose_json", true)
		for name, want := range map[string]string{"talk.json": string(words), "talk.srt": sampleSRT, "talk.txt": "Salut lume.\n"} {
			if got := read(t, filepath.Join(dir, name)); got != want {
				t.Errorf("%s is %q, want %q", name, got, want)
			}
		}
		if want := (engine.Input{Path: file, Language: "ro"}); len(f.calls) != 1 || f.calls[0] != want {
			t.Errorf("calls %+v", f.calls)
		}
		wantLog(t, b, "1 transcribed")
	}
	if runtime.GOOS != "windows" {
		// Like any new file, not private like a temp file.
		normal, err := os.Create(filepath.Join(t.TempDir(), "x"))
		if err != nil {
			t.Fatal(err)
		}
		defer normal.Close()
		want, err1 := normal.Stat()
		got, err2 := os.Stat(filepath.Join(in, "talk.srt"))
		if err1 != nil || err2 != nil || got.Mode() != want.Mode() {
			t.Errorf("mode %v, want %v (%v, %v)", got, want, err1, err2)
		}
	}
}

func TestOutputNames(t *testing.T) {
	for file, want := range map[string]string{
		"a.b.mp3": "a.b.srt", "noext": "noext.srt", ".hidden": ".hidden.srt", "x.": "x.srt",
		"..mp3": "..mp3.srt", "...mp3": "...mp3.srt", // not into the parent dirs
	} {
		if runtime.GOOS == "windows" && strings.HasSuffix(file, ".") {
			continue // it drops the dot
		}
		dir, out := t.TempDir(), t.TempDir()
		b, _ := batch(&fake{})
		b.Formats, b.OutDir = []string{"srt"}, out
		wantRun(t, b, 0, touch(t, dir, file)...)
		wantFiles(t, out, want)
	}
}

func TestSkipsDone(t *testing.T) {
	dir := t.TempDir()
	file := touch(t, dir, "talk.mp4")[0]
	f := &fake{}
	b, _ := batch(f)
	wantRun(t, b, 0, file)

	wantRun(t, b, 0, file)
	if len(f.calls) != 1 || f.starts != 1 {
		t.Errorf("%d calls and %d starts, want 1", len(f.calls), f.starts)
	}
	wantLog(t, b, "1 skipped")

	// One is missing. The others may have been edited, so they stay.
	srt, txt := filepath.Join(dir, "talk.srt"), filepath.Join(dir, "talk.txt")
	if err := os.Remove(srt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(txt, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantRun(t, b, 0, file)
	if len(f.calls) != 2 || read(t, srt) != sampleSRT || read(t, txt) != "edited" {
		t.Errorf("%d calls, srt %q, txt %q", len(f.calls), read(t, srt), read(t, txt))
	}

	b.Force = true
	wantRun(t, b, 0, file)
	if len(f.calls) != 3 || read(t, txt) != "Salut lume.\n" {
		t.Errorf("%d calls, txt %q", len(f.calls), read(t, txt))
	}
	wantFiles(t, dir, "talk.mp4", "talk.json", "talk.srt", "talk.txt")
}

// wantRefused checks that the batch exits 2 before anything runs, and names
// the files.
func wantRefused(t *testing.T, b Batch, f *fake, files []string, names ...string) {
	t.Helper()
	for _, force := range []bool{false, true} {
		b.Force = force
		b.Log.(*bytes.Buffer).Reset()
		wantRun(t, b, 2, files...)
		wantLog(t, b, names...)
		if f.starts != 0 {
			t.Error("the engine was started")
		}
		if b.Check(files) == nil {
			t.Error("Check finds nothing wrong")
		}
	}
}

func TestCollision(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "a/x.mp4", "b/x.mp4", "c/x.mp3", "c/x.mp4", "c/y.mp4")
	f := &fake{}
	b, _ := batch(f)
	wantRun(t, b, 0, files[0], files[1], files[2]) // each beside its input
	*f = fake{}

	wantRefused(t, b, f, files[2:4], files[2], files[3])
	wantRefused(t, b, f, []string{files[4], dir + "/a/..//c/y.mp4"}, files[4])
	b.OutDir = filepath.Join(dir, "out")
	b.Formats = []string{"srt"}
	wantRefused(t, b, f, files[:2], files[0], files[1])
	if _, err := os.Stat(b.OutDir); err == nil {
		t.Error("the output dir was created")
	}
}

func TestPathKey(t *testing.T) {
	a, b := filepath.Join("d", "X.srt"), filepath.Join("d", ".", "x.srt")
	if pathKey(a, true) != pathKey(b, true) {
		t.Error("X and x differ where case doesn't count")
	}
	if pathKey(a, false) == pathKey(b, false) {
		t.Error("X and x are the same where case counts")
	}
	abs, err := filepath.Abs("x")
	if err != nil || pathKey("x", false) != pathKey(abs, false) {
		t.Errorf("x and %s differ (%v)", abs, err)
	}
}

func TestInputNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "x.txt", "y.json", "z.mp3", "z.json", "w.srt", "v.mp3")
	f := &fake{}
	b, _ := batch(f)
	wantRefused(t, b, f, files[:1], files[0])
	b.Formats = []string{"txt"}
	wantRefused(t, b, f, files[1:2], files[1]) // NAME.json may be written anyway
	wantRefused(t, b, f, files[2:4], files[3])

	// The same file under another name.
	if err := os.Link(files[5], filepath.Join(dir, "v.txt")); err != nil {
		t.Logf("no hard links here: %v", err)
	} else {
		wantRefused(t, b, f, files[5:6], files[5])
	}

	wantRun(t, b, 0, files[4]) // w.srt isn't in the way of w.txt
	if got := read(t, files[4]); got != "content of w.srt" {
		t.Errorf("w.srt is now %q", got)
	}
}

func TestUsage(t *testing.T) {
	file := touch(t, t.TempDir(), "x.mp3")
	for _, formats := range [][]string{nil, {""}, {"srt", ""}, {"vtt"}, {"text"}, {"JSON"}} {
		f := &fake{}
		b, _ := batch(f)
		b.Formats = formats
		wantRefused(t, b, f, file, "json, srt")
	}
	f := &fake{}
	b, _ := batch(f)
	wantRefused(t, b, f, nil, "no files")
}

func TestContinuesAfterFailure(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "a.mp3", "b.mp3", "c.mp3")
	f := &fake{}
	f.answer("b.mp3", fails)
	b, log := batch(f)
	b.Formats = []string{"txt"}
	wantRun(t, b, 1, files...)
	wantFiles(t, dir, "a.mp3", "a.txt", "b.mp3", "c.mp3", "c.txt")
	wantLog(t, b, files[1]+": could not decode audio")
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	summary := lines[len(lines)-1]
	if !strings.Contains(summary, "2 transcribed") || !strings.Contains(summary, "1 failed: "+files[1]) || strings.Contains(summary, "c.mp3") {
		t.Errorf("summary %q", summary)
	}
}

func TestBadInputs(t *testing.T) {
	dir := t.TempDir()
	missing, folder := filepath.Join(dir, "missing.mp3"), filepath.Join(dir, "folder.mp3")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fake{}
	b, _ := batch(f)
	b.Formats = []string{"txt"}
	wantRun(t, b, 1, missing, folder)
	wantLog(t, b, "2 failed: "+missing+", "+folder)
	if f.starts != 0 {
		t.Error("the engine was started for nothing")
	}
	wantRun(t, b, 1, missing, touch(t, dir, "ok.mp3")[0])
	wantFiles(t, dir, "folder.mp3", "ok.mp3", "ok.txt")
}

// An error names the file once, on one line, whatever its name is.
func TestErrorLines(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "a\nb.mp3")
	b, log := batch(&fake{})
	wantRun(t, b, 1, missing)
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 2 || strings.Count(lines[0], "a?b.mp3") != 1 {
		t.Errorf("log:\n%s", log)
	}

	odd := touch(t, dir, oddName())[0]
	touch(t, dir, strings.TrimSuffix(oddName(), ".mp3")+".srt/in-the-way")
	log.Reset()
	b.Formats, b.Force = []string{"srt"}, true
	wantRun(t, b, 1, odd)
	wantLog(t, b, ".srt")
	if strings.Contains(log.String(), "\n.srt") {
		t.Errorf("log:\n%s", log)
	}
}

func TestUnwritableDir(t *testing.T) {
	dir := t.TempDir()
	file := touch(t, dir, "in/x.mp3", "taken")
	f := &fake{}
	b, _ := batch(f)
	b.OutDir = file[1]
	wantRun(t, b, 1, file[0])
	wantLog(t, b, "taken")

	b.OutDir = ""
	in := filepath.Dir(file[0])
	if err := os.Chmod(in, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(in, 0o755)
	if f, err := os.Create(filepath.Join(in, "probe")); err == nil {
		f.Close()
		t.Skip("everything is writable for this user or on this OS")
	}
	wantRun(t, b, 1, file[0])
	if f.starts != 0 {
		t.Error("transcribed what can't be written")
	}
}

func TestStartFails(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "done.mp3", "a.mp3", "b.mp3")
	touch(t, dir, "done.txt")
	b, log := batch(&fake{})
	b.Formats = []string{"txt"}
	starts := 0
	b.Start = func(context.Context) (Transcriber, error) { starts++; return nil, errors.New("no GPU today") }
	wantRun(t, b, 1, files...)
	wantLog(t, b, "1 skipped", "2 failed: "+files[1]+", "+files[2])
	if n := strings.Count(log.String(), "no GPU today"); n != 1 || starts != 1 {
		t.Errorf("%d starts, the error is there %d times:\n%s", starts, n, log)
	}
}

func TestWarningsExit(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "a.mp3", "b.mp3")
	f := &fake{}
	f.answer("a.mp3", warns)
	b, log := batch(f)
	b.Formats = []string{"srt"}
	for run := range 2 {
		log.Reset()
		wantRun(t, b, 1, files...)
		if len(f.calls) != 2 {
			t.Errorf("run %d: %d calls, want 2", run, len(f.calls))
		}
		wantLog(t, b, "1 with warnings: "+files[0])
		if n := strings.Count(log.String(), loopWarning); n != 1 {
			t.Errorf("run %d: the warning is there %d times:\n%s", run, n, log)
		}
		wantFiles(t, dir, "a.mp3", "a.srt", "a.json", "b.mp3", "b.srt")
	}
	log.Reset()
	b.AllowWarnings = true
	wantRun(t, b, 0, files...)
	wantLog(t, b, loopWarning)
}

func TestForeignJSON(t *testing.T) {
	dir := t.TempDir()
	file := touch(t, dir, "a.mp3", "a.json", "a.txt")
	f := &fake{}
	b, log := batch(f)
	b.Formats = []string{"txt"}
	wantRun(t, b, 0, file[0])
	wantLog(t, b, "a.json", "1 skipped")

	// It isn't replaced for the sake of warnings either, not even with Force,
	// but that's told.
	b.Formats = []string{"srt"}
	const segments = `"segments":[{"id":0,"start":0,"end":1,"text":"x"%s}]`
	for _, foreign := range []string{
		"content of a.json",
		`{"my":"notes"}`,
		`{"segments":[]}`,
		`{"task":"transcribe","language":"ro","segments":null}`,
		`{"task":"transcribe","language":"ro","segments":[]} {}`,
		`{"task":"transcribe","language":"ro",` + fmt.Sprintf(segments, `,"avg_logprob":-0.1`) + `}`,
	} {
		if err := os.WriteFile(file[1], []byte(foreign), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, warn := range []bool{true, false} {
			for _, force := range []bool{false, true} {
				os.Remove(filepath.Join(dir, "a.srt"))
				f.script, b.Force = nil, force
				if warn {
					f.answer("a.mp3", warns)
				}
				log.Reset()
				b.Run(t.Context(), file[:1])
				if got := read(t, file[1]); got != foreign {
					t.Errorf("force %t, warnings %t: %s is now %q", force, warn, foreign, got)
				}
				if told := strings.Contains(log.String(), "a.json already exists"); told != warn {
					t.Errorf("force %t, warnings %t, told: %t\n%s", force, warn, told, log)
				}
				wantFiles(t, dir, "a.mp3", "a.json", "a.txt", "a.srt")
			}
		}
	}

	// Who asks for the JSON and for Force gets both.
	b.Formats, b.Force = []string{"json"}, true
	wantRun(t, b, 0, file[0])
	if got := read(t, file[1]); !strings.Contains(got, "Salut") {
		t.Errorf("a.json is still %q", got)
	}
}

// The JSON that an earlier run left for its warnings doesn't outlive a rerun
// that has none, or others.
func TestStaleWarnings(t *testing.T) {
	dir := t.TempDir()
	file := touch(t, dir, "a.mp3")[0]
	f := &fake{}
	f.answer("a.mp3", func(context.Context) (transcript.Transcript, error) {
		// From a plain server that doesn't say much.
		return transcript.Transcript{Warnings: []string{"old"}}, nil
	})
	b, log := batch(f)
	b.Formats = []string{"srt"}
	wantRun(t, b, 1, file)

	// Without Force it stays, whatever is written beside it.
	f.answer("a.mp3", warns)
	b.Formats = []string{"txt"}
	wantRun(t, b, 1, file)
	if got := read(t, filepath.Join(dir, "a.json")); !strings.Contains(got, `"old"`) {
		t.Errorf("a.json is now %q", got)
	}

	b.Formats, b.Force = []string{"srt"}, true
	wantRun(t, b, 1, file)
	if got := read(t, filepath.Join(dir, "a.json")); strings.Contains(got, `"old"`) || !strings.Contains(got, "suspected loop") {
		t.Errorf("a.json is now %q", got)
	}
	f.script = nil
	wantRun(t, b, 0, file)
	log.Reset()
	b.Force = false
	wantRun(t, b, 0, file)
	wantLog(t, b, "1 skipped")
	if strings.Contains(log.String(), "warning") {
		t.Errorf("old warnings:\n%s", log)
	}
}

// A rerun must notice what's missing, so what tells it that a file is done, or
// that it has warnings, is written at the right end.
func TestWriteOrder(t *testing.T) {
	for _, tt := range []struct {
		formats  []string
		wantJSON bool
	}{
		{[]string{"json", "srt"}, false},
		{[]string{"srt"}, true},
	} {
		dir := t.TempDir()
		file := touch(t, dir, "a.mp3", "a.srt/in-the-way")[0]
		f := &fake{}
		f.answer("a.mp3", warns)
		b, _ := batch(f)
		b.Formats, b.Force = tt.formats, true
		wantRun(t, b, 1, file)
		wantLog(t, b, "1 failed", loopWarning)
		want := []string{"a.mp3", "a.srt"}
		if tt.wantJSON {
			want = append(want, "a.json")
		}
		wantFiles(t, dir, want...)
	}
}

func TestCancel(t *testing.T) {
	c, tmp := enginetest.Config(t, "hang")
	dir := t.TempDir()
	files := touch(t, dir, "a.mp3", "b.mp3")
	ctx, cancel := context.WithCancel(t.Context())
	logs := enginetest.NewLog()
	b, log := batch(&fake{})
	var sup *server.Supervisor
	b.Start = func(ctx context.Context) (t Transcriber, err error) {
		sup, err = server.NewSupervisor(ctx, c, logs)
		return sup, err
	}
	exit := make(chan int, 1)
	go func() { exit <- b.Run(ctx, files) }()
	logs.Wait(t, "hanging", 1)
	cancel()
	if code := <-exit; code != 1 {
		t.Errorf("exit %d", code)
	}
	wantFiles(t, dir, "a.mp3", "b.mp3")
	wantLog(t, b, "2 not done")
	if strings.Contains(log.String(), "failed") {
		t.Errorf("being told to stop isn't a failure:\n%s", log)
	}
	sup.Close()
	wantFiles(t, tmp) // the engine is gone, and its temp dir
	if n := strings.Count(logs.String(), "hanging"); n != 1 {
		t.Errorf("%d files were started", n)
	}
}

func TestCancelDuringStart(t *testing.T) {
	file := touch(t, t.TempDir(), "a.mp3")
	b, log := batch(&fake{})
	ctx, cancel := context.WithCancel(t.Context())
	b.Start = func(ctx context.Context) (Transcriber, error) { cancel(); return nil, ctx.Err() }
	if code := b.Run(ctx, file); code != 1 || strings.Contains(log.String(), "failed") {
		t.Errorf("exit %d\n%s", code, log)
	}
	wantLog(t, b, "1 not done")
}

// A file whose transcript was there in time is written, and if that fails it's
// told, although the run is being stopped.
func TestCancelDuringWrite(t *testing.T) {
	dir := t.TempDir()
	files := touch(t, dir, "a.mp3", "b.mp3")
	touch(t, dir, "a.srt/in-the-way")
	f := &fake{}
	ctx, cancel := context.WithCancel(t.Context())
	f.answer("a.mp3", func(context.Context) (transcript.Transcript, error) { cancel(); return sample(), nil })
	b, _ := batch(f)
	b.Formats, b.Force = []string{"srt"}, true
	if code := b.Run(ctx, files); code != 1 {
		t.Errorf("exit %d", code)
	}
	wantLog(t, b, files[0]+": ", "1 failed: "+files[0], "1 not done")
}

// The engine dies in the middle of a batch: one file fails, the next gets
// another engine.
func TestEngineCrash(t *testing.T) {
	c, _ := enginetest.Config(t, "crash")
	dir := t.TempDir()
	files := touch(t, dir, "a.mp3", "b.mp3", "c.mp3")
	b, _ := batch(&fake{})
	b.Formats = []string{"txt"}
	b.Start = func(ctx context.Context) (Transcriber, error) {
		sup, err := server.NewSupervisor(ctx, c, io.Discard)
		if err != nil {
			return nil, err
		}
		t.Cleanup(sup.Close)
		enginetest.SetMode(t, "healthy") // for the next
		return sup, nil
	}
	wantRun(t, b, 1, files...)
	wantLog(t, b, "2 transcribed", "1 failed: "+files[0])
	wantFiles(t, dir, "a.mp3", "b.mp3", "b.txt", "c.mp3", "c.txt")
}

// oddName is a name that needs care in a form, a log and a file system.
func oddName() string {
	if runtime.GOOS == "windows" {
		return "Lecția 1 'intro' %s;x.mp3"
	}
	return "Lecția 1 \"intro\" %s;\x1b[2J\n.mp3"
}

func TestOddNames(t *testing.T) {
	c, _ := enginetest.Config(t, "healthy")
	sup, err := server.NewSupervisor(t.Context(), c, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Close()
	srv := server.New(c, "", sup)
	srv.Log.SetOutput(io.Discard)
	ts := serve(t, srv.Handler())
	for _, tr := range []Transcriber{sup, Remote{URL: ts.URL}} {
		dir := t.TempDir()
		b, log := batch(&fake{})
		b.Language = "ro"
		b.Start = func(context.Context) (Transcriber, error) { return tr, nil }
		wantRun(t, b, 0, touch(t, dir, oddName())...)
		base := strings.TrimSuffix(oddName(), ".mp3")
		wantFiles(t, dir, base+".mp3", base+".json", base+".srt", base+".txt")
		if got := read(t, filepath.Join(dir, base+".txt")); got != "language ro\n" {
			t.Errorf("the text is %q", got)
		}
		if strings.Contains(log.String(), "\x1b") || strings.Contains(log.String(), "\n.mp3") {
			t.Errorf("the name isn't fit for a terminal: %q", log)
		}
	}
}

// A link that leads nowhere is someone's all the same.
func TestKeepsDanglingLink(t *testing.T) {
	dir := t.TempDir()
	file := touch(t, dir, "a.mp3")[0]
	srt, target := filepath.Join(dir, "a.srt"), filepath.Join(dir, "gone")
	if err := os.Symlink(target, srt); err != nil {
		t.Skipf("can't make a symlink: %v", err)
	}
	b, _ := batch(&fake{})
	b.Formats = []string{"srt", "txt"}
	wantRun(t, b, 0, file)
	if got, err := os.Readlink(srt); err != nil || got != target {
		t.Errorf("a.srt leads to %q, error %v", got, err)
	}

	b.Force = true
	wantRun(t, b, 0, file)
	if got := read(t, srt); got != sampleSRT {
		t.Errorf("a.srt is %q", got)
	}
	wantFiles(t, dir, "a.mp3", "a.srt", "a.txt")
}
