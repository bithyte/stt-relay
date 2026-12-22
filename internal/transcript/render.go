package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// ValidFormat reports whether f is a supported response format.
func ValidFormat(f string) bool {
	switch f {
	case "json", "text", "verbose_json", "srt", "vtt":
		return true
	}
	return false
}

// Render formats t as format and returns the body and its Content-Type.
// words adds the words array to verbose_json. t is not modified.
func Render(t Transcript, format string, words bool) (body []byte, contentType string, err error) {
	switch format {
	case "json":
		body, err = encodeJSON(struct {
			Text string `json:"text"`
		}{t.Text})
		return body, "application/json; charset=utf-8", err
	case "text":
		return []byte(t.Text + "\n"), "text/plain; charset=utf-8", nil
	case "verbose_json":
		body, err = encodeJSON(rounded(t, words))
		return body, "application/json; charset=utf-8", err
	case "srt":
		return cues(t.Segments, true), "text/plain; charset=utf-8", nil
	case "vtt":
		return append([]byte("WEBVTT\n\n"), cues(t.Segments, false)...), "text/vtt; charset=utf-8", nil
	}
	return nil, "", fmt.Errorf("unsupported response format %q", format)
}

// encodeJSON marshals v without HTML escaping and without the encoder's
// trailing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// rounded returns a copy of t with times rounded to milliseconds, segments
// never nil, and words only if asked for.
func rounded(t Transcript, words bool) Transcript {
	t.Duration = roundMS(t.Duration)
	segs := make([]Segment, len(t.Segments))
	for i, s := range t.Segments {
		s.Start, s.End = roundMS(s.Start), roundMS(s.End)
		segs[i] = s
	}
	t.Segments = segs
	var ws []Word
	if words {
		for _, w := range t.Words {
			w.Start, w.End = roundMS(w.Start), roundMS(w.End)
			ws = append(ws, w)
		}
	}
	t.Words = ws
	return t
}

func roundMS(x float64) float64 { return math.Round(x*1000) / 1000 }

// lineBreaks matches a run of whitespace that contains a line break.
var lineBreaks = regexp.MustCompile(`\s*[\r\n]\s*`)

// cues renders one cue per segment that has text. SRT cues are numbered from
// 1 and use a comma before the milliseconds; VTT cues have no number, use a
// dot and need markup characters escaped.
func cues(segs []Segment, srt bool) []byte {
	var sb strings.Builder
	n := 0
	for _, s := range segs {
		// A blank line inside a cue would split it.
		text := strings.TrimSpace(lineBreaks.ReplaceAllString(s.Text, " "))
		if text == "" {
			continue
		}
		// Repeated because "--->" still holds an arrow after one pass.
		for strings.Contains(text, "-->") {
			text = strings.ReplaceAll(text, "-->", "->")
		}
		if srt {
			n++
			fmt.Fprintf(&sb, "%d\n", n)
		} else {
			text = strings.ReplaceAll(text, "&", "&amp;")
			text = strings.ReplaceAll(text, "<", "&lt;")
		}
		fmt.Fprintf(&sb, "%s --> %s\n%s\n\n", timestamp(s.Start, srt), timestamp(s.End, srt), text)
	}
	return []byte(sb.String())
}

// timestamp formats seconds as HH:MM:SS,mmm (srt) or HH:MM:SS.mmm. Hours
// have at least two digits and may have more.
func timestamp(sec float64, srt bool) string {
	ms := max(int64(math.Round(sec*1000)), 0)
	sep := '.'
	if srt {
		sep = ','
	}
	return fmt.Sprintf("%02d:%02d:%02d%c%03d", ms/3600000, ms/60000%60, ms/1000%60, sep, ms%1000)
}
