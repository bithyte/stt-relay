package engine

import (
	"testing"

	"github.com/bithyte/stt-relay/internal/transcript"
)

func TestWhisperWords(t *testing.T) {
	got := whisper(t, whisperSegment{Start: 1, End: 4, Text: " componentă importantă,", Words: []whisperToken{
		tok(" component", 1.2, 1.7), tok("ă", 1.7, 1.8), tok(" important", 2, 2.5), tok("ă", 2.5, 2.6), tok(",", 2.6, 2.9),
	}})
	wantWords(t, got.Words, []transcript.Word{
		{Word: "componentă", Start: 1.2, End: 1.8},
		{Word: "importantă,", Start: 2, End: 2.9},
	})
	wantSegments(t, got.Segments, []transcript.Segment{{ID: 0, Start: 1.2, End: 2.9, Text: "componentă importantă,"}})
}

// The first token of a segment starts a word without a leading space too.
func TestWhisperWordsAcrossSegments(t *testing.T) {
	got := whisper(t,
		whisperSegment{Start: 0, End: 1, Text: " unu", Words: []whisperToken{tok(" unu", 0, 1)}},
		whisperSegment{Start: 1, End: 2, Text: "doi", Words: []whisperToken{tok("doi", 1, 2)}})
	wantWords(t, got.Words, []transcript.Word{{Word: "unu", Start: 0, End: 1}, {Word: "doi", Start: 1, End: 2}})
}

func TestWhisperSplitsAtGaps(t *testing.T) {
	got := transcribe(t, fakeProcess(t, "whisper", answer(t, 200, fixture(t, "whisper_gap.json"))))
	wantSegments(t, got.Segments, []transcript.Segment{
		{ID: 0, Start: 0.32, End: 1.5, Text: "Bună ziua."},
		{ID: 1, Start: 28.18, End: 30.3, Text: "O componentă importantă, apoi pauză."},
		// The 1.8 s before "lecția" don't split.
		{ID: 2, Start: 51.1, End: 58.24, Text: "Continuăm lecția."},
	})
	if want := "Bună ziua. O componentă importantă, apoi pauză. Continuăm lecția."; got.Text != want {
		t.Errorf("text %q, want %q", got.Text, want)
	}
	if got.Task != "transcribe" || got.Language != "ro" || got.Duration != 58.2400016784668 {
		t.Errorf("task %q, language %q, duration %v", got.Task, got.Language, got.Duration)
	}
	if len(got.Words) != 9 || got.Words[7] != (transcript.Word{Word: "Continuăm", Start: 51.1, End: 51.9}) {
		t.Errorf("words %+v", got.Words)
	}
}

func TestWhisperGapSize(t *testing.T) {
	for _, tt := range []struct {
		resume float64
		want   int
	}{
		{51, 1},   // 1.9 s
		{51.1, 2}, // 2 s, which is a bit less in floating point
	} {
		got := whisper(t, whisperSegment{Start: 48, End: 53, Text: " unu doi", Words: []whisperToken{
			tok(" unu", 48, 49.1), tok(" doi", tt.resume, 53),
		}})
		if len(got.Segments) != tt.want {
			t.Errorf("resuming at %v gives %+v, want %d segments", tt.resume, got.Segments, tt.want)
		}
	}
}

func TestWhisperNoWords(t *testing.T) {
	got := whisper(t, whisperSegment{Start: 3.5, End: 9, Text: " Fără cuvinte."})
	wantSegments(t, got.Segments, []transcript.Segment{{ID: 0, Start: 3.5, End: 9, Text: "Fără cuvinte."}})
	wantWords(t, got.Words, nil)
}

// Tokens the engine has no times for: none at all, or its -1 times 0.01.
func TestWhisperWordsWithoutTimes(t *testing.T) {
	for _, bad := range []whisperToken{{Word: " doi"}, tok(" doi", -0.01, -0.01)} {
		got := whisper(t, whisperSegment{Start: 3.5, End: 9, Text: " unu doi", Words: []whisperToken{tok(" unu", 3.5, 4), bad}})
		wantSegments(t, got.Segments, []transcript.Segment{{ID: 0, Start: 3.5, End: 9, Text: "unu doi"}})
		wantWords(t, got.Words, nil)
	}
}

func TestWhisperWordsLackText(t *testing.T) {
	got := whisper(t, whisperSegment{Start: 0, End: 30, Text: " unu doi trei", Words: []whisperToken{
		tok(" unu", 0, 1), tok(" trei", 20, 21),
	}})
	wantSegments(t, got.Segments, []transcript.Segment{{ID: 0, Start: 0, End: 30, Text: "unu doi trei"}})
	wantWords(t, got.Words, []transcript.Word{{Word: "unu", Start: 0, End: 1}, {Word: "trei", Start: 20, End: 21}})
}

// A lone space is a token too, but no word.
func TestWhisperBlankWord(t *testing.T) {
	got := whisper(t, whisperSegment{Start: 0, End: 30, Text: " unu  doi ", Words: []whisperToken{
		tok(" unu", 0, 1), tok(" ", 10, 11), tok(" doi", 20, 21), tok(" ", 29, 30),
	}})
	wantSegments(t, got.Segments, []transcript.Segment{
		{ID: 0, Start: 0, End: 1, Text: "unu"},
		{ID: 1, Start: 20, End: 21, Text: "doi"},
	})
	wantWords(t, got.Words, []transcript.Word{{Word: "unu", Start: 0, End: 1}, {Word: "doi", Start: 20, End: 21}})
}

// Without any speech whisper-server doesn't look at the language, and names
// the previous request's.
func TestWhisperNoSpeech(t *testing.T) {
	for _, tt := range []struct{ asked, want string }{{"", "unknown"}, {"en", "en"}} {
		p := fakeProcess(t, "whisper", answer(t, 200, segmentsJSON(t)))
		got, err := p.Transcribe(t.Context(), Input{Path: inputFile(t), Language: tt.asked})
		if err != nil {
			t.Fatal(err)
		}
		if got.Language != tt.want || got.Text != "" || len(got.Segments) != 0 {
			t.Errorf("asked for %q, got %+v, want language %q", tt.asked, got, tt.want)
		}
	}
}
