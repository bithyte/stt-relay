package lock

import (
	"path"
	"reflect"
	"strings"
	"testing"
)

var sum = strings.Repeat("ab", 32)

func TestParseEngines(t *testing.T) {
	in := "# header\n\nwhisper linux-x64-cpu v1.9.6 https://example.com/w.tar.gz " + sum + " # trailing\n" +
		"\tffmpeg  linux-x64  8.0 file:///tmp/f.tar.gz " + sum + "\n"
	got, err := ParseEngines(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []Artifact{
		{Name: "whisper", Target: "linux-x64-cpu", Version: "v1.9.6", URL: "https://example.com/w.tar.gz", SHA256: sum},
		{Name: "ffmpeg", Target: "linux-x64", Version: "8.0", URL: "file:///tmp/f.tar.gz", SHA256: sum},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseRejectsBadLines(t *testing.T) {
	engines := func(s string) error { _, err := ParseEngines(strings.NewReader(s)); return err }
	models := func(s string) error { _, err := ParseModels(strings.NewReader(s)); return err }
	engine := func(url, sha string) string { return "whisper linux-x64-cpu v1 " + url + " " + sha }
	model := func(url, sha, size string) string {
		return "whisper tiny " + url + " " + sha + " " + size + " tiny.bin"
	}
	const url = "https://example.com/a"

	tests := []struct {
		name  string
		parse func(string) error
		line  string
	}{
		{"engine too few fields", engines, "whisper linux-x64-cpu v1 " + url},
		{"engine too many fields", engines, engine(url, sum) + " extra"},
		{"engine short sha", engines, engine(url, sum[:63])},
		{"engine long sha", engines, engine(url, sum+"a")},
		{"engine uppercase sha", engines, engine(url, strings.ToUpper(sum))},
		{"engine non-hex sha", engines, engine(url, "g"+sum[1:])},
		{"engine http url", engines, engine("http://example.com/a", sum)},
		{"engine bare path", engines, engine("/tmp/a", sum)},
		{"model too few fields", models, "whisper tiny " + url + " " + sum + " 1"},
		{"model bad sha", models, model(url, "abc", "1")},
		{"model bad url", models, model("ftp://example.com/a", sum, "1")},
		{"model bad size", models, model(url, sum, "big")},
		{"model zero size", models, model(url, sum, "0")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.parse("# comment\n\n" + tt.line + "\n")
			if err == nil {
				t.Fatalf("accepted %q", tt.line)
			}
			if !strings.Contains(err.Error(), "line 3:") {
				t.Errorf("error %q does not name line 3", err)
			}
		})
	}
}

func TestEmbeddedEngines(t *testing.T) {
	Engines() // panics on a bad committed file
}

func TestEmbeddedModels(t *testing.T) {
	var got []string
	for _, m := range Models() {
		got = append(got, m.Engine+"/"+m.Name)
		if m.File != path.Base(m.URL) {
			t.Errorf("%s: file %q, want last element of %s", m.Name, m.File, m.URL)
		}
	}
	want := []string{
		"whisper/large-v3",
		"whisper/large-v3-turbo",
		"whisper/large-v3-turbo-q5_0",
		"vad/silero-v6.2.0",
		"parakeet/tdt-0.6b-v3-q8_0",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
