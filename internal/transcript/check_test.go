package transcript

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// segs makes one 2 s segment per text.
func segs(texts ...string) Transcript {
	var t Transcript
	for i, s := range texts {
		t.Segments = append(t.Segments, Segment{ID: i, Start: float64(2 * i), End: float64(2*i + 2), Text: s})
	}
	return t
}

func repeat(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// scattered spreads n copies of "La revedere." over total segments so that
// no two are adjacent.
func scattered(n, total int) []string {
	out := make([]string, total)
	for i := range out {
		out[i] = fmt.Sprintf("line %d", i)
	}
	for i := 0; i < n; i++ {
		out[3*i+1] = "La revedere."
	}
	return out
}

func wantWarnings(t *testing.T, in Transcript, want ...string) {
	t.Helper()
	if got := Check(in); !reflect.DeepEqual(got, want) {
		t.Errorf("Check = %q, want %q", got, want)
	}
}

func TestCheckLoop(t *testing.T) {
	wantWarnings(t, segs(repeat("Abonați-vă!", 4)...))
	wantWarnings(t, segs(append([]string{"intro"}, repeat("Abonați-vă!", 5)...)...),
		`suspected loop: "Abonați-vă!" 5 times in a row from 00:00:02.000`)
	wantWarnings(t, segs(scattered(10, 40)...),
		`suspected loop: "La revedere." in 10 of 40 segments from 00:00:02.000`)
	wantWarnings(t, segs(scattered(10, 41)...))
	wantWarnings(t, segs(scattered(9, 30)...))
	wantWarnings(t, segs("Da.", " da. ", "DA.", "Da.\n", "dA."),
		`suspected loop: "Da." 5 times in a row from 00:00:00.000`)
}

func TestCheckLoopOncePerText(t *testing.T) {
	// Both rules match, and there are two runs: one warning, the longest run.
	texts := append(repeat("a", 5), "x")
	texts = append(texts, repeat("a", 7)...)
	wantWarnings(t, segs(texts...), `suspected loop: "a" 7 times in a row from 00:00:12.000`)
}

func TestCheckLoopOrder(t *testing.T) {
	texts := append(repeat("b", 5), repeat("a", 5)...)
	for range 20 {
		got := Check(segs(texts...))
		if len(got) != 2 || !strings.Contains(got[0], `"b"`) || !strings.Contains(got[1], `"a"`) {
			t.Fatalf("Check = %q, want b then a", got)
		}
	}
}

func TestCheckEmptySegments(t *testing.T) {
	wantWarnings(t, segs(repeat("  ", 50)...))
	// An empty segment neither counts towards a run nor breaks it.
	wantWarnings(t, segs("a", "a", "", "a", "a"))
	wantWarnings(t, segs("a", "a", "", "a", "a", "a"),
		`suspected loop: "a" 5 times in a row from 00:00:00.000`)
}

func TestCheckEmpty(t *testing.T) {
	words := func(d float64, n int) Transcript {
		return Transcript{Duration: d, Text: strings.Join(repeat("da", n), " ")}
	}
	wantWarnings(t, words(120, 9), "suspected empty: 9 words in 00:02:00.000 of audio")
	wantWarnings(t, words(120, 10))
	wantWarnings(t, words(119, 0))
}

func TestCheckLoopBlanksNotInShare(t *testing.T) {
	// 10 of 40 is exactly 25 %; counting the blanks would drop it below.
	texts := append(scattered(10, 40), "", "  ", "\n")
	wantWarnings(t, segs(texts...),
		`suspected loop: "La revedere." in 10 of 40 segments from 00:00:02.000`)
}

func TestCheckLoopLongText(t *testing.T) {
	// The cut falls between ș and ț, both two bytes long.
	head := strings.Repeat("a", 79) + "ș"
	wantWarnings(t, segs(repeat(head+"ț tail", 5)...),
		`suspected loop: "`+head+`"... 5 times in a row from 00:00:00.000`)
	wantWarnings(t, segs(repeat(head, 5)...),
		`suspected loop: "`+head+`" 5 times in a row from 00:00:00.000`)
	// Texts that only differ past the cut are still different.
	wantWarnings(t, segs(head+"1", head+"2", head+"3", head+"4", head+"5"))
}
