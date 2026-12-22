// Command stt-relay installs a pinned speech-to-text engine and transcribes
// files with it, locally or through a remote stt-relay.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/doctor"
	"github.com/bithyte/stt-relay/internal/install"
	"github.com/bithyte/stt-relay/internal/lock"
	"github.com/bithyte/stt-relay/internal/platform"
	"github.com/bithyte/stt-relay/internal/server"
)

// version is set at build time with -ldflags -X main.version=...
var version = "dev"

const usage = `usage: stt-relay COMMAND [flags]

commands:
  install     download an engine, ffmpeg and a model
  doctor      check that what's installed is intact and works
  serve       answer transcription requests over HTTP
  transcribe  write timestamped transcripts of files, here or through a server

stt-relay COMMAND -h lists the command's flags.
stt-relay --version prints the version.
`

// env is what the commands take from the build and the machine.
type env struct {
	engines   []lock.Artifact
	models    []lock.Model
	detect    func() (string, error) // the target of this machine
	dataDir   func() (string, error)
	configDir func() (string, error)
}

func main() {
	os.Exit(run(signalContext(), os.Args[1:], env{
		engines:   lock.Engines(),
		models:    lock.Models(),
		detect:    func() (string, error) { return platform.Detect(platform.Host()) },
		dataDir:   platform.DataDir,
		configDir: platform.ConfigDir,
	}, os.Stdout, os.Stderr))
}

// signalContext returns a context that ends when we're told to stop: by Ctrl-C,
// SIGTERM, or SIGHUP, which a closed terminal sends.
func signalContext() context.Context {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	hangup := !signal.Ignored(syscall.SIGHUP) // it is under nohup
	if hangup {
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	context.AfterFunc(ctx, func() {
		// A second signal kills, for the steps that don't watch ctx. But a
		// terminal can send SIGHUP twice, and nobody chose to do that.
		if hangup {
			signal.Ignore(syscall.SIGHUP)
		}
		stop()
	})
	return ctx
}

func run(ctx context.Context, args []string, e env, stdout, stderr io.Writer) int {
	var command string
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch {
	case command == "install":
		return runInstall(ctx, args, e, stdout, stderr)
	case command == "doctor":
		return runDoctor(ctx, args, e, stdout, stderr)
	case command == "serve":
		return runServe(ctx, args, e, stderr)
	case command == "transcribe":
		return runTranscribe(ctx, args, e, stderr)
	case command == "--version" && len(args) == 0:
		fmt.Fprintln(stdout, "stt-relay", version)
		return 0
	case command == "-h" || command == "--help":
		fmt.Fprint(stderr, usage)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// parseFlags parses a command's arguments, which are flags only. If done is
// true the command must return code.
func parseFlags(flags *flag.FlagSet, args []string, stderr io.Writer) (code int, done bool) {
	flags.SetOutput(stderr)
	if code, done := parsed(flags.Parse(args)); done {
		return code, true
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "stt-relay: unexpected argument %q\n", flags.Arg(0))
		return 2, true
	}
	return 0, false
}

// parseFiles is parseFlags for a command that takes files too, before, between
// and after the flags. All that follows a -- is a file.
func parseFiles(flags *flag.FlagSet, args []string, stderr io.Writer) (files []string, code int, done bool) {
	flags.SetOutput(stderr)
	for {
		if code, done := parsed(flags.Parse(args)); done {
			return nil, code, true
		}
		rest := flags.Args()
		if len(rest) == 0 {
			return files, 0, false
		}
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			return append(files, rest...), 0, false
		}
		files, args = append(files, rest[0]), rest[1:]
	}
}

// parsed says what flags.Parse's error, which it has told already, means for
// the command.
func parsed(err error) (code int, done bool) {
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0, true
	case err != nil:
		return 2, true
	}
	return 0, false
}

// notEmpty is for flags whose value could be a shell variable that isn't set.
func notEmpty(dst *string) func(string) error {
	return func(s string) error {
		if s == "" {
			return errors.New("it's empty")
		}
		*dst = s
		return nil
	}
}

// fail reports err and returns the exit code it calls for.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "stt-relay:", err)
	var usage config.UsageError
	if errors.Is(err, install.ErrUsage) || errors.As(err, &usage) {
		return 2
	}
	return 1
}

func runInstall(ctx context.Context, args []string, e env, stdout, stderr io.Writer) int {
	var o install.Options
	var enginesLock string
	flags := flag.NewFlagSet("stt-relay install", flag.ContinueOnError)
	flags.StringVar(&o.Engine, "engine", "", "whisper or parakeet (required)")
	flags.StringVar(&o.Model, "model", "", "model to install; without it whisper lists its models")
	flags.StringVar(&o.Target, "target", "", "build to install (default the one installed before, else the one detected for this machine)")
	flags.StringVar(&o.ConfigPath, "config", "", "config file to write (default ENGINE.json in the config dir)")
	flags.StringVar(&enginesLock, "engines-lock", "", "`file` of engine pins to use instead of the built-in ones")
	if code, done := parseFlags(flags, args, stderr); done {
		return code
	}
	o.Out = stdout
	if err := prepareInstall(&o, enginesLock, e); err != nil {
		return fail(stderr, err)
	}
	if _, err := install.Run(ctx, o); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// prepareInstall fills in what the flags left to the build and the machine.
func prepareInstall(o *install.Options, enginesLock string, e env) (err error) {
	o.Engines, o.Models = e.engines, e.models
	// A wrong choice of model is told even where the machine can't be detected.
	if _, err := install.CheckChoice(o.Engine, o.Model, o.Models); err != nil {
		return err
	}
	if enginesLock != "" {
		if o.Engines, err = readEnginesLock(enginesLock); err != nil {
			return err
		}
	}
	if o.DataDir, err = e.dataDir(); err != nil {
		return err
	}
	if o.ConfigPath == "" {
		dir, err := e.configDir()
		if err != nil {
			return err
		}
		o.ConfigPath = config.Path(dir, o.Engine)
	}
	if o.Target != "" {
		return nil
	}
	// Not detected again, or another model could move the engine from the build
	// the user chose, or from the GPU to the CPU.
	if o.Target, err = install.KeptTarget(o.ConfigPath, o.Engine); err != nil {
		return err
	}
	if o.Target != "" {
		fmt.Fprintf(o.Out, "keeping target %s, --target changes it\n", o.Target)
		return nil
	}
	o.Target, err = e.detect()
	return err
}

func readEnginesLock(path string) ([]lock.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	pins, err := lock.ParseEngines(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return pins, nil
}

// loadConfig reads the config file at path, or without one that of the engine,
// which may be left out if only one is installed.
func loadConfig(e env, engine, path string) (config.Config, error) {
	if path == "" {
		dir, err := e.configDir()
		if err != nil {
			return config.Config{}, err
		}
		if path, err = config.Pick(dir, engine); err != nil {
			return config.Config{}, err
		}
	}
	c, err := config.Load(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, fmt.Errorf("there is no config at %s, run `stt-relay install --engine %s`", path, cmp.Or(engine, "NAME"))
	}
	if err == nil && engine != "" && engine != c.Engine {
		err = config.UsageError{Msg: fmt.Sprintf("%s is for %s, not %s", path, c.Engine, engine)}
	}
	return c, err
}

func runDoctor(ctx context.Context, args []string, e env, stdout, stderr io.Writer) int {
	var engine, path string
	flags := flag.NewFlagSet("stt-relay doctor", flag.ContinueOnError)
	flags.StringVar(&engine, "engine", "", "whisper or parakeet, needed if both are installed")
	flags.StringVar(&path, "config", "", "config `file` to use (default ENGINE.json in the config dir)")
	if code, done := parseFlags(flags, args, stderr); done {
		return code
	}
	c, err := loadConfig(e, engine, path)
	if err != nil {
		return fail(stderr, err)
	}
	if err := doctor.Run(ctx, c, e.models, stdout); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func runServe(ctx context.Context, args []string, e env, stderr io.Writer) int {
	var engine, path, host, token string
	var port int
	flags := flag.NewFlagSet("stt-relay serve", flag.ContinueOnError)
	flags.StringVar(&engine, "engine", "", "whisper or parakeet, needed if both are installed")
	flags.StringVar(&path, "config", "", "config `file` to use (default ENGINE.json in the config dir)")
	flags.Func("host", "`address` to listen on instead of the config's, 0.0.0.0 for all", notEmpty(&host))
	flags.Func("port", "`port` to listen on instead of the config's", func(s string) (err error) {
		if port, err = strconv.Atoi(s); err != nil || port < 1 || port > 65535 {
			return errors.New("it must be a number from 1 to 65535")
		}
		return nil
	})
	flags.Func("token", "`token` that requests must carry, instead of $STT_RELAY_TOKEN or the config's;\n"+
		"other users of this machine can see it in the process list", notEmpty(&token))
	if code, done := parseFlags(flags, args, stderr); done {
		return code
	}
	c, err := loadConfig(e, engine, path)
	if err != nil {
		return fail(stderr, err)
	}
	c.Host = cmp.Or(host, c.Host)
	c.Port = cmp.Or(port, c.Port)
	c.Token = cmp.Or(token, os.Getenv("STT_RELAY_TOKEN"), c.Token)
	if err := serve(ctx, c, stderr); err != nil {
		return fail(stderr, err)
	}
	return 0
}

const shutdownWait = 5 * time.Second // for the running requests to end

// serve runs the API and its engine. It returns nil once ctx is cancelled, and
// an error if it can't start or go on.
func serve(ctx context.Context, c config.Config, stderr io.Writer) error {
	logger := log.New(stderr, "stt-relay: ", log.LstdFlags)
	// Before the engine, because loading the model for nothing takes a while.
	// Whoever connects already waits until it's loaded.
	ln, err := net.Listen("tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return err
	}
	defer ln.Close()
	if c.Token == "" && !ln.Addr().(*net.TCPAddr).IP.IsLoopback() {
		logger.Printf("no token is set: everyone who can reach %s can use this server", ln.Addr())
	}

	// ctx ends the start of the engine, but after that the requests are ended
	// first, so they can still be answered.
	engineCtx, stopEngine := context.WithCancel(context.WithoutCancel(ctx))
	defer stopEngine()
	detach := context.AfterFunc(ctx, stopEngine)
	logger.Printf("starting %s with model %s", c.Engine, c.ModelName)
	sup, err := server.NewSupervisor(engineCtx, c, stderr)
	detach()
	if ctx.Err() != nil && err != nil {
		return nil
	}
	if err != nil {
		return err
	}
	defer sup.Close()

	srv := server.New(c, version, sup)
	srv.Log = logger
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: logger}
	serveErr := make(chan error, 1)
	go func() { serveErr <- hs.Serve(ln) }()
	logger.Printf("listening on %s, running on %s", ln.Addr(), cmp.Or(sup.GPU(), "the CPU"))

	select {
	case <-ctx.Done():
		logger.Print("shutting down")
	case err = <-serveErr:
	case <-sup.Failed():
		err = errors.New("the engine died and can't be started again")
	}
	// Stop accepting and drop idle connections. Busy ones aren't waited for yet.
	shutdownHTTP(hs, 100*time.Millisecond)
	if !srv.Shutdown(shutdownWait) {
		logger.Printf("a request is still running after %v", shutdownWait)
	}
	// What's left are replies on their way.
	shutdownHTTP(hs, time.Second)
	hs.Close()
	return err
}

func shutdownHTTP(hs *http.Server, wait time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	hs.Shutdown(ctx)
}
