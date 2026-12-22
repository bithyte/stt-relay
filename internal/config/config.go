// Package config reads and writes the config files, one per engine.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

var engines = []string{"whisper", "parakeet"}

// Config is what one engine needs to run and be served.
type Config struct {
	Engine      string  `json:"engine"`
	Target      string  `json:"target"`
	Version     string  `json:"version"`
	EngineDir   string  `json:"engine_dir"`
	EngineBin   string  `json:"engine_bin"`
	FFmpegDir   string  `json:"ffmpeg_dir"`
	ModelName   string  `json:"model_name"`
	Model       string  `json:"model"`
	VADModel    string  `json:"vad_model,omitempty"`
	Host        string  `json:"host"`
	Port        int     `json:"port"`
	Token       string  `json:"token,omitempty"`
	Threads     int     `json:"threads"`
	GPU         bool    `json:"gpu"`
	GPUDevice   int     `json:"gpu_device"`
	Language    string  `json:"language,omitempty"`
	MaxUploadMB int     `json:"max_upload_mb"`
	MaxQueue    int     `json:"max_queue"`
	Whisper     Whisper `json:"whisper"`
}

// Whisper holds the settings only whisper-server takes.
type Whisper struct {
	VAD        bool `json:"vad"`
	MaxContext int  `json:"max_context"`
	BeamSize   int  `json:"beam_size"`
}

// Default returns the settings an engine gets when its file doesn't say
// otherwise. The paths, filled in by install, are empty.
func Default(engine string) Config {
	port := 8765
	if engine == "parakeet" {
		port = 8766
	}
	return Config{
		Engine:      engine,
		Host:        "127.0.0.1",
		Port:        port,
		Threads:     min(8, runtime.NumCPU()),
		GPU:         true,
		MaxUploadMB: 4096,
		MaxQueue:    4,
		Whisper:     Whisper{VAD: true, MaxContext: 0, BeamSize: 5},
	}
}

// Load reads the config file at path. Keys it leaves out keep their defaults.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	c, err := parse(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func parse(data []byte) (Config, error) {
	// The defaults depend on the engine, so read that first. Unmarshal also
	// rejects anything that follows the object.
	var head struct {
		Engine string `json:"engine"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Config{}, err
	}
	if err := checkEngine(head.Engine); err != nil {
		return Config{}, err
	}
	c := Default(head.Engine)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, err
	}
	return c, c.validate()
}

func checkEngine(engine string) error {
	if !slices.Contains(engines, engine) {
		return fmt.Errorf("engine %q is not one of %s", engine, strings.Join(engines, ", "))
	}
	return nil
}

// validate checks what can be judged without touching the disk.
func (c Config) validate() error {
	// An empty host would listen on every interface.
	if c.Host == "" {
		return errors.New("host is empty")
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("port %d is not between 1 and 65535", c.Port)
	}
	for _, f := range []struct {
		name       string
		value, min int
	}{
		{"threads", c.Threads, 1},
		{"gpu_device", c.GPUDevice, 0},
		{"max_upload_mb", c.MaxUploadMB, 1},
		{"max_queue", c.MaxQueue, 0},
		{"whisper.max_context", c.Whisper.MaxContext, -1}, // -1 is no limit
		{"whisper.beam_size", c.Whisper.BeamSize, 1},
	} {
		if f.value < f.min {
			return fmt.Errorf("%s is %d, the minimum is %d", f.name, f.value, f.min)
		}
	}
	return nil
}

// Save writes c to path through a temp file, so a reader never sees half a
// config. The mode is 0600 because the file may hold a token.
func Save(path string, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*") // created 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	_, err = tmp.Write(append(data, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	// Windows won't rename an open file.
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Path is where the engine's config file lives under dir.
func Path(dir, engine string) string {
	return filepath.Join(dir, engine+".json")
}

// UsageError is a wrong or missing choice of engine or config file. It is returned as a value, not a pointer.
type UsageError struct{ Msg string }

func (e UsageError) Error() string { return e.Msg }

// Pick returns the config file to use: the engine's if one is named, else
// that of the only engine installed under dir. A named engine's file may not
// exist. A choice that can't be followed is a UsageError.
func Pick(dir, engine string) (string, error) {
	if engine != "" {
		if err := checkEngine(engine); err != nil {
			return "", UsageError{err.Error()}
		}
		return Path(dir, engine), nil
	}
	var found []string
	for _, e := range engines {
		switch _, err := os.Stat(Path(dir, e)); {
		case err == nil:
			found = append(found, e)
		case !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
	}
	switch len(found) {
	case 0:
		return "", errors.New("no engine is installed, run `stt-relay install --engine NAME`")
	case 1:
		return Path(dir, found[0]), nil
	}
	return "", UsageError{fmt.Sprintf("more than one engine is installed (%s), choose one with --engine", strings.Join(found, ", "))}
}
