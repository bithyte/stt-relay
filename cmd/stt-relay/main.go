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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bithyte/stt-relay/internal/client"
	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/install"
	"github.com/bithyte/stt-relay/internal/lock"
	"github.com/bithyte/stt-relay/internal/platform"
	"github.com/bithyte/stt-relay/internal/server"
	"github.com/bithyte/stt-relay/internal/transcript"
)

// version is set at build time with -ldflags -X main.version=...
var version = "dev"

const usage = `usage: stt-relay COMMAND [flags]

commands:
  install     download an engine, ffmpeg and a model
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// A second signal kills, for the steps that don't watch ctx.
	context.AfterFunc(ctx, stop)
	os.Exit(run(ctx, os.Args[1:], env{
		engines:   lock.Engines(),
		models:    lock.Models(),
		detect:    func() (string, error) { return platform.Detect(platform.Host()) },
		dataDir:   platform.DataDir,
		configDir: platform.ConfigDir,
	}, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, e env, stdout, stderr io.Writer) int {
	var command string
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	switch {
	case command == "install":
		return runInstall(ctx, args, e, stdout, stderr)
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
	flags.StringVar(&o.Target, "target", "", "build to install instead of the one detected for this machine")
	flags.StringVar(&o.ConfigPath, "config", "", "config file to write (default ENGINE.json in the config dir)")
	flags.StringVar(&enginesLock, "engines-lock", "", "`file` of engine pins to use instead of the built-in ones")
	if code, done := parseFlags(flags, args, stderr); done {
		return code
	}
	if err := prepareInstall(&o, enginesLock, e); err != nil {
		return fail(stderr, err)
	}
	o.Out = stdout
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
	if o.Target == "" {
		if o.Target, err = e.detect(); err != nil {
			return err
		}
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
	return nil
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
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 30 * time.Second, ErrorLog: logger}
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

func runTranscribe(ctx context.Context, args []string, e env, stderr io.Writer) int {
	var serverURL, token, engineName, path, model, formats string
	b := client.Batch{Log: stderr}
	flags := flag.NewFlagSet("stt-relay transcribe", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprint(stderr, "usage: stt-relay transcribe [flags] FILE...\n\n")
		flags.PrintDefaults()
	}
	flags.Func("server", "base `URL` of a server to use instead of an engine on this machine", notEmpty(&serverURL))
	flags.Func("token", "the server's `token`, instead of $STT_RELAY_TOKEN;\n"+
		"other users of this machine can see it in the process list", notEmpty(&token))
	flags.StringVar(&engineName, "engine", "", "whisper or parakeet, needed if both are installed")
	flags.StringVar(&path, "config", "", "config `file` to use (default ENGINE.json in the config dir)")
	flags.StringVar(&model, "model", "", "model to ask the server for, if it has several")
	flags.StringVar(&b.Language, "language", "", "language of the audio, such as ro, or auto (default the config's or the server's)")
	flags.StringVar(&formats, "format", "json,srt,txt", "what to write, separated by commas")
	flags.Func("out", "`dir` for the output, created if missing (default beside each file)", notEmpty(&b.OutDir))
	flags.BoolVar(&b.Force, "force", false, "transcribe again and replace what exists")
	flags.BoolVar(&b.AllowWarnings, "allow-warnings", false, "exit 0 even if a transcript has warnings")
	files, code, done := parseFiles(flags, args, stderr)
	if done {
		return code
	}
	for _, f := range strings.Split(formats, ",") {
		b.Formats = append(b.Formats, strings.TrimSpace(f))
	}
	if err := cmp.Or(checkFlags(serverURL, token, engineName, path, model, b.Language), b.Check(files)); err != nil {
		fmt.Fprintln(stderr, "stt-relay:", err)
		return 2
	}

	if serverURL != "" {
		remote := client.Remote{URL: serverURL, Token: cmp.Or(token, os.Getenv("STT_RELAY_TOKEN")), Model: model}
		b.Start = func(context.Context) (client.Transcriber, error) { return remote, nil }
		return b.Run(ctx, files)
	}
	c, err := loadConfig(e, engineName, path)
	if err != nil {
		return fail(stderr, err)
	}
	var local *localEngine
	b.Start = func(ctx context.Context) (client.Transcriber, error) {
		fmt.Fprintf(stderr, "starting %s with model %s\n", c.Engine, c.ModelName)
		output := &tailLog{}
		sup, err := server.NewSupervisor(ctx, c, output)
		if err != nil {
			return nil, err // it quotes the output
		}
		local = &localEngine{sup, output}
		fmt.Fprintf(stderr, "running on %s\n", cmp.Or(sup.GPU(), "the CPU"))
		return local, nil
	}
	defer func() {
		if local != nil {
			local.Close()
		}
	}()
	return b.Run(ctx, files)
}

// checkFlags returns an error if transcribe's flags don't go together.
func checkFlags(serverURL, token, engineName, path, model, language string) error {
	if serverURL != "" {
		if engineName != "" || path != "" {
			return errors.New("--engine and --config are for this machine's engine, they don't go with --server")
		}
		return client.CheckURL(serverURL) // the server knows its languages
	}
	switch {
	case model != "":
		return errors.New("--model needs --server, the model of this machine's engine comes from its config")
	case token != "":
		return errors.New("--token needs --server")
	case language != "" && !engine.ValidLanguage(language):
		return fmt.Errorf("unknown language %q", language)
	}
	return nil
}

// localEngine is a Supervisor whose errors quote the engine's last output.
type localEngine struct {
	*server.Supervisor
	output *tailLog
}

func (l *localEngine) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	t, err := l.Supervisor.Transcribe(ctx, in)
	if err == nil {
		return t, nil
	}
	select {
	case <-l.Failed(): // the error of a failed start has it already
		return t, err
	default:
		return t, fmt.Errorf("%w\nthe engine's last output:\n%s", err, l.output)
	}
}

// tailLog keeps the last lines of a log that gets one line per Write, as
// engine.Start's does.
type tailLog struct {
	mu    sync.Mutex
	lines []string
}

const tailLines = 20

func (l *tailLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	if len(l.lines) > tailLines {
		l.lines = l.lines[1:]
	}
	return len(p), nil
}

func (l *tailLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "")
}
