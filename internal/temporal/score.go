package temporal

import (
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

var (
	monthWords    = []string{"january", "february", "march", "april", "may", "june", "july", "august", "september", "october", "november", "december"}
	relativeWords = []string{"today", "yesterday", "tomorrow", "tonight", "now"}
	weekdayWords  = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	periodWords   = []string{"last", "next", "this", "past", "coming", "ago", "week", "weeks", "month", "months", "year", "years",
		"day", "days", "hour", "hours", "minute", "minutes", "quarter", "decade", "century", "weekend", "morning", "afternoon",
		"evening", "night", "noon", "midnight"}
	scoreableWords = slices.Concat(monthWords, relativeWords, weekdayWords, periodWords)
)

func isASCIIAlnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

func hasScoreable(s string) bool {
	if strings.ContainsAny(s, "0123456789") {
		return true
	}
	for _, w := range scoreableWords {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// QueryCanScore reports whether any span of query could score above zero: an ASCII digit or a
// scoreable English word in the lowercased query, or in it with every byte outside [a-z0-9] removed.
func QueryCanScore(query string) bool {
	low := pyfmt.Lower(query)
	if hasScoreable(low) {
		return true
	}
	var b strings.Builder
	for i := 0; i < len(low); i++ {
		if isASCIIAlnum(low[i]) {
			b.WriteByte(low[i])
		}
	}
	return hasScoreable(b.String())
}

func asciiTokens(s string) []string {
	var out []string
	start := -1
	for i := 0; i <= len(s); i++ {
		if i < len(s) && isASCIIAlnum(s[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			out = append(out, s[start:i])
			start = -1
		}
	}
	return out
}

func anyIn(set map[string]bool, words []string) bool {
	for _, w := range words {
		if set[w] {
			return true
		}
	}
	return false
}

func allDigits(tok string) bool {
	for i := 0; i < len(tok); i++ {
		if tok[i] < '0' || tok[i] > '9' {
			return false
		}
	}
	return true
}

// DateMatchScore scores the date signal of a matched span: ASCII digit +100 (0 for a span whose only
// number is one four-digit integer and that has no scoreable word), English month +50, relative
// word +50, weekday +30, period word +20.
func DateMatchScore(text string) int {
	tokens := asciiTokens(pyfmt.Lower(text))
	if len(tokens) == 0 {
		return 0
	}
	set := map[string]bool{}
	var numeric []string
	hasDigit := false
	for _, t := range tokens {
		set[t] = true
		if allDigits(t) {
			numeric = append(numeric, t)
		}
		if strings.ContainsAny(t, "0123456789") {
			hasDigit = true
		}
	}
	score := 0
	if hasDigit {
		if len(numeric) == 1 && len(numeric[0]) == 4 && !anyIn(set, scoreableWords) {
			return 0
		}
		score += 100
	}
	if anyIn(set, monthWords) {
		score += 50
	}
	if anyIn(set, relativeWords) {
		score += 50
	}
	if anyIn(set, weekdayWords) {
		score += 30
	}
	if anyIn(set, periodWords) {
		score += 20
	}
	return score
}

// IsEmbeddedCJKMatch reports a dateparser span with a CJK character every occurrence of which in
// query (non-overlapping, left to right) touches another CJK character on either side.
func IsEmbeddedCJKMatch(query, matched string) bool {
	if !HasCJK(matched) {
		return false
	}
	q, m := []rune(query), []rune(matched)
	any := false
	for i := 0; i+len(m) <= len(q); {
		if !slices.Equal(q[i:i+len(m)], m) {
			i++
			continue
		}
		any = true
		end := i + len(m)
		if (i == 0 || !isCJK(q[i-1])) && (end >= len(q) || !isCJK(q[end])) {
			return false
		}
		i = end
	}
	return any
}

// DateMatch is one dateparser result: the matched span of the query and the date it parsed to.
type DateMatch struct {
	Span string
	Date time.Time
}

// Window is an inclusive time range.
type Window struct{ Start, End time.Time }

// SelectWindow keeps the matches that are not CJK-embedded and score above zero, takes the first
// with the highest (score, span length) and returns its day, or nil.
func SelectWindow(query string, matches []DateMatch) *Window {
	best, bestScore, bestLen := -1, 0, 0
	for i, m := range matches {
		if IsEmbeddedCJKMatch(query, m.Span) {
			continue
		}
		s := DateMatchScore(m.Span)
		if s <= 0 {
			continue
		}
		l := pyfmt.Len(m.Span)
		if best < 0 || s > bestScore || s == bestScore && l > bestLen {
			best, bestScore, bestLen = i, s, l
		}
	}
	if best < 0 {
		return nil
	}
	d := matches[best].Date
	return &Window{dayStart(d), dayEnd(d)}
}
