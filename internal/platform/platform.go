// Package platform picks the engine build for a machine and says where
// stt-relay keeps its files.
package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const appName = "stt-relay"

// Targets are the builds there are.
var Targets = []string{"linux-x64-vulkan", "linux-x64-cpu", "darwin-arm64-metal", "windows-x64-cuda12"}

// Probe is what Detect looks at. Host fills it in for this machine.
type Probe struct {
	GOOS   string
	GOARCH string
	Glob   func(pattern string) []string
	Exists func(path string) bool
}

// Host probes the running machine.
func Host() Probe {
	return Probe{
		GOOS:   runtime.GOOS,
		GOARCH: runtime.GOARCH,
		Glob: func(pattern string) []string {
			m, _ := filepath.Glob(pattern) // only fails on a bad pattern
			return m
		},
		Exists: func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		},
	}
}

// Detect returns the target to install on the probed machine.
func Detect(p Probe) (string, error) {
	switch p.GOOS + "/" + p.GOARCH {
	case "linux/amd64":
		if hasVulkan(p) {
			return "linux-x64-vulkan", nil
		}
		return "linux-x64-cpu", nil
	case "darwin/arm64":
		return "darwin-arm64-metal", nil
	case "windows/amd64":
		if p.Exists(`C:\Windows\System32\nvcuda.dll`) {
			return "windows-x64-cuda12", nil
		}
		return "", errors.New("no NVIDIA driver found, and the only Windows build needs CUDA; " +
			"use --target windows-x64-cuda12 if this machine has an NVIDIA card")
	}
	return "", fmt.Errorf("unsupported platform %s/%s", p.GOOS, p.GOARCH)
}

// hasVulkan wants a GPU device, a driver (ICD) and the loader. Paths are
// written with slashes so tests can fake them on any OS.
func hasVulkan(p Probe) bool {
	device := len(p.Glob("/dev/dri/renderD*")) > 0 || p.Exists("/dev/nvidia0")
	icd := len(p.Glob("/usr/share/vulkan/icd.d/*.json")) > 0 || len(p.Glob("/etc/vulkan/icd.d/*.json")) > 0
	loader := p.Exists("/usr/lib/x86_64-linux-gnu/libvulkan.so.1") ||
		p.Exists("/usr/lib64/libvulkan.so.1") ||
		p.Exists("/usr/lib/libvulkan.so.1")
	return device && icd && loader
}

// OSArch drops the backend from a target: linux-x64-vulkan gives linux-x64.
func OSArch(target string) string {
	os, rest, _ := strings.Cut(target, "-")
	arch, _, _ := strings.Cut(rest, "-")
	return os + "-" + arch
}

// DataDir is where engines, ffmpeg and models are installed.
func DataDir() (string, error) {
	return dataDir(runtime.GOOS, os.Getenv, os.UserHomeDir)
}

func dataDir(goos string, getenv func(string) string, home func() (string, error)) (string, error) {
	var base string
	var under []string // path below the home directory
	switch goos {
	case "windows":
		if base = getenv("LOCALAPPDATA"); base == "" {
			return "", errors.New("%LOCALAPPDATA% is not set")
		}
	case "darwin":
		under = []string{"Library", "Application Support"}
	default:
		// The XDG spec says to ignore relative paths.
		if base = getenv("XDG_DATA_HOME"); !filepath.IsAbs(base) {
			base = ""
			under = []string{".local", "share"}
		}
	}
	if base == "" {
		h, err := home()
		if err != nil {
			return "", err
		}
		base = filepath.Join(append([]string{h}, under...)...)
	}
	return filepath.Join(base, appName), nil
}

// ConfigDir is where the config files live.
func ConfigDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, appName), nil
}
