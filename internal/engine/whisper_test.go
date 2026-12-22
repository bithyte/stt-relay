package engine

import (
	"strings"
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

// Speech stops at about 30.3 and resumes at 51.1, with tokens in the pause or
// across it.
func TestWhisperPauses(t *testing.T) {
	type (
		tokens   = []whisperToken
		segments = []transcript.Segment
		words    = []transcript.Word
	)
	for _, tt := range []struct {
		name   string
		tokens tokens
		segs   segments
		words  words
	}{
		{"late full stop",
			tokens{tok(" pauza", 28, 30.1), tok(".", 50.9, 51.1), tok(" Da", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30.1, Text: "pauza."}, {ID: 1, Start: 51.1, End: 51.5, Text: "Da"}},
			words{{Word: "pauza.", Start: 28, End: 30.1}, {Word: "Da", Start: 51.1, End: 51.5}}},
		{"full stop across the pause",
			tokens{tok(" pauza", 28, 30.3), tok(".", 30.3, 51.1), tok(" Da", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "pauza."}, {ID: 1, Start: 51.1, End: 51.5, Text: "Da"}},
			words{{Word: "pauza.", Start: 28, End: 30.3}, {Word: "Da", Start: 51.1, End: 51.5}}},
		{"two marks at the end",
			tokens{tok(" pauza", 28, 30.1), tok(".", 30.1, 30.3), tok("\"", 30.3, 51.1), tok(" Da", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "pauza.\""}, {ID: 1, Start: 51.1, End: 51.5, Text: "Da"}},
			words{{Word: "pauza.\"", Start: 28, End: 30.3}, {Word: "Da", Start: 51.1, End: 51.5}}},
		{"opening quote",
			tokens{tok(" pauza", 28, 30), tok(".", 30, 30.1), tok(" \"", 30.1, 30.3), tok("Da", 51.1, 51.5), tok(" bine", 51.5, 53)},
			segments{{ID: 0, Start: 28, End: 30.1, Text: "pauza."}, {ID: 1, Start: 51.1, End: 53, Text: "\"Da bine"}},
			words{{Word: "pauza.", Start: 28, End: 30.1}, {Word: "\"Da", Start: 51.1, End: 51.5}, {Word: "bine", Start: 51.5, End: 53}}},
		{"dash before a word",
			tokens{tok(" pauza", 28, 30), tok(".", 30, 30.1), tok(" -", 30.1, 30.3), tok("Da", 51.1, 51.5), tok(" bine", 51.5, 53)},
			segments{{ID: 0, Start: 28, End: 30.1, Text: "pauza."}, {ID: 1, Start: 51.1, End: 53, Text: "-Da bine"}},
			words{{Word: "pauza.", Start: 28, End: 30.1}, {Word: "-Da", Start: 51.1, End: 51.5}, {Word: "bine", Start: 51.5, End: 53}}},
		{"opening quote across the pause",
			tokens{tok(" pauza", 28, 30.3), tok(" \"", 30.3, 51.1), tok("Da", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "pauza"}, {ID: 1, Start: 51.1, End: 51.5, Text: "\"Da"}},
			words{{Word: "pauza", Start: 28, End: 30.3}, {Word: "\"Da", Start: 51.1, End: 51.5}}},
		{"dash as a word across the pause",
			tokens{tok(" pauza", 28, 30.3), tok(" -", 30.3, 51.1), tok(" Da", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "pauza -"}, {ID: 1, Start: 51.1, End: 51.5, Text: "Da"}},
			words{{Word: "pauza", Start: 28, End: 30.3}, {Word: "-", Start: 30.3, End: 30.3}, {Word: "Da", Start: 51.1, End: 51.5}}},
		{"blank token",
			tokens{tok(" unu", 28, 30), tok(" ", 30, 30.3), tok("5", 51.1, 53)},
			segments{{ID: 0, Start: 28, End: 30, Text: "unu"}, {ID: 1, Start: 51.1, End: 53, Text: "5"}},
			words{{Word: "unu", Start: 28, End: 30}, {Word: "5", Start: 51.1, End: 53}}},
		{"Chinese",
			tokens{tok("你好", 28, 30.3), tok("世界", 51.1, 53)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "你好"}, {ID: 1, Start: 51.1, End: 53, Text: "世界"}},
			words{{Word: "你好", Start: 28, End: 30.3}, {Word: "世界", Start: 51.1, End: 53}}},
		{"Chinese with a full stop across the pause",
			tokens{tok("你好", 28, 30.3), tok("。", 30.3, 51.1), tok("世", 51.1, 52), tok("界", 52, 53)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "你好。"}, {ID: 1, Start: 51.1, End: 53, Text: "世界"}},
			words{{Word: "你好。", Start: 28, End: 30.3}, {Word: "世界", Start: 51.1, End: 53}}},
		{"Thai",
			tokens{tok("สวัสดี", 28, 30.3), tok("ครับ", 51.1, 53)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "สวัสดี"}, {ID: 1, Start: 51.1, End: 53, Text: "ครับ"}},
			words{{Word: "สวัสดี", Start: 28, End: 30.3}, {Word: "ครับ", Start: 51.1, End: 53}}},
		{"Chinese with a shorter pause",
			tokens{tok("你好", 28, 30.3), tok("世界", 32.2, 33)},
			segments{{ID: 0, Start: 28, End: 33, Text: "你好世界"}},
			words{{Word: "你好世界", Start: 28, End: 33}}},
		{"inside a word",
			tokens{tok(" compo", 28, 30.3), tok("nentă", 51.1, 51.5)},
			segments{{ID: 0, Start: 51.1, End: 51.5, Text: "componentă"}},
			words{{Word: "componentă", Start: 51.1, End: 51.5}}},
		{"word across the pause",
			tokens{tok(" Nu", 30, 30.3), tok(" este", 30.3, 51.1), tok(" singurul", 51.1, 51.5)},
			segments{{ID: 0, Start: 51.1, End: 51.5, Text: "Nu este singurul"}},
			words{{Word: "Nu", Start: 51.1, End: 51.1}, {Word: "este", Start: 51.1, End: 51.1}, {Word: "singurul", Start: 51.1, End: 51.5}}},
		{"start of a word across the pause",
			tokens{tok(" de", 30, 30.3), tok(" as", 30.3, 51.1), tok("emenea", 51.1, 51.5), tok(" să", 51.5, 52)},
			segments{{ID: 0, Start: 51.1, End: 52, Text: "de asemenea să"}},
			words{{Word: "de", Start: 51.1, End: 51.1}, {Word: "asemenea", Start: 51.1, End: 51.5}, {Word: "să", Start: 51.5, End: 52}}},
		{"end of a word across the pause",
			tokens{tok(" Po", 30, 30.3), tok("ate", 30.3, 51.1), tok(" doriți", 51.1, 51.5)},
			segments{{ID: 0, Start: 51.1, End: 51.5, Text: "Poate doriți"}},
			words{{Word: "Poate", Start: 51.1, End: 51.1}, {Word: "doriți", Start: 51.1, End: 51.5}}},
		{"last word across the pause",
			tokens{tok(" fețele", 28, 29), tok(" acoper", 29, 30.3), tok("ite", 30.3, 51.1), tok(".", 51.1, 51.3)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "fețele acoperite."}},
			words{{Word: "fețele", Start: 28, End: 29}, {Word: "acoperite.", Start: 29, End: 30.3}}},
		{"only word across the pause",
			tokens{tok(" Da", 30.3, 51.1), tok(".", 51.1, 51.3)},
			segments{{ID: 0, Start: 51.1, End: 51.3, Text: "Da."}},
			words{{Word: "Da.", Start: 51.1, End: 51.3}}},
		{"music",
			tokens{tok(" ♪", 28, 53)},
			segments{{ID: 0, Start: 28, End: 53, Text: "♪"}},
			words{{Word: "♪", Start: 28, End: 53}}},
		{"Chinese across the pause",
			tokens{tok("你", 28, 30.3), tok("好", 30.3, 51.1), tok("世界", 51.1, 53)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "你"}, {ID: 1, Start: 51.1, End: 53, Text: "好世界"}},
			words{{Word: "你", Start: 28, End: 30.3}, {Word: "好世界", Start: 51.1, End: 53}}},
		{"first Chinese token across the pause",
			tokens{tok("好", 30.3, 51.1), tok("世界", 51.1, 53), tok("。", 53, 53)},
			segments{{ID: 0, Start: 51.1, End: 53, Text: "好世界。"}},
			words{{Word: "好世界。", Start: 51.1, End: 53}}},
		{"last Chinese token across the pause",
			tokens{tok("你", 28, 30.3), tok("好", 30.3, 51.1), tok("。", 51.1, 51.3)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "你好。"}},
			words{{Word: "你好。", Start: 28, End: 30.3}}},
		{"only token across the pause",
			tokens{tok(" Da", 30.3, 51.1)},
			segments{{ID: 0, Start: 51.1, End: 51.6, Text: "Da"}},
			words{{Word: "Da", Start: 51.1, End: 51.1}}},
		{"sound across the pause",
			tokens{tok(" [", 30.3, 30.3), tok("Music", 30.3, 51.1), tok("]", 51.1, 51.1)},
			segments{{ID: 0, Start: 51.1, End: 51.6, Text: "[Music]"}},
			words{{Word: "[Music]", Start: 51.1, End: 51.1}}},
		{"one short word before the pause",
			tokens{tok(" În", 82.41, 82.53), tok(" general", 82.53, 87.85), tok(" dou", 87.85, 88.05), tok("ă", 88.05, 88.11)},
			segments{{ID: 0, Start: 87.85, End: 88.11, Text: "În general două"}},
			words{{Word: "În", Start: 87.85, End: 87.85}, {Word: "general", Start: 87.85, End: 87.85}, {Word: "două", Start: 87.85, End: 88.11}}},
		{"three short words before the pause",
			tokens{tok(" Po", 155.35, 155.36), tok("ate", 155.35, 155.36), tok(" d", 155.35, 155.36), tok("ori", 155.35, 155.36), tok("ți", 155.35, 155.45),
				tok(" de", 155.45, 155.55), tok(" as", 155.55, 176.83), tok("em", 176.83, 176.92), tok("ene", 176.92, 177.05), tok("a", 177.11, 177.17), tok(" să", 177.17, 177.29)},
			segments{{ID: 0, Start: 176.83, End: 177.29, Text: "Poate doriți de asemenea să"}},
			words{{Word: "Poate", Start: 176.83, End: 176.83}, {Word: "doriți", Start: 176.83, End: 176.83}, {Word: "de", Start: 176.83, End: 176.83},
				{Word: "asemenea", Start: 176.83, End: 177.17}, {Word: "să", Start: 177.17, End: 177.29}}},
		{"short words between two pauses",
			tokens{tok(" Bine", 28, 29), tok(" și", 31.1, 31.2), tok(" apoi", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 29, Text: "Bine"}, {ID: 1, Start: 51.1, End: 51.5, Text: "și apoi"}},
			words{{Word: "Bine", Start: 28, End: 29}, {Word: "și", Start: 51.1, End: 51.1}, {Word: "apoi", Start: 51.1, End: 51.5}}},
		{"short words before each of two pauses",
			tokens{tok(" Și", 28, 28.2), tok(" apoi", 31.1, 31.3), tok(" nimic", 51.1, 51.5)},
			segments{{ID: 0, Start: 51.1, End: 51.5, Text: "Și apoi nimic"}},
			words{{Word: "Și", Start: 51.1, End: 51.1}, {Word: "apoi", Start: 51.1, End: 51.1}, {Word: "nimic", Start: 51.1, End: 51.5}}},
		{"short sentence before the pause",
			tokens{tok(" Da", 30, 30.1), tok(".", 30.1, 30.2), tok(" Bine", 51.1, 51.5)},
			segments{{ID: 0, Start: 30, End: 30.2, Text: "Da."}, {ID: 1, Start: 51.1, End: 51.5, Text: "Bine"}},
			words{{Word: "Da.", Start: 30, End: 30.2}, {Word: "Bine", Start: 51.1, End: 51.5}}},
		{"short quoted sentence before the pause",
			tokens{tok(" „", 30, 30), tok("Da", 30, 30.1), tok("!", 30.1, 30.2), tok("”)", 30.2, 30.2), tok(" Bine", 51.1, 51.5)},
			segments{{ID: 0, Start: 30, End: 30.2, Text: "„Da!”)"}, {ID: 1, Start: 51.1, End: 51.5, Text: "Bine"}},
			words{{Word: "„Da!”)", Start: 30, End: 30.2}, {Word: "Bine", Start: 51.1, End: 51.5}}},
		{"longer words before the pause",
			tokens{tok(" Nu", 30, 30.4), tok(" este", 51.1, 51.5)},
			segments{{ID: 0, Start: 30, End: 30.4, Text: "Nu"}, {ID: 1, Start: 51.1, End: 51.5, Text: "este"}},
			words{{Word: "Nu", Start: 30, End: 30.4}, {Word: "este", Start: 51.1, End: 51.5}}},
		{"short word after longer speech",
			tokens{tok(" Gata", 28, 29), tok(".", 29, 29.1), tok(" În", 29.9, 30), tok(" timpul", 51.1, 51.5)},
			segments{{ID: 0, Start: 28, End: 30, Text: "Gata. În"}, {ID: 1, Start: 51.1, End: 51.5, Text: "timpul"}},
			words{{Word: "Gata.", Start: 28, End: 29.1}, {Word: "În", Start: 29.9, End: 30}, {Word: "timpul", Start: 51.1, End: 51.5}}},
		{"overlapping times before the pause",
			tokens{tok(" fețele", 28, 29), tok(" acoper", 30.3, 30.3), tok("ite", 30.2, 51.1)},
			segments{{ID: 0, Start: 28, End: 30.3, Text: "fețele acoperite"}},
			words{{Word: "fețele", Start: 28, End: 29}, {Word: "acoperite", Start: 30.3, End: 30.3}}},
		{"overlapping times after the pause",
			tokens{tok(" as", 30.3, 51.1), tok("emenea", 50.9, 51), tok(" să", 51.1, 51.5)},
			segments{{ID: 0, Start: 51.1, End: 51.5, Text: "asemenea să"}},
			words{{Word: "asemenea", Start: 51.1, End: 51.1}, {Word: "să", Start: 51.1, End: 51.5}}},
		{"token that ends before it starts",
			tokens{tok(" unu", 30.3, 30.2), tok(" doi", 30.3, 31)},
			segments{{ID: 0, Start: 30.3, End: 31, Text: "unu doi"}},
			words{{Word: "unu", Start: 30.3, End: 30.3}, {Word: "doi", Start: 30.3, End: 31}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := ""
			for _, tk := range tt.tokens {
				text += tk.Word
			}
			got := whisper(t, whisperSegment{Start: 28, End: 53, Text: text, Words: tt.tokens})
			wantSegments(t, got.Segments, tt.segs)
			wantWords(t, got.Words, tt.words)
			if want := strings.TrimSpace(text); got.Text != want {
				t.Errorf("text %q, want %q", got.Text, want)
			}
		})
	}
}

// A segment without length gets half a second, or less if the next one starts
// before that.
func TestWhisperSegmentWithoutLength(t *testing.T) {
	stretched := whisperSegment{Start: 30, End: 52, Text: " Da", Words: []whisperToken{tok(" Da", 30.25, 51)}}
	for _, tt := range []struct{ next, want float64 }{
		{52, 51.5},
		{51.25, 51.25},
		{51, 51},
		{50.75, 51}, // overlapping
	} {
		got := whisper(t, stretched, whisperSegment{Start: tt.next, End: 53, Text: " bine", Words: []whisperToken{tok(" bine", tt.next, 53)}})
		wantSegments(t, got.Segments, []transcript.Segment{
			{ID: 0, Start: 51, End: tt.want, Text: "Da"},
			{ID: 1, Start: tt.next, End: 53, Text: "bine"},
		})
	}
}

// Without a word to take times from, the engine's own are better.
func TestWhisperOnlyPunctuation(t *testing.T) {
	got := whisper(t, whisperSegment{Start: 3, End: 9, Text: " ...", Words: []whisperToken{tok(" ...", 3, 9)}})
	wantSegments(t, got.Segments, []transcript.Segment{{ID: 0, Start: 3, End: 9, Text: "..."}})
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
		{ID: 2, Start: 51.1, End: 54.5, Text: "Continuăm lecția."},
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
		if got.Segments == nil {
			t.Error("the segments are nil, which is null in JSON")
		}
		if got.Language != tt.want || got.Text != "" || len(got.Segments) != 0 {
			t.Errorf("asked for %q, got %+v, want language %q", tt.asked, got, tt.want)
		}
	}
}
