package transcript

import (
	"strings"
	"unicode"
)

// IsUnspaced reports whether r is from a script that puts no spaces between
// words.
func IsUnspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// CountWords counts the words in text, which are what's between spaces. In a
// script without spaces each letter counts as one: that's too many, but it
// tells a talk from silence.
func CountWords(text string) int {
	total := 0
	for _, field := range strings.Fields(text) {
		n, inWord := 0, false // inWord: the last letter was from a script with spaces
		for _, r := range field {
			switch {
			case IsUnspaced(r):
				if unicode.IsLetter(r) {
					n++
				}
				inWord = false
			case !inWord && (unicode.IsLetter(r) || unicode.IsNumber(r)):
				n++
				inWord = true
			}
		}
		total += max(1, n) // a dash on its own always was one
	}
	return total
}
