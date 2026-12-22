// Command stt-relay installs a pinned speech-to-text engine and transcribes
// files with it, locally or through a remote stt-relay.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/install"
	"github.com/bithyte/stt-relay/internal/lock"
	"github.com/bithyte/stt-relay/internal/platform"
)

// version is set at build time with -ldflags -X main.version=...
var version = "dev"

const usage = `usage: stt-relay COMMAND [flags]

commands:
  install    download an engine, ffmpeg and a model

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
	switch err := flags.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return 0, true
	case err != nil:
		return 2, true // Parse has said why
	case flags.NArg() > 0:
		fmt.Fprintf(stderr, "stt-relay: unexpected argument %q\n", flags.Arg(0))
		return 2, true
	}
	return 0, false
}

// fail reports err and returns the exit code it calls for.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "stt-relay:", err)
	var model *install.ModelError
	if errors.As(err, &model) {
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
