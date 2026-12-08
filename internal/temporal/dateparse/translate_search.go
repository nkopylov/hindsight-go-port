package dateparse

import (
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

var (
	tzNames           = pyre.MustCompile(`\A(?:` + data.TZNames + `)`)
	tzNamesIgnoreCase = pyre.MustCompile(`(?i)\A(?:` + data.TZNames + `)\Z`)
	enclosedTime      = pyre.MustCompile(`\A(?:\d{1,2}(?::\d{2}(?::\d{2})?)?(?:am|pm)?)\Z`)
	multiSpace        = temporal.RxCompile(`\s{2,}`)
	digitRun          = temporal.RxCompile(`\d+`)
)

var enclosedWords = map[string]bool{"am": true, "pm": true}

var blankOrWeekdays = map[string]bool{"": true}

func init() {
	for _, w := range weekdays {
		enclosedWords[w] = true
		blankOrWeekdays[w] = true
	}
}

var dashes = map[string]bool{"-": true, "——": true, "—": true, "～": true}

func wordIsTZ(w string) bool { return tzNames.Search(w, 0) != nil }

func isTimezoneToken(t string) bool { return tzNamesIgnoreCase.Search(pyfmt.Strip(t), 0) != nil }

func hasPrefixAny(s string, ps ...string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func hasSuffixAny(s string, ps ...string) bool {
	for _, p := range ps {
		if strings.HasSuffix(s, p) {
			return true
		}
	}
	return false
}

func isUpper(s string) bool {
	cased := false
	for _, r := range s {
		if unicode.IsLower(r) || unicode.IsTitle(r) {
			return false
		}
		if unicode.IsUpper(r) {
			cased = true
		}
	}
	return cased
}

func joinChunk(chunk []string) string {
	return multiSpace.Sub(strings.Join(chunk, " "), 0, func(*pyre.Match) string { return " " })
}

func tokenWithDigitsIsOK(t string) bool { return digitRun.Search(t, 0) != nil }

func (d *dictionary) isWeekdayModifierEntry(t string) bool {
	return d.has(t) && weekdayModifierEntries[d.get(t)]
}

func (d *dictionary) inDictionary(t string) bool {
	return d.has(t) || d.has(strings.Trim(t, punctuation))
}

func (d *dictionary) translateToken(t string) string {
	if d.has(t) {
		return d.get(t)
	}
	tr := d.get(strings.Trim(t, punctuation))
	if tr == "" {
		return ""
	}
	start := len(t) - len(strings.TrimLeft(t, punctuation))
	end := len(strings.TrimRight(t, punctuation))
	return t[:start] + tr + t[end:]
}

func breakStandaloneMarks(s string) string {
	rs := []rune(s)
	last := len(rs) - 1
	var b strings.Builder
	for i, r := range rs {
		b.WriteRune(r)
		if 0 < i && i < last && !pyfmt.IsSpace(string(r)) && temporal.NormalizeUnicode(string(r)) == " " &&
			!pyfmt.IsSpace(string(rs[i-1])) && !pyfmt.IsSpace(string(rs[i+1])) {
			b.WriteRune(' ')
		}
	}
	return b.String()
}

func padWithEmpties(tokens, keys, otherKeys []string) []string {
	var padded []string
	pos := 0
	addEmpty := false
	for _, key := range otherKeys {
		if pos < len(tokens) {
			if keys[pos] == key {
				addEmpty = false
			} else if addEmpty {
				padded = append(padded, "")
				continue
			} else {
				addEmpty = true
			}
			padded = append(padded, tokens[pos])
			pos++
		} else {
			padded = append(padded, "")
		}
	}
	surplus := len(tokens) - pos
	padded = append(padded, tokens[pos:]...)
	if surplus == 0 {
		return padded
	}
	var kept []string
	for _, t := range padded {
		if surplus > 0 && t == "" {
			surplus--
		} else {
			kept = append(kept, t)
		}
	}
	return kept
}

func (l *Locale) simplifySplitAlign(original string) ([]string, []string) {
	orig := pyfmt.Split(breakStandaloneMarks(original))
	simp := pyfmt.Split(l.shared.Simplify(temporal.NormalizeUnicode(original)))
	if len(orig) == len(simp) {
		return orig, simp
	}
	keys := make([]string, len(orig))
	for i, t := range orig {
		keys[i] = temporal.NormalizeUnicode(pyfmt.Lower(t))
	}
	if len(orig) < len(simp) {
		orig = padWithEmpties(orig, keys, simp)
	} else {
		simp = padWithEmpties(simp, simp, keys)
	}
	return orig, simp
}

func firstNonWeekday(chunk []string, start int) int {
	for start < len(chunk) {
		t := chunk[start]
		if t != "" && !blankOrWeekdays[strings.Trim(t, punctuation+" ")] {
			break
		}
		start++
	}
	return start
}

func (l *Locale) attachedGroupEnd(simp, orig []string, start int, known map[int]int) int {
	if e, ok := known[start]; ok {
		return e
	}
	d := l.dict
	end := -1
	last := len(simp) - 1
	for i := start; i < len(simp); i++ {
		tok := strings.TrimRight(simp[i], ",.;:")
		bare := strings.Trim(tok, punctuation)
		origBare := strings.Trim(orig[i], punctuation+";:")
		if bare != "" && enclosedTime.Search(bare, 0) == nil &&
			(!d.has(bare) || d.get(bare) != "" && !enclosedWords[d.get(bare)]) &&
			(!isUpper(origBare) || !isTimezoneToken(origBare)) {
			last = i
			break
		}
		if hasSuffixAny(tok, ")", "]", "}", `"`) && (i > start || pyfmt.Len(tok) > 1) {
			end = i
			if i == start {
				last = i
			} else {
				last = i - 1
			}
			break
		}
	}
	for i := start; i <= last; i++ {
		known[i] = end
	}
	return end
}

// translateSearch splits text into the chunks that may hold dates, translated, and their original
// text.
func (l *Locale) translateSearch(text string) ([]string, []string) {
	d := l.dict
	var translated, original [][]string
	for _, sentence := range l.shared.Sentences(text) {
		orig, simp := l.simplifySplitAlign(sentence)
		var tchunk, ochunk []string
		lastIdx := len(simp) - 1
		skipNext := false
		attached := -1
		known := map[int]int{}
		chunkID, weekdayChunkID := 0, -1
		checked := 0
		flush := func() {
			translated = append(translated, tchunk)
			original = append(original, ochunk)
			tchunk, ochunk = nil, nil
			chunkID++
		}
		for i, word := range simp {
			next := ""
			if i < lastIdx {
				next = simp[i+1]
			}
			joined := joinChunk([]string{word, next})
			if skipNext {
				skipNext = false
				continue
			}
			if len(tchunk) > 0 && hasPrefixAny(word, "(", "[", "{", `"`) {
				attached = l.attachedGroupEnd(simp, orig, i, known)
				if weekdayChunkID != chunkID {
					weekdayChunkID = chunkID
					checked = 0
				}
				if attached < 0 {
					checked = firstNonWeekday(tchunk, checked)
				}
				if attached < 0 && checked < len(tchunk) {
					flush()
				}
			}
			switch {
			case word == "" || word == " ":
				tchunk = append(tchunk, word)
				ochunk = append(ochunk, orig[i])
			case next != "" && (d.has(joined) || d.isWeekdayModifierEntry(strings.Trim(joined, punctuation))) && !dashes[word]:
				if len(tchunk) > 0 && d.isWeekdayModifierEntry(strings.Trim(joined, punctuation)) && !d.inDictionary(word) {
					flush()
				}
				tchunk = append(tchunk, d.translateToken(joined))
				ochunk = append(ochunk, joinChunk([]string{orig[i], orig[i+1]}))
				skipNext = true
			case d.has(word) && !dashes[word]:
				tchunk = append(tchunk, d.get(word))
				ochunk = append(ochunk, orig[i])
			case d.has(strings.Trim(word, punctuation)) && !dashes[word]:
				tchunk = append(tchunk, d.translateToken(word))
				ochunk = append(ochunk, orig[i])
			case tokenWithDigitsIsOK(word) || len(tchunk) > 0 && wordIsTZ(orig[i]):
				tchunk = append(tchunk, word)
				ochunk = append(ochunk, orig[i])
			case len(tchunk) > 0:
				flush()
			}
			li := i
			if skipNext {
				li = i + 1
			}
			if len(tchunk) > 0 && li != attached && hasSuffixAny(strings.TrimRight(simp[li], ",.;:"), ")", "]", "}", `"`) {
				flush()
			}
		}
		if len(tchunk) > 0 {
			translated = append(translated, tchunk)
			original = append(original, ochunk)
		}
	}
	tout := make([]string, len(translated))
	oout := make([]string, len(original))
	for i := range translated {
		t := translated[i]
		if containsStr(t, "in") {
			t = clearFutureWords(t)
		}
		tout[i] = joinChunk(nonEmpty(t))
		oout[i] = joinChunk(nonEmpty(original[i]))
	}
	return tout, oout
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func nonEmpty(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}
