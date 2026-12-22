// Package transcript is the one result shape both engines are turned into,
// with its output formats and sanity checks.
package transcript

import (
	"encoding/json"
	"errors"
	"strings"
)

// Word is one word and its times in seconds.
type Word struct {
	Word  string  `json:"word"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
}

// Segment is a stretch of text and its times in seconds.
type Segment struct {
	ID    int     `json:"id"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// Transcript is one transcribed file. Its JSON form is verbose_json.
type Transcript struct {
	Task     string    `json:"task"`
	Language string    `json:"language"`
	Duration float64   `json:"duration"`
	Text     string    `json:"text"`
	Segments []Segment `json:"segments"`
	Words    []Word    `json:"words,omitempty"`
	Engine   string    `json:"engine,omitempty"`
	Model    string    `json:"model,omitempty"`
	Warnings []string  `json:"warnings,omitempty"`
}

// Parse reads a verbose_json document, whoever wrote it. Segments are numbered
// from 0 and lose the space that many start with. JSON of another kind, which
// has no segments, is an error.
func Parse(data []byte) (Transcript, error) {
	var t Transcript
	if err := json.Unmarshal(data, &t); err != nil {
		return t, err
	}
	if t.Segments == nil {
		return t, errors.New("it has no segments")
	}
	for i := range t.Segments {
		t.Segments[i].ID = i
		t.Segments[i].Text = strings.TrimSpace(t.Segments[i].Text)
	}
	return t, nil
}
