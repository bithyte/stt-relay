package transcript

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	loopRun      = 5    // identical segments in a row
	loopCount    = 10   // identical segments anywhere, if they are also
	loopShare    = 0.25 // this share of all segments
	emptySeconds = 120.0
	emptyWPM     = 5.0 // words per minute
	quoteRunes   = 80  // of a repeated text shown in its warning
)

// Check returns warnings for a transcript that looks like a loop, or nearly
// empty for its length. Real audio can trigger both, so they aren't errors.
func Check(t Transcript) []string {
	warnings := checkLoop(t.Segments)
	words := len(strings.Fields(t.Text))
	if t.Duration >= emptySeconds && float64(words) < emptyWPM*t.Duration/60 {
		warnings = append(warnings, fmt.Sprintf("suspected empty: %d words in %s of audio",
			words, timestamp(t.Duration, false)))
	}
	return warnings
}

// repeats tracks one distinct segment text.
type repeats struct {
	text     string // as first seen, trimmed
	first    float64
	count    int
	run      int // longest run of consecutive segments
	runStart float64
}

// checkLoop warns once per repeated text, in order of first appearance.
// Segments without text are ignored.
func checkLoop(segs []Segment) []string {
	byKey := map[string]*repeats{}
	var order []*repeats
	var prev *repeats
	var run, total int
	var runStart float64
	for _, s := range segs {
		text := strings.TrimSpace(s.Text)
		if text == "" {
			continue
		}
		total++
		key := strings.ToLower(text)
		r := byKey[key]
		if r == nil {
			r = &repeats{text: text, first: s.Start}
			byKey[key] = r
			order = append(order, r)
		}
		r.count++
		if r != prev {
			prev, run, runStart = r, 0, s.Start
		}
		run++
		if run > r.run {
			r.run, r.runStart = run, runStart
		}
	}
	var warnings []string
	for _, r := range order {
		switch {
		case r.run >= loopRun:
			warnings = append(warnings, fmt.Sprintf("suspected loop: %s %d times in a row from %s",
				quote(r.text), r.run, timestamp(r.runStart, false)))
		case r.count >= loopCount && float64(r.count) >= loopShare*float64(total):
			warnings = append(warnings, fmt.Sprintf("suspected loop: %s in %d of %d segments from %s",
				quote(r.text), r.count, total, timestamp(r.first, false)))
		}
	}
	return warnings
}

// quote quotes s for a warning, cut short if long: warnings travel in an HTTP
// header and a segment can be very long.
func quote(s string) string {
	if r := []rune(s); len(r) > quoteRunes {
		return strconv.Quote(string(r[:quoteRunes])) + "..."
	}
	return strconv.Quote(s)
}
