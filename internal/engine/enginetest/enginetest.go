// Package enginetest lets a test binary play the engine that engine.Start runs,
// and ffmpeg.
package enginetest

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
)

// WhisperLog is what whisper-server prints about the GPU, with the line that
// counts well before the last ones.
var WhisperLog = "whisper_backend_init_gpu: device 0: Vulkan0 (type: 1)\n" +
	"whisper_backend_init_gpu: found GPU device 0: Vulkan0 (type: 1, cnt: 0)\n" +
	"whisper_backend_init_gpu: using Vulkan0 backend\n" +
	strings.Repeat("whisper_init_state: compute buffer\n", 40) +
	"whisper_backend_init_gpu: no GPU found\n"

const floodLines = 20000

// Main is for a package's TestMain. It turns the test binary into a fake ffmpeg
// if that is its name, see SetFFmpeg, and into a fake engine if STT_FAKE_ENGINE
// is set. The value is the mode, see fakeEngine.
func Main(m *testing.M) {
	mode := os.Getenv("STT_FAKE_ENGINE")
	if mode != "" || isFFmpeg() {
		// The tests stop their children. This is for when the test process
		// itself is killed or times out.
		time.AfterFunc(30*time.Second, func() { os.Exit(1) })
	}
	switch {
	case isFFmpeg():
		os.Exit(fakeFFmpeg(os.Getenv("STT_FAKE_FFMPEG"), os.Args[1:]))
	case mode != "":
		os.Exit(fakeEngine(mode, os.Args[1:]))
	}
	if os.Getenv("GORACE") == "" {
		os.Setenv("GORACE", "atexit_sleep_ms=0") // with -race each child would take a second to exit
	}
	var err error
	if ffmpegDir, err = makeFFmpeg(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(ffmpegDir)
	os.Exit(code)
}

// Config makes engine.Start run this test binary as an engine in the given
// mode, and as an ffmpeg that works. SetMode changes it for later starts. The returned dir is where temp
// dirs go; it must be empty in the end.
func Config(t *testing.T, mode string) (config.Config, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp) // Windows
	SetMode(t, mode)
	c := config.Default("whisper")
	c.EngineBin = exe
	c.Model = "model.bin"
	c.FFmpegDir = FFmpegDir()
	return c, tmp
}

// FFmpegDir is a dir with the fake ffmpeg.
func FFmpegDir() string { return ffmpegDir }

// SetMode sets the mode of the engines started from now on.
func SetMode(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("STT_FAKE_ENGINE", mode)
}

func fakeEngine(mode string, args []string) int {
	flags := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		flags[args[i]] = args[i+1]
	}
	addr := net.JoinHostPort(flags["--host"], flags["--port"])

	gpuLog := WhisperLog
	switch mode {
	case "cpu": // found no GPU
		gpuLog = "whisper_backend_init_gpu: no GPU found\n"
	case "probe": // like parakeet-server, which wants ffmpeg at once
		if err := exec.Command("ffmpeg", "-version").Run(); err != nil {
			fmt.Fprintln(os.Stderr, "error: ffmpeg is not found:", err)
			return 0
		}
	case "badflag": // like whisper-server: the usage is long, and it exits 0
		fmt.Fprintln(os.Stderr, "loading\nerror: unknown argument: --nope")
		for i := range 25 {
			fmt.Fprintf(os.Stderr, "usage %d\n", i+1)
		}
		return 0
	case "leavechild": // exits, but its child still has the output open
		startLeftover()
		fmt.Fprintln(os.Stderr, "error: left a child")
		return 1
	case "keepchild": // runs, with a child that has the output open too
		startLeftover()
	case "leftover": // lives until nobody reads its output
		for {
			if _, err := fmt.Fprintln(os.Stderr, "still here"); err != nil {
				return 0
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "stubborn":
		signal.Ignore(syscall.SIGTERM)
	}

	var polls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		if mode == "loading" {
			http.Error(w, "loading model", http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("/polls", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, polls.Load()) })
	mux.HandleFunc("/path", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, os.Getenv("PATH")) })
	mux.HandleFunc("/crash", func(w http.ResponseWriter, r *http.Request) { os.Exit(3) })
	mux.HandleFunc("/inference", func(w http.ResponseWriter, r *http.Request) {
		language := r.FormValue("language") // reads all of the request
		text, n := "language "+language, 1
		switch mode {
		case "crash":
			fmt.Fprintln(os.Stderr, "crashing")
			os.Exit(3)
		case "hang":
			fmt.Fprintln(os.Stderr, "hanging")
			select {}
		case "loop":
			text, n = "again", 10
		}
		segment := fmt.Sprintf(`{"id":0,"text":" %s","start":0,"end":1}`, text)
		fmt.Fprintf(w, `{"task":"transcribe","language":"english","duration":10,"segments":[%s]}`,
			strings.TrimSuffix(strings.Repeat(segment+",", n), ","))
	})
	mux.HandleFunc("/flood", func(w http.ResponseWriter, r *http.Request) { io.WriteString(os.Stdout, FloodText()) })

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The address goes first, for tests that need it before Start returns.
	// The last line has no end yet when /health starts to answer.
	fmt.Fprintf(os.Stderr, "%s\n%sunfinished", addr, gpuLog)
	fmt.Fprintln(os.Stderr, http.Serve(ln, mux))
	return 1
}

// startLeftover starts a child that outlives this process.
func startLeftover() {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "STT_FAKE_ENGINE=leftover")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// FloodText is more than a pipe holds, and its last line doesn't end either.
func FloodText() string {
	return " line\n" + strings.Repeat("0123456789\n", floodLines) + "last words"
}
