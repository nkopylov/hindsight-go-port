package core

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// NormObsText is an observation's text with whitespace runs collapsed, for exact-duplicate matching.
func NormObsText(text string) string { return strings.Join(pyfmt.Split(text), " ") }

// FactSentence is a fact's prose sentence: its text before the first " | " field.
func FactSentence(text string) string {
	head, _, _ := strings.Cut(text, " | ")
	return pyfmt.Strip(head)
}

// EndSentence is text stripped and ending in a full stop, so a note after it reads apart.
func EndSentence(text string) string {
	text = pyfmt.Strip(text)
	if text == "" {
		return text
	}
	r, _ := utf8.DecodeLastRuneInString(text)
	if strings.ContainsRune(".!?)。！？）", r) {
		return text
	}
	return text + "."
}

// MaxEarlierStates is how many earlier-state notes an observation keeps.
const MaxEarlierStates = 3

// noteStart reports whether s starts with an earlier-state note: "(" then a "dddd-dd-dd dd:dd: "
// stamp, any Unicode decimal digit counting.
func noteStart(s string) bool {
	const shape = "(dddd-dd-dd dd:dd: "
	for _, want := range shape {
		r, size := utf8.DecodeRuneInString(s)
		if size == 0 {
			return false
		}
		if want == 'd' && !pyre.IsDigit(r) || want != 'd' && r != want {
			return false
		}
		s = s[size:]
	}
	return true
}

// splitNotes splits text at every whitespace run that is followed by a note start.
func splitNotes(text string) []string {
	var parts []string
	start := 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !pyre.IsSpace(r) {
			i += size
			continue
		}
		j := i
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if !pyre.IsSpace(r) {
				break
			}
			j += size
		}
		if noteStart(text[j:]) {
			parts = append(parts, text[start:i])
			start = j
		}
		i = j
	}
	return append(parts, text[start:])
}

// WithEarlierStates is text with newNotes added to the notes it already carries: newest first,
// duplicates dropped, at most MaxEarlierStates kept.
func WithEarlierStates(text string, newNotes []string) string {
	parts := splitNotes(pyfmt.Strip(text))
	notes := append(slices.Clone(parts[1:]), newNotes...)
	slices.Sort(notes)
	notes = slices.Compact(notes)
	slices.Reverse(notes)
	notes = notes[:min(len(notes), MaxEarlierStates)]
	return strings.Join(append([]string{EndSentence(parts[0])}, notes...), " ")
}
