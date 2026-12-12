package temporal

import (
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

type simplification struct {
	re   *pyre.Regexp
	repl string
}

type locale struct {
	code, name      string
	wordchars       map[rune]bool
	simplifications []simplification
	splitter        *pyre.Regexp
	words           [][]rune
	split           map[string]bool
	weekdayEntries  map[string]bool
}

var possessive = strings.NewReplacer(`\d++`, `(?>\d+)`, `\d*+`, `(?>\d*)`)

func atomicPattern(p string) string {
	p = possessive.Replace(p)
	rs := []rune(p)
	for i := 1; i < len(rs); i++ {
		if rs[i] == '+' && strings.ContainsRune("+*?}", rs[i-1]) && (i < 2 || rs[i-2] != '\\') {
			panic("temporal: unsupported possessive quantifier in " + p)
		}
	}
	return p
}

func checkTemplate(t string) {
	rs := []rune(t)
	for i, r := range rs {
		if r == '\\' && (i+1 >= len(rs) || rs[i+1] < '1' || rs[i+1] > '9' || i+2 < len(rs) && rs[i+2] >= '0' && rs[i+2] <= '9') {
			panic("temporal: unsupported replacement template " + t)
		}
	}
}

func expand(t string, m *pyre.Match) string {
	var b strings.Builder
	rs := []rune(t)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '\\' {
			g, _ := m.Group(int(rs[i+1] - '0'))
			b.WriteString(g)
			i++
			continue
		}
		b.WriteRune(rs[i])
	}
	return b.String()
}

var (
	localesMu sync.Mutex
	locales   = map[string]*locale{}
)

// newLocale returns the shared, read-only locale of code, or nil.
func newLocale(code string) *locale {
	localesMu.Lock()
	defer localesMu.Unlock()
	if l, ok := locales[code]; ok {
		return l
	}
	l := buildLocale(code)
	if l != nil {
		locales[code] = l
	}
	return l
}

func buildLocale(code string) *locale {
	d, ok := data.Locales[code]
	if !ok {
		return nil
	}
	l := &locale{code: code, name: d.Name, wordchars: map[rune]bool{}, split: d.SplitDictionary, weekdayEntries: map[string]bool{}}
	for _, c := range d.Wordchars {
		for _, r := range c {
			l.wordchars[r] = true
		}
	}
	for _, s := range d.Simplifications {
		checkTemplate(s[1])
		l.simplifications = append(l.simplifications, simplification{
			re:   rxCompile(`(?i)(?<=\A|\W|_)` + atomicPattern(s[0]) + `(?=\Z|\W|_)`),
			repl: s[1],
		})
	}
	l.splitter = rxCompile(foldScoped(d.SentenceSplitter))
	for _, w := range d.SortedWords {
		l.words = append(l.words, []rune(w))
	}
	for _, w := range d.WeekdayModifierEntries {
		l.weekdayEntries[w] = true
	}
	return l
}

func (l *locale) simplify(s string) string {
	s = pyfmt.Lower(s)
	for _, sm := range l.simplifications {
		s = pyfmt.Lower(sm.re.Sub(s, 0, func(m *pyre.Match) string { return expand(sm.repl, m) }))
	}
	if l.name == "ru" {
		s = ruNumberPairs.Sub(s, 0, func(m *pyre.Match) string {
			first, _ := m.Group(1)
			second, _ := m.Group(2)
			if first != "20" && first != "30" || pyfmt.Len(second) != 1 {
				return m.Text()
			}
			v := decimalValue(first) + decimalValue(second)
			if second != "0" && v <= 31 {
				return itoa(v)
			}
			return m.Text()
		})
	}
	return s
}

var ruNumberPairs = rxCompile(`\b(\d+)\s+(\d+)\b`)

var rxClasses = pyre.NewClasses(rxWordTable, rxDigitTable, rxSpaceTable)

// rxCompile compiles a pattern of the regex module, whose \w \d \s differ from re's.
func rxCompile(p string) *pyre.Regexp {
	re, err := pyre.CompileClasses(p, rxClasses)
	if err != nil {
		panic(err)
	}
	return re
}

func (l *locale) sentences(s string) []string {
	var out []string
	last := 0
	rs := []rune(s)
	for _, m := range l.splitter.FindIter(s, 0, -1) {
		if m.Start > last {
			out = append(out, string(rs[last:m.Start]))
		}
		last = m.End
	}
	if last < len(rs) {
		out = append(out, string(rs[last:]))
	}
	return out
}

// splitDigits is regex.split(r"(\d+)", s) without the empty pieces.
func splitDigits(s string) []string {
	var out []string
	rs := []rune(s)
	start := 0
	for i := 1; i <= len(rs); i++ {
		if i == len(rs) || rxDigit(rs[i]) != rxDigit(rs[i-1]) {
			out = append(out, string(rs[start:i]))
			start = i
		}
	}
	return out
}

var alwaysKeep = map[string]bool{"+": true, ":": true, ".": true, " ": true, "-": true, "/": true}

func shouldCapture(tok string) bool {
	if alwaysKeep[tok] {
		return true
	}
	rs := []rune(tok)
	nl := len(rs)
	for i, r := range rs {
		if r == '\n' {
			nl = i
			break
		}
	}
	if nl < len(rs)-1 {
		return false
	}
	for _, r := range rs[:nl] {
		if rxWord(r) && r != '_' {
			return true
		}
	}
	return false
}

func splitByNumerals(s string) []string {
	var out []string
	for _, t := range splitDigits(s) {
		if shouldCapture(t) {
			out = append(out, t)
		}
	}
	return out
}

func wordBoundary(r rune) bool { return !rxWord(r) || r == '_' || rxDigit(r) }

func foldEqual(a, b rune) bool {
	if a == b {
		return true
	}
	for f := simpleFold(a); f != a; f = simpleFold(f) {
		if f == b {
			return true
		}
	}
	return false
}

func hasAt(rs []rune, at int, w []rune) bool {
	if at+len(w) > len(rs) {
		return false
	}
	for i, r := range w {
		if !foldEqual(rs[at+i], r) {
			return false
		}
	}
	return true
}

// knownWordAt is the split regex (.*?(?:\G|\W|_|\d))(<words>)(?=\Z|\W|_|\d) matched at pos: the
// start and length of the first known word, or -1.
func (l *locale) knownWordAt(rs []rune, pos int) (int, int) {
	for s := pos; s < len(rs); s++ {
		if s > pos && !wordBoundary(rs[s-1]) {
			continue
		}
		for _, w := range l.words {
			e := s + len(w)
			if hasAt(rs, s, w) && (e == len(rs) || wordBoundary(rs[e])) {
				return s, len(w)
			}
		}
	}
	return -1, 0
}

var ordinalSuffix = map[string]bool{"st": true, "nd": true, "rd": true, "th": true}

func (l *locale) splitKnownWords(tok string) []string {
	rs := []rune(tok)
	var out []string
	for pos := 0; pos < len(rs); {
		var cur []string
		s, n := l.knownWordAt(rs, pos)
		if s < 0 {
			if rest := string(rs[pos:]); shouldCapture(rest) {
				cur = splitByNumerals(rest)
			}
			pos = len(rs)
		} else {
			if known := string(rs[s : s+n]); shouldCapture(known) {
				cur = []string{known}
			}
			if unparsed := string(rs[pos:s]); unparsed != "" && shouldCapture(unparsed) {
				cur = append(splitByNumerals(unparsed), cur...)
			}
			pos = s + n
		}
		for _, t := range cur {
			if len(out) > 0 && pyIsDigit(out[len(out)-1]) && ordinalSuffix[t] {
				continue
			}
			out = append(out, t)
		}
	}
	return out
}

func (l *locale) tokens(sentence string) []string {
	var out []string
	for _, t := range splitDigits(sentence) {
		out = append(out, l.splitKnownWords(t)...)
	}
	return out
}

// countApplicability is Locale.count_applicability(text): the distinct tokens found in the split
// dictionary with a translation, and those it skips plus the bare numbers.
func (l *locale) countApplicability(text string) [2]int {
	words := map[string]bool{}
	for _, sent := range l.sentences(l.simplify(text)) {
		for _, w := range l.tokens(sent) {
			if strings.Contains(w, " ") && l.weekdayEntries[w] {
				for _, p := range pyfmt.Split(w) {
					words[p] = true
				}
				continue
			}
			words[w] = true
		}
	}
	var c [2]int
	for w := range words {
		if v, ok := l.split[w]; ok {
			if v {
				c[0]++
			} else {
				c[1]++
			}
		} else if pyIsDigit(w) {
			c[1]++
		}
	}
	return c
}
