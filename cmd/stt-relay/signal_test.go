package main

import (
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine/enginetest"
)

// asCommand is set for the test binary to be stt-relay itself. Its value is
// "nohup" to have SIGHUP ignored from the start.
const asCommand = "STT_RUN_MAIN"

func TestMain(m *testing.M) {
	if how := os.Getenv(asCommand); how != "" {
		os.Unsetenv(asCommand) // the engine is this binary too
		if how == "nohup" {
			signal.Ignore(syscall.SIGHUP)
		}
		main()
	}
	enginetest.Main(m)
}

// startMain runs `stt-relay serve` in a process of its own, until it listens.
func startMain(t *testing.T, how string) (cmd *exec.Cmd, stderr *enginetest.Log, tmp string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("there are no such signals")
	}
	t.Setenv("STT_RELAY_TOKEN", "")
	c, tmp := enginetest.Config(t, "healthy")
	path := t.TempDir() + "/my.json"
	if err := config.Save(path, c); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(os.Args[0], "serve", "--config", path, "--port", freePort(t))
	cmd.Env = append(os.Environ(), asCommand+"="+how)
	stderr = enginetest.NewLog()
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	stderr.Wait(t, "listening on", 1)
	return cmd, stderr, tmp
}

// wantStopped checks that the command exits 0 and leaves nothing.
func wantStopped(t *testing.T, cmd *exec.Cmd, stderr *enginetest.Log, tmp string) {
	t.Helper()
	timer := time.AfterFunc(20*time.Second, func() { cmd.Process.Kill() })
	defer timer.Stop()
	if err := cmd.Wait(); err != nil {
		t.Errorf("it ended with %v\n%s", err, stderr)
	}
	wantEmpty(t, tmp)
}

// A terminal that closes can send more than one SIGHUP.
func TestHangup(t *testing.T) {
	cmd, stderr, tmp := startMain(t, "yes")
	cmd.Process.Signal(syscall.SIGHUP)
	stderr.Wait(t, "shutting down", 1)
	cmd.Process.Signal(syscall.SIGHUP)
	wantStopped(t, cmd, stderr, tmp)
}

func TestNohup(t *testing.T) {
	cmd, stderr, tmp := startMain(t, "nohup")
	cmd.Process.Signal(syscall.SIGHUP)
	time.Sleep(200 * time.Millisecond) // for it to show an effect
	if strings.Contains(stderr.String(), "shutting down") {
		t.Errorf("SIGHUP ended it:\n%s", stderr)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	wantStopped(t, cmd, stderr, tmp)
}
