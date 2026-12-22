package engine

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
)

const (
	pollInterval = 100 * time.Millisecond
	tailLines    = 20 // log lines quoted when the engine doesn't start
)

// stopGrace is how long the engine gets to exit after SIGTERM. Tests shorten it.
var stopGrace = 10 * time.Second

// removeAll removes temp dirs. Tests make it fail.
var removeAll = os.RemoveAll

var errExited = errors.New("the engine exited")

// healthClient keeps no connections open: whisper-server waits for idle ones
// when it is told to stop.
var healthClient = &http.Client{
	Timeout:   5 * time.Second, // per check, there's no limit on the model load
	Transport: &http.Transport{DisableKeepAlives: true},
}

// Process is a running engine.
type Process struct {
	url       string // without a trailing slash
	gpu       string
	tmpDir    string
	ffmpegDir string
	cancel    context.CancelFunc // makes os/exec stop the child
	gone      chan struct{}      // closed as soon as the child has exited
	done      chan struct{}      // closed after gone, once the temp dir is dealt with
	state     *os.ProcessState   // how the child ended; read it after done

	converting sync.Mutex // held while ffmpeg may write to tmpDir

	engine   string
	model    string
	language string // a code or auto, for requests that don't name one
}

// Start runs c's engine and returns once it answers /health, which takes as
// long as loading the model does. All the engine prints goes to log, with one
// Write at a time and none after Done closes. log must not block: the engine
// would stop at its next output, and Stop would wait too.
//
// The engine lives until Stop is called, ctx is cancelled (also after Start
// has returned) or it exits by itself. In each case removing its temp dir is
// tried right after it has exited, before Done closes, and log is told if that
// fails. A caller that only cancels ctx should wait for Done before it exits,
// or the temp dir may stay behind.
//
// The dirs in notOnPath are taken off the engine's PATH, however it names
// them, c's ffmpeg_dir included: whatever is in them isn't to be run by name.
func Start(ctx context.Context, c config.Config, log io.Writer, notOnPath ...string) (*Process, error) {
	language, ok := languageCode(cmp.Or(c.Language, "auto"))
	if !ok {
		return nil, fmt.Errorf("the config's language %q is unknown", c.Language)
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp("", "stt-relay-")
	if err != nil {
		return nil, err
	}
	out, err := newOutput()
	if err != nil {
		removeTmp(tmpDir, log)
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	args, env := Command(c, port, tmpDir)
	cmd := exec.CommandContext(runCtx, c.EngineBin, args...)
	cmd.Env = dropFromPath(env, notOnPath, runtime.GOOS == "windows")
	cmd.Stdout = out.w
	cmd.Stderr = out.w
	if runtime.GOOS != "windows" { // which has no SIGTERM, os/exec kills there
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	}
	cmd.WaitDelay = stopGrace // then it's killed
	if err := cmd.Start(); err != nil {
		cancel()
		out.r.Close()
		out.w.Close()
		removeTmp(tmpDir, log)
		return nil, err
	}

	p := &Process{
		url:       fmt.Sprintf("http://127.0.0.1:%d", port),
		tmpDir:    tmpDir,
		ffmpegDir: c.FFmpegDir,
		cancel:    cancel,
		gone:      make(chan struct{}),
		done:      make(chan struct{}),
		engine:    c.Engine,
		model:     c.ModelName,
		language:  language,
	}
	go out.copyTo(log)
	go func() {
		cmd.Wait() // how it went is in cmd.ProcessState
		p.state = cmd.ProcessState
		cancel()
		close(p.gone) // which ends our ffmpeg
		out.finish()  // the last write to log but for removeTmp's
		p.converting.Lock()
		removeTmp(tmpDir, log)
		p.converting.Unlock()
		close(p.done)
	}()

	err = p.waitHealthy(ctx)
	if err == nil {
		// The engine has written its GPU line, but it may still be in the pipe.
		out.sync(p.done)
		if !p.exited() {
			p.gpu = ParseGPU(c.Engine, string(out.startup))
			out.startup = nil
			return p, nil
		}
		err = errExited
	}
	p.Stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, errExited) {
		err = fmt.Errorf("%s-server exited before it was ready (%v), its last output:\n%s",
			c.Engine, p.state, tail(string(out.startup)))
	}
	return nil, err
}

// removeTmp removes an engine's temp dir, or says in log that it's still there.
func removeTmp(dir string, log io.Writer) {
	if err := removeAll(dir); err != nil {
		fmt.Fprintf(log, "stt-relay: can't remove the temp dir %s: %v\n", dir, err)
	}
}

// tail returns the last lines of a log, and any error lines before them:
// whisper-server prints its long usage after what was wrong.
func tail(log string) string {
	lines := strings.SplitAfter(strings.TrimSpace(log), "\n")
	n := max(0, len(lines)-tailLines)
	var b strings.Builder
	for _, line := range lines[:n] {
		if strings.HasPrefix(line, "error:") {
			b.WriteString(line)
		}
	}
	if b.Len() > 0 {
		b.WriteString("...\n")
	}
	b.WriteString(strings.Join(lines[n:], ""))
	return b.String()
}

// freePort returns a port that was free a moment ago. The engine can't be
// handed a listening socket, so something else could still take it.
func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// waitHealthy returns nil once /health answers 200, or errExited, or ctx's
// error.
func (p *Process) waitHealthy(ctx context.Context) error {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return errExited
		case <-tick.C:
		}
		if !p.healthy(ctx) {
			continue
		}
		// If the engine is gone, whatever took its port has answered.
		if p.exited() {
			return errExited
		}
		return nil
	}
}

func (p *Process) healthy(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (p *Process) exited() bool { return isClosed(p.done) }

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// GPU is the device the engine runs on, such as Vulkan0, or "" for the CPU.
func (p *Process) GPU() string { return p.gpu }

// Done is closed once the engine has exited, for whatever reason, and removing
// its temp dir was tried.
func (p *Process) Done() <-chan struct{} { return p.done }

// Stop ends the engine, by force if it takes longer than 10 s, and returns
// when Done is closed. If the temp dir is still there, it tries once more to
// remove it. It may be called more than once and from several goroutines.
func (p *Process) Stop() {
	p.cancel()
	<-p.done
	// An ffmpeg that outlived the engine may have been in the way. If it still
	// is, the log has the first failure already.
	removeAll(p.tmpDir)
}

// cleanTmp empties the temp dir, which has the WAV of the last request and maybe
// what the engine left. Call it only between requests, as Transcribe does.
func (p *Process) cleanTmp() {
	entries, _ := os.ReadDir(p.tmpDir) // it's gone if the engine is
	for _, e := range entries {
		os.RemoveAll(filepath.Join(p.tmpDir, e.Name()))
	}
}

// These go through the pipe behind what the engine has written, so whoever
// reads one has read all of that. Being shorter than PIPE_BUF, they can end up
// inside a line of the engine's, but never in pieces.
var (
	syncMark = []byte("\x00stt-relay:sync\x00\n")
	endMark  = []byte("\x00stt-relay:end\x00\n")
)

// output is the pipe that the engine's stdout and stderr go to. Waiting for
// EOF wouldn't do to read it to the end: an ffmpeg started by the engine can
// hold it open for longer than the engine lives.
type output struct {
	r, w    *os.File
	synced  chan struct{} // closed at syncMark
	ended   chan struct{} // closed when copyTo is done
	startup []byte        // all output up to syncMark; read it after synced or ended
}

func newOutput() (*output, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &output{r: r, w: w, synced: make(chan struct{}), ended: make(chan struct{})}, nil
}

// copyTo copies the output to log until endMark, without the marks.
func (o *output) copyTo(log io.Writer) {
	defer close(o.ended)
	defer o.r.Close()
	br := bufio.NewReader(o.r)
	starting := true
	for {
		line, err := br.ReadBytes('\n')
		line, isSync := bytes.CutSuffix(line, syncMark)
		line, isEnd := bytes.CutSuffix(line, endMark)
		if len(line) > 0 {
			log.Write(line) // if that fails, the engine still needs its pipe drained
			if starting {
				o.startup = append(o.startup, line...)
			}
		}
		if isSync {
			starting = false
			close(o.synced)
		}
		if isEnd || err != nil {
			return
		}
	}
}

// sync waits until all that the engine has written so far is copied, or until
// done closes, by when that is true too. It may be called once.
func (o *output) sync(done <-chan struct{}) {
	o.w.Write(syncMark) // fails if the engine is gone
	select {
	case <-o.synced:
	case <-done:
	}
}

// finish waits until all that the engine has written is copied. The engine
// must have exited.
func (o *output) finish() {
	o.w.Write(endMark)
	o.w.Close()
	<-o.ended
}
