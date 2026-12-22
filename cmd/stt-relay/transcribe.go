package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/bithyte/stt-relay/internal/client"
	"github.com/bithyte/stt-relay/internal/engine"
	"github.com/bithyte/stt-relay/internal/server"
	"github.com/bithyte/stt-relay/internal/transcript"
)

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

// localEngine is a Supervisor whose errors quote what the engine printed last
// about the file.
type localEngine struct {
	*server.Supervisor
	output *tailLog
}

func (l *localEngine) Transcribe(ctx context.Context, in engine.Input) (transcript.Transcript, error) {
	l.output.clear()
	t, err := l.Supervisor.Transcribe(ctx, in)
	output := l.output.String()
	if err == nil || output == "" {
		return t, err
	}
	select {
	case <-l.Failed(): // the error of a failed start has it already
		return t, err
	default:
		return t, fmt.Errorf("%w\nthe engine's last output:\n%s", err, output)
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

func (l *tailLog) clear() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = nil
}

func (l *tailLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "")
}
