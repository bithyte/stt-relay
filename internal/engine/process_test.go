package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
)

// fakeConfig makes Start run this test binary as an engine in the given mode.
// The returned dir is where temp dirs go; it must be empty in the end.
func fakeConfig(t *testing.T, mode string) (config.Config, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp) // Windows
	t.Setenv("STT_FAKE_ENGINE", mode)
	c := config.Default("whisper")
	c.EngineBin = exe
	c.Model = "model.bin"
	c.FFmpegDir = filepath.Join(tmp, "no-such-ffmpeg")
	return c, tmp
}

func start(t *testing.T, ctx context.Context, c config.Config, log io.Writer) *Process {
	t.Helper()
	p, err := Start(ctx, c, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Stop)
	return p
}

func get(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Errorf("%v left in %s", entries, dir)
	}
}

func waitDone(t *testing.T, p *Process) {
	t.Helper()
	select {
	case <-p.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("Done is still open")
	}
}

func TestStartHealthy(t *testing.T) {
	c, _ := fakeConfig(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	if !strings.HasPrefix(p.URL(), "http://127.0.0.1:") {
		t.Errorf("URL %q", p.URL())
	}
	get(t, p.URL()+"/health")
	if got := p.GPU(); got != "Vulkan0" {
		t.Errorf("GPU %q, want Vulkan0", got)
	}
	if path := get(t, p.URL()+"/path"); !strings.HasPrefix(path, c.FFmpegDir+string(os.PathListSeparator)) {
		t.Errorf("the child's PATH is %q, want %q first", path, c.FFmpegDir)
	}
	select {
	case <-p.Done():
		t.Error("Done is closed while the engine runs")
	default:
	}
	if fi, err := os.Stat(p.tmpDir); err != nil || !fi.IsDir() {
		t.Errorf("no temp dir: %v", err)
	}
}

// lateLog holds up the log until the engine has answered a health check, so
// the GPU lines are still in the pipe by then.
type lateLog struct {
	t    *testing.T
	once sync.Once
}

func (l *lateLog) Write(b []byte) (int, error) {
	l.once.Do(func() {
		url := "http://" + strings.TrimSpace(string(b)) + "/polls"
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			resp, err := http.Get(url)
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "0" {
				return
			}
		}
		l.t.Error("nobody asked for /health")
	})
	return len(b), nil
}

func TestGPUWithLateLog(t *testing.T) {
	c, _ := fakeConfig(t, "healthy")
	p := start(t, t.Context(), c, &lateLog{t: t})
	if got := p.GPU(); got != "Vulkan0" {
		t.Errorf("GPU %q, want Vulkan0", got)
	}
}

func TestLogIsComplete(t *testing.T) {
	c, _ := fakeConfig(t, "healthy")
	var log bytes.Buffer
	p := start(t, t.Context(), c, &log)
	get(t, p.URL()+"/flood") // hangs if nobody drains the pipe
	p.Stop()
	want := strings.TrimPrefix(p.URL(), "http://") + "\n" + whisperLog + "unfinished" + floodText()
	if got := log.String(); got != want {
		t.Errorf("the log has %d bytes, want %d; it starts with %.300q", len(got), len(want), got)
	}
}

func TestStop(t *testing.T) {
	c, tmp := fakeConfig(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	if err := os.WriteFile(filepath.Join(p.tmpDir, "upload"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.Stop()
			select {
			case <-p.Done():
			default:
				t.Error("Stop returned before the engine was gone")
			}
			wantEmpty(t, tmp)
		}()
	}
	wg.Wait()
	if d := time.Since(begin); d > 10*time.Second {
		t.Errorf("Stop took %v", d)
	}
	p.Stop()
	p.CleanTmp()
	wantEmpty(t, tmp)
}

func TestStopKills(t *testing.T) {
	c, tmp := fakeConfig(t, "stubborn")
	old := stopGrace
	stopGrace = 200 * time.Millisecond
	defer func() { stopGrace = old }()
	p := start(t, t.Context(), c, io.Discard)
	begin := time.Now()
	p.Stop()
	if d := time.Since(begin); runtime.GOOS != "windows" && d < stopGrace {
		t.Errorf("killed after %v, before the grace period was over", d)
	}
	wantEmpty(t, tmp)
}

// lockedLog can be read while the engine still writes to it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestStopLeftoverChild(t *testing.T) {
	c, tmp := fakeConfig(t, "keepchild")
	log := &lockedLog{}
	p := start(t, t.Context(), c, log)
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(log.String(), "still here"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the engine's child doesn't run")
		}
	}
	// From here on that child writes until its output is closed.
	within(t, 20*time.Second, p.Stop)
	wantEmpty(t, tmp)
}

// On Windows, say, an ffmpeg that outlives the engine keeps its files.
func TestTmpDirStays(t *testing.T) {
	c, tmp := fakeConfig(t, "healthy")
	fail := errors.New("still in use")
	old := removeAll
	defer func() { removeAll = old }()
	removeAll = func(dir string) error { return fail }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log bytes.Buffer
	p := start(t, ctx, c, &log)
	cancel()
	waitDone(t, p)
	if got := log.String(); !strings.Contains(got, fail.Error()) || !strings.Contains(got, p.tmpDir) {
		t.Errorf("the log doesn't say that %s stays: %.300q", p.tmpDir, got)
	}
	removeAll = old
	p.Stop() // tries again
	wantEmpty(t, tmp)
}

func TestStartExitZero(t *testing.T) {
	c, tmp := fakeConfig(t, "badflag")
	_, err := Start(t.Context(), c, io.Discard)
	if err == nil {
		t.Fatal("no error")
	}
	// The last 20 lines, and the error although it came before them.
	for _, want := range []string{"whisper-server", "exit status 0", "error: unknown argument: --nope\n", "usage 6\n", "usage 25"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	for _, bad := range []string{"loading", "usage 5\n"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error %q has %q, which is not in the last %d lines", err, bad, tailLines)
		}
	}
	wantEmpty(t, tmp)
}

func TestStartLeftoverChild(t *testing.T) {
	c, tmp := fakeConfig(t, "leavechild")
	begin := time.Now()
	_, err := Start(t.Context(), c, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "error: left a child") {
		t.Errorf("got %v, want the engine's error", err)
	}
	if d := time.Since(begin); d > 20*time.Second {
		t.Errorf("Start waited %v for the engine's child", d)
	}
	wantEmpty(t, tmp)
}

func TestStartNoBinary(t *testing.T) {
	c, tmp := fakeConfig(t, "healthy")
	c.EngineBin = filepath.Join(tmp, "gone")
	if _, err := Start(t.Context(), c, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("got %v, want a not-exist error", err)
	}
	wantEmpty(t, tmp)
}

// firstLine passes on the first line written to it.
type firstLine struct {
	once sync.Once
	line chan string
}

func (f *firstLine) Write(b []byte) (int, error) {
	f.once.Do(func() { f.line <- strings.TrimSpace(string(b)) })
	return len(b), nil
}

func TestStartCancelled(t *testing.T) {
	c, tmp := fakeConfig(t, "loading")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := &firstLine{line: make(chan string, 1)}
	failed := make(chan error, 1)
	go func() {
		_, err := Start(ctx, c, log)
		failed <- err
	}()
	var addr string
	select {
	case addr = <-log.line:
	case err := <-failed:
		t.Fatalf("Start returned early: %v", err)
	}
	cancel()
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if conn, err := net.Dial("tcp", addr); err == nil {
		conn.Close()
		t.Error("the engine still runs")
	}
	wantEmpty(t, tmp)
}

func TestCancelAfterStart(t *testing.T) {
	c, tmp := fakeConfig(t, "healthy")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := start(t, ctx, c, io.Discard)
	cancel()
	waitDone(t, p)
	wantEmpty(t, tmp)
}

func TestDoneOnCrash(t *testing.T) {
	c, tmp := fakeConfig(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	if resp, err := http.Get(p.URL() + "/crash"); err == nil {
		resp.Body.Close()
		t.Error("the engine answered instead of crashing")
	}
	waitDone(t, p)
	p.Stop()
	wantEmpty(t, tmp)
}

// Something else took the port and answers /health, while the engine exits.
func TestExitBeatsHealth(t *testing.T) {
	p := &Process{done: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(p.done)
	}))
	defer srv.Close()
	p.url = srv.URL
	if err := p.waitHealthy(t.Context()); !errors.Is(err, errExited) {
		t.Errorf("got %v, want %v", err, errExited)
	}
}

func TestCleanTmp(t *testing.T) {
	c, _ := fakeConfig(t, "healthy")
	p := start(t, t.Context(), c, io.Discard)
	if err := os.MkdirAll(filepath.Join(p.tmpDir, "dir", "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.tmpDir, "upload.wav"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.CleanTmp()
	wantEmpty(t, p.tmpDir) // which fails if the dir is gone
}
