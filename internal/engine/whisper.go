package engine

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/bithyte/stt-relay/internal/transcript"
)

// splitGap is the silence in seconds between two words that splits a segment.
// With VAD a segment can span a silence that was cut out, and its subtitle
// would stay on screen through it.
const splitGap = 2.0

// whisperReply is what whisper-server v1.9.6 sends as verbose_json, without
// the fields that aren't used.
type whisperReply struct {
	Task     string           `json:"task"`
	Language string           `json:"language"` // full name; detected if we sent auto
	Duration float64          `json:"duration"`
	Segments []whisperSegment `json:"segments"`
}

type whisperSegment struct {
	Start float64        `json:"start"`
	End   float64        `json:"end"`
	Text  string         `json:"text"`
	Words []whisperToken `json:"words"`
}

// whisperToken is an entry of words, which is a token and not a word: " com",
// "ponent", ",". The times are missing or negative if they aren't known.
type whisperToken struct {
	Word  string   `json:"word"`
	Start *float64 `json:"start"`
	End   *float64 `json:"end"`
}

// parseWhisper translates a reply to a request for the given language code.
func parseWhisper(body []byte, language string) (transcript.Transcript, error) {
	var reply whisperReply
	if err := json.Unmarshal(body, &reply); err != nil {
		return transcript.Transcript{}, err
	}
	if reply.Segments == nil {
		return transcript.Transcript{}, errors.New("it has no segments")
	}
	t := transcript.Transcript{Task: reply.Task, Duration: reply.Duration}
	t.Language, _ = languageCode(reply.Language)
	if len(reply.Segments) == 0 {
		// If VAD finds no speech, the language is left over from the request
		// before, or English.
		t.Language = language
		if language == "auto" {
			t.Language = "unknown" // what parakeet-server says
		}
	}
	// The reply's own text has a line break after each segment. A segment that
	// continues the last one without a space has none at its start.
	var text strings.Builder
	for _, s := range reply.Segments {
		text.WriteString(s.Text)
		segs, words := splitSegment(s)
		t.Segments = append(t.Segments, segs...)
		t.Words = append(t.Words, words...)
	}
	t.Text = strings.TrimSpace(text.String())
	for i := range t.Segments {
		t.Segments[i].ID = i
	}
	return t, nil
}

// splitSegment returns s cut where splitGap or more passes between two words,
// with times taken from the words, and the words. If s has no usable words, or
// they aren't all of its text, it stays whole and keeps its own times.
func splitSegment(s whisperSegment) ([]transcript.Segment, []transcript.Word) {
	words := joinTokens(s.Words)
	var all strings.Builder
	for _, w := range words {
		all.WriteString(w.Word)
	}
	complete := strings.TrimSpace(all.String()) == strings.TrimSpace(s.Text)
	words = slices.DeleteFunc(words, func(w transcript.Word) bool { return strings.TrimSpace(w.Word) == "" })

	var segs []transcript.Segment
	if complete && len(words) > 0 {
		for i, w := range words {
			// The times are hundredths, so a gap may be off by a rounding error.
			if i == 0 || w.Start-words[i-1].End > splitGap-0.001 {
				segs = append(segs, transcript.Segment{Start: w.Start})
			}
			last := &segs[len(segs)-1]
			last.Text += w.Word
			last.End = max(last.Start, w.End)
		}
	} else {
		segs = []transcript.Segment{{Start: s.Start, End: s.End, Text: s.Text}}
	}
	for i := range segs {
		segs[i].Text = strings.TrimSpace(segs[i].Text)
	}
	for i := range words {
		words[i].Word = strings.TrimSpace(words[i].Word)
	}
	return segs, words
}

// joinTokens makes words of a segment's tokens. A word starts at a leading
// space, which it keeps, and at the first token. It returns nil if any token
// has no times.
func joinTokens(tokens []whisperToken) []transcript.Word {
	var words []transcript.Word
	for i, t := range tokens {
		if t.Start == nil || t.End == nil || *t.Start < 0 || *t.End < 0 {
			return nil
		}
		if i == 0 || strings.HasPrefix(t.Word, " ") {
			words = append(words, transcript.Word{Word: t.Word, Start: *t.Start, End: *t.End})
			continue
		}
		last := &words[len(words)-1]
		last.Word += t.Word
		last.End = *t.End
	}
	return words
}
