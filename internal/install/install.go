// Package install downloads a pinned engine, ffmpeg and a model into the data
// dir and writes the engine's config.
package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bithyte/stt-relay/internal/config"
	"github.com/bithyte/stt-relay/internal/fetch"
	"github.com/bithyte/stt-relay/internal/lock"
	"github.com/bithyte/stt-relay/internal/platform"
)

// Options says what to install and where.
type Options struct {
	Engine     string // whisper or parakeet
	Model      string // may be empty if the engine has only one
	Target     string
	DataDir    string
	ConfigPath string
	Engines    []lock.Artifact
	Models     []lock.Model
	Out        io.Writer // progress; may be nil
}

// ErrUsage matches, with errors.Is, the errors about what was asked for: a
// missing or unknown engine, model or target.
var ErrUsage = errors.New("usage error")

type usageError string

func (e usageError) Error() string        { return string(e) }
func (e usageError) Is(target error) bool { return target == ErrUsage }

// ModelError says no model, or an unknown one, was chosen.
type ModelError struct {
	Engine  string
	Model   string // empty if none was given
	Choices []lock.Model
}

func (e *ModelError) Error() string {
	var b strings.Builder
	if e.Model == "" {
		fmt.Fprintf(&b, "choose a %s model with --model:", e.Engine)
	} else {
		fmt.Fprintf(&b, "unknown %s model %q, choose one of:", e.Engine, e.Model)
	}
	for _, m := range e.Choices {
		fmt.Fprintf(&b, "\n  %s (%s)", m.Name, size(m.Size))
	}
	return b.String()
}

// Is makes a ModelError an ErrUsage.
func (e *ModelError) Is(target error) bool { return target == ErrUsage }

// CheckChoice returns the model that engine and model name. It needs nothing
// about the machine, so it can run before the target is detected.
func CheckChoice(engine, model string, models []lock.Model) (lock.Model, error) {
	if engine != "whisper" && engine != "parakeet" {
		return lock.Model{}, usageError(fmt.Sprintf("--engine must be whisper or parakeet, not %q", engine))
	}
	var choices []lock.Model
	for _, m := range models {
		if m.Engine == engine {
			choices = append(choices, m)
		}
	}
	if model == "" && len(choices) == 1 {
		return choices[0], nil
	}
	for _, m := range choices {
		if m.Name == model {
			return m, nil
		}
	}
	return lock.Model{}, &ModelError{Engine: engine, Model: model, Choices: choices}
}

// archive is a pinned .tar.gz and where it is unpacked.
type archive struct {
	pin       lock.Artifact
	dir       string
	file      string // the download, gone once unpacked
	binary    string // must be in dir
	installed bool
}

// Run installs what o asks for and returns the config it wrote. Files that are
// already in place and match their pins are not downloaded again, and one that
// doesn't match stops it.
func Run(ctx context.Context, o Options) (config.Config, error) {
	var none config.Config
	if o.Out == nil {
		o.Out = io.Discard
	}
	model, err := CheckChoice(o.Engine, o.Model, o.Models)
	if err != nil {
		return none, err
	}
	if err := checkTarget(o.Engine, o.Target); err != nil {
		return none, err
	}
	dataDir, err := filepath.Abs(o.DataDir)
	if err != nil {
		return none, err
	}
	engine, ffmpeg, err := archives(o, dataDir)
	if err != nil {
		return none, err
	}
	models := []lock.Model{model}
	if o.Engine == "whisper" {
		i := slices.IndexFunc(o.Models, func(m lock.Model) bool { return m.Engine == "vad" })
		if i < 0 {
			return none, errors.New("no pinned VAD model")
		}
		models = append(models, o.Models[i])
	}
	// Whatever can fail without the network fails before it is used.
	c, err := loadConfig(o.ConfigPath, o.Engine)
	if err != nil {
		return none, err
	}
	for _, a := range []*archive{&engine, &ffmpeg} {
		if err := a.check(); err != nil {
			return none, err
		}
	}

	for _, a := range []*archive{&engine, &ffmpeg} {
		if err := a.install(ctx, o.Out); err != nil {
			return none, err
		}
	}
	paths := make([]string, len(models))
	for i, m := range models {
		paths[i] = filepath.Join(dataDir, "models", m.File)
		label := fmt.Sprintf("%s (%s)", m.Name, size(m.Size))
		if err := download(ctx, m.URL, m.SHA256, paths[i], label, o.Out); err != nil {
			return none, err
		}
	}
	// Unpacking and checking an installed dir don't watch ctx.
	if err := ctx.Err(); err != nil {
		return none, err
	}

	c.Target = o.Target
	c.Version = engine.pin.Version
	c.EngineDir = engine.dir
	c.EngineBin = engine.binary
	c.FFmpegDir = ffmpeg.dir
	c.ModelName = model.Name
	c.Model = paths[0]
	c.VADModel = ""
	if len(paths) > 1 {
		c.VADModel = paths[1]
	}
	if err := config.Save(o.ConfigPath, c); err != nil {
		return none, err
	}
	fmt.Fprintf(o.Out, "installed %s %s with model %s, config in %s\n", o.Engine, c.Version, c.ModelName, o.ConfigPath)
	return c, nil
}

func checkTarget(engine, target string) error {
	if !slices.Contains(platform.Targets, target) {
		return usageError(fmt.Sprintf("unknown target %q, the targets are %s", target, strings.Join(platform.Targets, ", ")))
	}
	if engine == "parakeet" && !strings.HasPrefix(target, "linux-") {
		return errors.New("parakeet runs only on Linux for now: parakeet-server publishes no macOS or " +
			"Windows builds, see https://github.com/bithyte/parakeet-server/issues/3")
	}
	return nil
}

// archives finds the engine and ffmpeg pins for o.
func archives(o Options, dataDir string) (engine, ffmpeg archive, err error) {
	if len(o.Engines) == 0 {
		return engine, ffmpeg, errors.New("this is a development build with no pinned engines, " +
			"build them and pass --engines-lock FILE")
	}
	find := func(name, target string) (lock.Artifact, error) {
		for _, a := range o.Engines {
			if a.Name == name && a.Target == target {
				return a, nil
			}
		}
		return lock.Artifact{}, fmt.Errorf("no pinned %s for %s, pass --engines-lock FILE to use your own build", name, target)
	}
	exe := ""
	if strings.HasPrefix(o.Target, "windows-") {
		exe = ".exe"
	}
	// The dir carries the start of the archive's hash, so that a rebuild of the
	// same version isn't taken for installed.
	at := func(pin lock.Artifact, kind, stem, binary string) archive {
		name := stem + "-" + pin.Version + "-" + pin.SHA256[:8]
		dir := filepath.Join(dataDir, kind, name)
		if kind == "ffmpeg" {
			name = "ffmpeg-" + name
		}
		return archive{
			pin:    pin,
			dir:    dir,
			file:   filepath.Join(dataDir, "downloads", name+".tar.gz"),
			binary: filepath.Join(dir, binary+exe),
		}
	}

	pin, err := find(o.Engine, o.Target)
	if err != nil {
		return engine, ffmpeg, err
	}
	engine = at(pin, "engines", o.Engine+"-"+o.Target, o.Engine+"-server")
	osArch := platform.OSArch(o.Target)
	if pin, err = find("ffmpeg", osArch); err != nil {
		return engine, ffmpeg, err
	}
	return engine, at(pin, "ffmpeg", osArch, "ffmpeg"), nil
}

// KeptTarget returns the target in the engine's config at path, or "" if it has
// none or there's no config yet.
func KeptTarget(path, engine string) (string, error) {
	c, err := loadConfig(path, engine)
	return c.Target, err
}

// loadConfig returns the settings to keep: those of the file at path, or the
// defaults if there is none.
func loadConfig(path, engine string) (config.Config, error) {
	c, err := config.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return config.Default(engine), nil
	case err != nil:
		return config.Config{}, err
	case c.Engine != engine:
		return config.Config{}, fmt.Errorf("%s is the config of %s, not %s", path, c.Engine, engine)
	}
	return c, nil
}

// check sees whether a is installed. A dir that fails verification is an error.
func (a *archive) check() error {
	switch _, err := os.Lstat(a.dir); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	}
	err := fetch.Verify(a.dir)
	if err == nil {
		_, err = os.Stat(a.binary)
	}
	if err != nil {
		return fmt.Errorf("%w; remove %s and run install again", err, a.dir)
	}
	a.installed = true
	return nil
}

func (a *archive) install(ctx context.Context, out io.Writer) error {
	if !a.installed {
		if err := download(ctx, a.pin.URL, a.pin.SHA256, a.file, filepath.Base(a.file), out); err != nil {
			return err
		}
		if err := fetch.Unpack(a.file, a.dir); err != nil {
			return err
		}
		if _, err := os.Stat(a.binary); err != nil {
			return fmt.Errorf("%s has no %s: %w", a.pin.URL, filepath.Base(a.binary), err)
		}
	}
	// Also one that an interrupted run left behind.
	if err := os.Remove(a.file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// download is fetch.File, announced if there's something to get.
func download(ctx context.Context, url, sha256, dest, label string, out io.Writer) error {
	if _, err := os.Stat(dest); errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(out, "downloading", label)
	}
	err := fetch.File(ctx, url, sha256, dest, out)
	var mismatch *fetch.MismatchError
	if errors.As(err, &mismatch) {
		// Bad downloaded bytes never get to dest, so only an old file is there.
		if _, serr := os.Stat(dest); serr == nil {
			return fmt.Errorf("%w; remove it and run install again", err)
		}
	}
	return err
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d KiB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}
