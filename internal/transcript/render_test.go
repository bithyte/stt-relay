package transcript

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func sample() Transcript {
	return Transcript{
		Task:     "transcribe",
		Language: "ro",
		Duration: 3605.00049,
		Text:     "Și țara mea. a --> b & <c> Gata.",
		Segments: []Segment{
			{ID: 0, Start: 0, End: 2.4996, Text: " Și țara mea. "},
			{ID: 1, Start: 2.5, End: 3, Text: "  "},
			{ID: 2, Start: 61.042, End: 63.5, Text: "a --> b & <c>"},
			{ID: 3, Start: 3601.5, End: 3605, Text: "Gata."},
		},
		Words: []Word{
			{Word: "Și", Start: 0.0004, End: 0.4},
			{Word: "țara", Start: 0.4, End: 1.2345678},
		},
		Engine:   "whisper",
		Model:    "large-v3",
		Warnings: []string{"suspected loop: example"},
	}
}

func TestRender(t *testing.T) {
	const jsonType = "application/json; charset=utf-8"
	for _, c := range []struct {
		golden, format string
		words          bool
		contentType    string
	}{
		{"json", "json", false, jsonType},
		{"text", "text", false, "text/plain; charset=utf-8"},
		{"verbose_json", "verbose_json", false, jsonType},
		{"verbose_json_words", "verbose_json", true, jsonType},
		{"srt", "srt", false, "text/plain; charset=utf-8"},
		{"vtt", "vtt", false, "text/vtt; charset=utf-8"},
	} {
		t.Run(c.golden, func(t *testing.T) {
			in := sample()
			body, contentType, err := Render(in, c.format, c.words)
			if err != nil {
				t.Fatal(err)
			}
			if contentType != c.contentType {
				t.Errorf("content type %q, want %q", contentType, c.contentType)
			}
			if !reflect.DeepEqual(in, sample()) {
				t.Errorf("Render modified its input: %+v", in)
			}
			path := filepath.Join("testdata", c.golden+".golden")
			if *update {
				if err := os.WriteFile(path, body, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(body, want) {
				t.Errorf("got:\n%s\nwant:\n%s", body, want)
			}
		})
	}
}

func TestRenderNoSegments(t *testing.T) {
	body, _, err := Render(Transcript{}, "verbose_json", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"segments":[]`) {
		t.Errorf("segments not an empty array: %s", body)
	}
}

func TestRenderArrowNeverSurvives(t *testing.T) {
	in := Transcript{Segments: []Segment{{End: 1, Text: "x ---> y"}}}
	body, _, err := Render(in, "srt", false)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(body), "-->"); n != 1 {
		t.Errorf("%d arrows, want only the timing one:\n%s", n, body)
	}
}

func TestFormats(t *testing.T) {
	for _, f := range []string{"json", "text", "verbose_json", "srt", "vtt"} {
		if !ValidFormat(f) {
			t.Errorf("ValidFormat(%q) = false", f)
		}
	}
	for _, f := range []string{"", "txt", "JSON"} {
		if ValidFormat(f) {
			t.Errorf("ValidFormat(%q) = true", f)
		}
		if _, _, err := Render(sample(), f, false); err == nil {
			t.Errorf("Render(%q): no error", f)
		}
	}
}

func TestRenderCueLineBreaks(t *testing.T) {
	const text = "\n unu \n\n doi\r\n\r\ntrei\rpatru  cinci\n"
	in := Transcript{Text: text, Segments: []Segment{{End: 1, Text: text}, {Start: 1, End: 2, Text: "\r\n\n"}}}
	for format, want := range map[string]string{
		"srt": "1\n00:00:00,000 --> 00:00:01,000\nunu doi trei patru  cinci\n\n",
		"vtt": "WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nunu doi trei patru  cinci\n\n",
	} {
		body, _, err := Render(in, format, false)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != want {
			t.Errorf("%s: got %q, want %q", format, body, want)
		}
	}
	body, _, err := Render(in, "text", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != text+"\n" {
		t.Errorf("text changed: %q", body)
	}
}

func TestParse(t *testing.T) {
	got, err := Parse([]byte(`{"text":" a b","duration":3,"segments":[{"id":7,"start":0,"end":1,"text":" a"},{"start":1,"end":2,"text":" b"}]}`))
	want := Transcript{Text: " a b", Duration: 3, Segments: []Segment{{ID: 0, Start: 0, End: 1, Text: "a"}, {ID: 1, Start: 1, End: 2, Text: "b"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := Parse([]byte(`{"text":"","segments":[]}`)); err != nil {
		t.Errorf("no speech: %v", err)
	}
	for _, other := range []string{``, `x`, `[]`, `{"name":"x"}`, `{"segments":{}}`} {
		if _, err := Parse([]byte(other)); err == nil {
			t.Errorf("%s is taken for a transcript", other)
		}
	}
}
