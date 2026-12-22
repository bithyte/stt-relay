package transcript

import (
	"slices"
	"strings"
	"testing"
)

func TestCountWords(t *testing.T) {
	for text, want := range map[string]int{
		"":                        0,
		" \n":                     0,
		"Bună ziua, ce mai faci?": 5,
		"don't  over-think 3.14":  3,
		"well - yes":              3,
		"今日は、いい天気です。":             9,
		"สวัสดี":                  4, // the vowel signs aren't letters
		"iPhone14を買う":             4,
		"買うiPhone 今":              4,
		"안녕하세요 여러분":               2, // Korean has spaces
	} {
		if got := CountWords(text); got != want {
			t.Errorf("%q has %d words, want %d", text, got, want)
		}
	}
}

func TestCheckUnspaced(t *testing.T) {
	const line = "今日は天気がいいですね。"
	talk := Transcript{Duration: 600, Text: strings.Repeat(line, 100)}
	if got := Check(talk); len(got) > 0 {
		t.Errorf("10 minutes of Japanese: %q", got)
	}
	want := []string{"suspected empty: 11 words in 00:10:00.000 of audio"}
	if got := Check(Transcript{Duration: 600, Text: line}); !slices.Equal(got, want) {
		t.Errorf("one line in 10 minutes: %q, want %q", got, want)
	}
}
