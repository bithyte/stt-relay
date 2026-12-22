package engine

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/bithyte/stt-relay/internal/transcript"
)

// splitGap is the pause in seconds between two words that splits a segment.
// With VAD a segment can span a silence that was cut out, and its subtitle
// would stay on screen through it.
const splitGap = 2.0

// longToken is more seconds than any token is spoken for. In recordings all
// took 1.1 s at most, but for the ones with a silence inside. A music note can
// last.
const longToken = 3.0

// shortPiece is the seconds that words before a pause can take at most to be
// taken for the start of what's said after it.
const shortPiece = 0.3

// minCue is the seconds that a segment is shown for if the engine's times leave
// it none.
const minCue = 0.5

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
	t := transcript.Transcript{Task: reply.Task, Duration: reply.Duration, Segments: []transcript.Segment{}}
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
		s := &t.Segments[i]
		s.ID = i
		if s.End <= s.Start {
			s.End = s.Start + minCue
			if i+1 < len(t.Segments) {
				s.End = max(s.Start, min(s.End, t.Segments[i+1].Start))
			}
		}
	}
	return t, nil
}

// isPause reports whether splitGap lies between two times. They are hundredths,
// so the difference may be off by a rounding error.
func isPause(from, to float64) bool { return to-from > splitGap-0.001 }

// splitSegment returns s cut where splitGap or more passes between two words,
// with times taken from the words, and the words. If s has no usable words, or
// they aren't all of its text, or that is only punctuation, it stays whole and
// keeps its own times.
func splitSegment(s whisperSegment) ([]transcript.Segment, []transcript.Word) {
	words := joinTokens(s.Words)
	var all strings.Builder
	for _, w := range words {
		all.WriteString(w.Word)
	}
	complete := strings.TrimSpace(all.String()) == strings.TrimSpace(s.Text)
	words = slices.DeleteFunc(words, func(w transcript.Word) bool { return strings.TrimSpace(w.Word) == "" })

	var segs []transcript.Segment
	if complete && !isPunct(s.Text) {
		moveShortPieces(words)
		for i, w := range words {
			if i == 0 || isPause(words[i-1].End, w.Start) {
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

// moveShortPieces moves the words between two pauses, or before the first one,
// behind the later pause if they take no longer than shortPiece and don't end a
// sentence. The engine often puts the first words after a silence before it,
// where they'd flash by as a segment of their own.
func moveShortPieces(words []transcript.Word) {
	first := 0 // word of the piece that ends before i
	for i := 1; i < len(words); i++ {
		if !isPause(words[i-1].End, words[i].Start) {
			continue
		}
		if words[i-1].End-words[first].Start > shortPiece+0.001 || endsSentence(words[i-1].Word) {
			first = i
			continue
		}
		for j := first; j < i; j++ { // they are part of the next piece now
			words[j].Start, words[j].End = words[i].Start, words[i].Start
		}
	}
}

// endsSentence reports whether s ends in a mark that ends a sentence, or in
// closing quotes and brackets behind one.
func endsSentence(s string) bool {
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.In(r, unicode.Pe, unicode.Pf, unicode.Pi) || r == '"' || r == '\''
	})
	r, _ := utf8.DecodeLastRuneInString(s)
	return strings.ContainsRune(".!?…。！？", r)
}

// joinTokens makes words of a segment's tokens. A word starts at a leading
// space, which it keeps, and at the first token. In a script without spaces it
// also starts after a pause.
//
// With VAD the engine hears no silences, and its times are a few tenths of a
// second off. So a token can end up on both sides of a pause, stretched over
// all of it. No word is to last that long: movePaused puts it on one side.
// Punctuation and blanks can be anywhere in a pause, and don't carry a word's
// end or start over it.
//
// It returns nil if any token has no times.
func joinTokens(tokens []whisperToken) []transcript.Word {
	var words []transcript.Word
	pauses := map[int]pause{} // by the index of the word they are in
	lastText := len(tokens) - 1
	for lastText > 0 && isPunct(tokens[lastText].Word) {
		lastText--
	}
	for i, t := range tokens {
		if t.Start == nil || t.End == nil || *t.Start < 0 || *t.End < 0 {
			return nil
		}
		start, end := *t.Start, *t.End
		if i == 0 || strings.HasPrefix(t.Word, " ") || resumesUnspaced(words[len(words)-1], t.Word, start) {
			words = append(words, transcript.Word{Start: start, End: start})
		}
		n := len(words) - 1
		stretched := end-start >= longToken && strings.ContainsFunc(t.Word, isSpoken)
		w := &words[n]
		switch {
		case isPunct(t.Word):
			if !isPause(w.End, end) {
				w.End = end
			}
		case stretched && strings.ContainsFunc(t.Word, isUnspaced):
			// Without spaces the word can be all that was said, so only the
			// token is moved, to the side where movePaused would put a word.
			if i == lastText && (n > 0 || !isPunct(w.Word)) {
				w.End = start
				break
			}
			if !isPunct(w.Word) {
				words = append(words, transcript.Word{})
				w = &words[n+1]
			}
			w.Start, w.End = end, end
		default:
			if isPause(w.End, start) {
				if isPunct(w.Word) {
					w.Start = start
				} else {
					pauses[n] = pauses[n].join(w.End, start)
				}
			}
			if stretched {
				pauses[n] = pauses[n].join(start, end)
			}
			w.End = end
		}
		w.Word += t.Word
	}
	movePaused(words, pauses)
	for i := range words { // the times of tokens can overlap a bit
		words[i].End = max(words[i].Start, words[i].End)
	}
	return words
}

// pause is a silence inside a word, from the end of what's before it to the
// start of what's after it.
type pause struct{ from, to float64 }

// join returns p extended to a later pause in the same word.
func (p pause) join(from, to float64) pause {
	if p != (pause{}) {
		from = p.from
	}
	return pause{from, to}
}

// movePaused puts each word that has a pause inside on one side of it. The
// times don't tell which. In recordings it was nearly always the first words
// after the silence that started too early, so that's where the word goes,
// unless it's the last of several.
func movePaused(words []transcript.Word, pauses map[int]pause) {
	last := len(words) - 1
	for last > 0 && isPunct(words[last].Word) {
		last--
	}
	for i, p := range pauses {
		if i == last && i > 0 {
			words[i].End = p.from
		} else {
			words[i].Start = p.to
		}
	}
}

// resumesUnspaced reports whether token, at start, comes after a pause in w,
// with both in a script that has no spaces between words.
func resumesUnspaced(w transcript.Word, token string, start float64) bool {
	return isPause(w.End, start) && strings.ContainsFunc(w.Word, isUnspaced) && strings.ContainsFunc(token, isUnspaced)
}

func isSpoken(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func isUnspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// isPunct reports whether s has nothing but punctuation and spaces. Symbols
// such as a music note count as text.
func isPunct(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPunct(r) && !unicode.IsSpace(r) })
}
