package platform

import (
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// probe fakes a machine holding exactly the given files.
func probe(goos, goarch string, files ...string) Probe {
	return Probe{
		GOOS:   goos,
		GOARCH: goarch,
		Glob: func(pattern string) []string {
			var out []string
			for _, f := range files {
				if ok, _ := path.Match(pattern, f); ok {
					out = append(out, f)
				}
			}
			return out
		},
		Exists: func(name string) bool { return slices.Contains(files, name) },
	}
}

func TestDetect(t *testing.T) {
	const (
		render = "/dev/dri/renderD128"
		nvidia = "/dev/nvidia0"
		icd    = "/usr/share/vulkan/icd.d/intel_icd.x86_64.json"
		etcICD = "/etc/vulkan/icd.d/nvidia_icd.json"
		lib    = "/usr/lib/x86_64-linux-gnu/libvulkan.so.1"
		nvcuda = `C:\Windows\System32\nvcuda.dll`
	)
	tests := []struct {
		name         string
		goos, goarch string
		files        []string
		want         string
		wantErr      []string
	}{
		{"linux vulkan", "linux", "amd64", []string{render, icd, lib}, "linux-x64-vulkan", nil},
		{"linux second render node", "linux", "amd64", []string{"/dev/dri/renderD129", icd, "/usr/lib64/libvulkan.so.1"}, "linux-x64-vulkan", nil},
		{"linux nvidia device", "linux", "amd64", []string{nvidia, etcICD, "/usr/lib/libvulkan.so.1"}, "linux-x64-vulkan", nil},
		{"linux no device", "linux", "amd64", []string{icd, lib}, "linux-x64-cpu", nil},
		{"linux no icd", "linux", "amd64", []string{render, lib}, "linux-x64-cpu", nil},
		{"linux no libvulkan", "linux", "amd64", []string{render, icd}, "linux-x64-cpu", nil},
		{"linux bare", "linux", "amd64", nil, "linux-x64-cpu", nil},
		{"mac", "darwin", "arm64", nil, "darwin-arm64-metal", nil},
		{"windows nvidia", "windows", "amd64", []string{nvcuda}, "windows-x64-cuda12", nil},
		{"windows bare", "windows", "amd64", nil, "", []string{"NVIDIA", "--target"}},
		{"intel mac", "darwin", "amd64", nil, "", []string{"unsupported platform"}},
		{"linux arm", "linux", "arm64", []string{render, icd, lib}, "", []string{"unsupported platform"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Detect(probe(tt.goos, tt.goarch, tt.files...))
			if got != tt.want {
				t.Errorf("target %q, want %q", got, tt.want)
			}
			if tt.wantErr == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("no error")
			}
			for _, s := range tt.wantErr {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error %q lacks %q", err, s)
				}
			}
		})
	}
}

func TestOSArch(t *testing.T) {
	for target, want := range map[string]string{
		"linux-x64-vulkan":   "linux-x64",
		"linux-x64-cpu":      "linux-x64",
		"darwin-arm64-metal": "darwin-arm64",
		"windows-x64-cuda12": "windows-x64",
	} {
		if got := OSArch(target); got != want {
			t.Errorf("OSArch(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestDataDir(t *testing.T) {
	home := func() (string, error) { return "/home/u", nil }
	noHome := func() (string, error) { return "", errors.New("no home") }
	xdg := filepath.Join(t.TempDir(), "xdg") // absolute on every OS
	tests := []struct {
		name string
		goos string
		env  map[string]string
		home func() (string, error)
		want string // "" means an error
	}{
		{"linux default", "linux", nil, home, filepath.Join("/home/u", ".local", "share", "stt-relay")},
		{"linux xdg", "linux", map[string]string{"XDG_DATA_HOME": xdg}, noHome, filepath.Join(xdg, "stt-relay")},
		{"linux relative xdg ignored", "linux", map[string]string{"XDG_DATA_HOME": "rel"}, home, filepath.Join("/home/u", ".local", "share", "stt-relay")},
		{"linux no home", "linux", nil, noHome, ""},
		{"mac", "darwin", nil, home, filepath.Join("/home/u", "Library", "Application Support", "stt-relay")},
		{"windows", "windows", map[string]string{"LOCALAPPDATA": "local"}, noHome, filepath.Join("local", "stt-relay")},
		{"windows unset", "windows", nil, home, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := dataDir(tt.goos, func(k string) string { return tt.env[k] }, tt.home)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Errorf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
