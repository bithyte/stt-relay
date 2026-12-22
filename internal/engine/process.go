package engine

import (
	"bufio"
	"bytes"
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

var errExited = errors.New("the engine exited")

// healthClient keeps no connections open: whisper-server waits for idle ones
// when it is told to stop.
var healthClient = &http.Client{
	Timeout:   5 * time.Second, // per check, there's no limit on the model load
	Transport: &http.Transport{DisableKeepAlives: true},
}

// Process is a running engine.
type Process struct {
	url    string
	gpu    string
	tmpDir string
	cancel context.CancelFunc // makes os/exec stop the child
	done   chan struct{}
}

// Start runs c's engine and returns once it answers /health, which takes as
// long as loading the model does. All the engine prints goes to log, from one
// goroutine, which is finished when Done closes.
//
// The engine lives until Stop is called, ctx is cancelled (also after Start
// has returned) or it exits by itself. In each case its temp dir is removed
// right after it has exited, before Done closes. A caller that only cancels
// ctx should wait for Done before it exits, or the temp dir may stay behind.
func Start(ctx context.Context, c config.Config, log io.Writer) (*Process, error) {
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
		os.RemoveAll(tmpDir)
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	args, env := Command(c, port, tmpDir)
	cmd := exec.CommandContext(runCtx, c.EngineBin, args...)
	cmd.Env = env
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
		os.RemoveAll(tmpDir)
		return nil, err
	}

	p := &Process{
		url:    fmt.Sprintf("http://127.0.0.1:%d", port),
		tmpDir: tmpDir,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go out.copyTo(log)
	go func() {
		cmd.Wait() // how it went is in cmd.ProcessState
		cancel()
		out.finish()
		os.RemoveAll(tmpDir)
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
			c.Engine, cmd.ProcessState, tail(string(out.startup)))
	}
	return nil, err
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

func (p *Process) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// URL is the engine's base URL, without a trailing slash.
func (p *Process) URL() string { return p.url }

// GPU is the device the engine runs on, such as Vulkan0, or "" for the CPU.
func (p *Process) GPU() string { return p.gpu }

// Done is closed once the engine has exited, for whatever reason, and its temp
// dir is gone.
func (p *Process) Done() <-chan struct{} { return p.done }

// Stop ends the engine, by force if it takes longer than 10 s, and returns
// when it has exited and its temp dir is removed. It may be called more than
// once and from several goroutines.
func (p *Process) Stop() {
	p.cancel()
	<-p.done
	// Again, in case an ffmpeg that outlived the engine was in the way.
	os.RemoveAll(p.tmpDir)
}

// CleanTmp empties the temp dir. The engine can leave uploads there.
func (p *Process) CleanTmp() {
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
