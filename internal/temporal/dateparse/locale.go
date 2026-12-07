package dateparse

import (
	_ "embed"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

//go:embed locales.json
var localesJSON []byte

type localeData struct {
	DateOrder             string              `json:"date_order"`
	Skip                  []string            `json:"skip"`
	Dictionary            [][2]*string        `json:"dictionary"`
	Meanings              map[string][]string `json:"meanings"`
	WeekdayMonthConflicts map[string]string   `json:"weekday_month_conflicts"`
	MonthTranslations     []string            `json:"month_translations"`
	RelativeStrings       []string            `json:"relative_strings"`
	RelativeTranslations  [][2]string         `json:"relative_translations"`
}

var data = func() (d struct {
	Locales map[string]localeData `json:"locales"`
	TZNames string                `json:"tz_names"`
}) {
	if err := json.Unmarshal(localesJSON, &d); err != nil {
		panic(err)
	}
	return d
}()

// punctuation is what a word can be written next to and still be looked up.
const punctuation = "()\"'{}[],.،"

var weekdays = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}

var weekdayModifiers = []string{"last", "this", "next"}

var weekdayModifierEntries = func() map[string]bool {
	m := map[string]bool{}
	for _, mod := range weekdayModifiers {
		for _, w := range weekdays {
			m[mod+" "+w] = true
		}
	}
	return m
}()

var capturing = map[string]bool{"+": true, ":": true, ".": true, " ": true, "-": true, "/": true}

type relTranslation struct {
	re   *pyre.Regexp
	repl string
}

type dictionary struct {
	words      map[string]*string
	meanings   map[string][]string
	conflicts  map[string]string
	months     map[string]bool
	splitRel   *pyre.Regexp
	matchRel   *pyre.Regexp
	relatives  []relTranslation
	knownWords *temporal.Locale
}

func (d *dictionary) has(w string) bool {
	if w == "t" {
		return true
	}
	_, ok := d.words[w]
	return ok
}

// get returns the translation of w; "" is a word that translates to nothing.
func (d *dictionary) get(w string) string {
	if v := d.words[w]; v != nil && w != "t" {
		return *v
	}
	return ""
}

// Locale is the en, ru or de search locale, with Unicode normalization on.
type Locale struct {
	code      string
	dateOrder string
	skip      map[string]bool
	shared    *temporal.Locale
	dict      *dictionary
}

var locales = func() map[string]*Locale {
	out := map[string]*Locale{}
	for code, d := range data.Locales {
		out[code] = newLocale(code, d)
	}
	return out
}()

func newLocale(code string, d localeData) *Locale {
	shared := temporal.NewLocale(code)
	dict := &dictionary{
		words:      map[string]*string{},
		meanings:   d.Meanings,
		conflicts:  d.WeekdayMonthConflicts,
		months:     map[string]bool{},
		knownWords: shared,
	}
	for _, kv := range d.Dictionary {
		dict.words[*kv[0]] = kv[1]
	}
	for _, m := range d.MonthTranslations {
		dict.months[m] = true
	}
	group := strings.Join(d.RelativeStrings, "|")
	dict.splitRel = temporal.RxCompile(`(?i)(?<=(?:\A|\W|_))(` + group + `)(?=(?:\Z|\W|_))`)
	dict.matchRel = temporal.RxCompile(`(?i)^(` + group + `)$`)
	for _, rt := range d.RelativeTranslations {
		dict.relatives = append(dict.relatives, relTranslation{temporal.RxCompile("(?i)" + rt[0]), rt[1]})
	}
	l := &Locale{code: code, dateOrder: d.DateOrder, skip: map[string]bool{}, shared: shared, dict: dict}
	for _, s := range d.Skip {
		l.skip[pyfmt.Lower(s)] = true
	}
	return l
}

// split keeps relative expressions whole and splits the rest by known words.
func (d *dictionary) split(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, tok := range rxSplit(d.splitRel, s) {
		if tok == "" {
			continue
		}
		if d.matchRel.Search(tok, 0) != nil {
			out = append(out, tok)
			continue
		}
		for _, t := range d.knownWords.SplitKnownWords(tok) {
			if t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

// rxSplit splits s at a pattern with one capturing group that never matches empty, keeping the
// groups.
func rxSplit(re *pyre.Regexp, s string) []string {
	rs := []rune(s)
	var out []string
	last := 0
	for _, m := range re.FindIter(s, 0, -1) {
		out = append(out, string(rs[last:m.Start]))
		g, _ := m.Group(1)
		out = append(out, g)
		last = m.End
	}
	return append(out, string(rs[last:]))
}

func (d *dictionary) isKnownToken(tok string) bool {
	return temporal.PyIsDigit(tok) || d.matchRel.Search(tok, 0) != nil || d.has(tok)
}

func (d *dictionary) areTokensValid(tokens []string) bool {
	onlyKeep := true
	for _, t := range tokens {
		if !capturing[t] {
			onlyKeep = false
		}
	}
	if onlyKeep {
		return false
	}
	for _, t := range tokens {
		if !d.isKnownToken(t) {
			return false
		}
	}
	return true
}

func (d *dictionary) meaningsOf(w string) []string {
	def := d.get(w)
	if def == "" {
		return nil
	}
	out := []string{def}
	for _, m := range d.meanings[w] {
		if m != def {
			out = append(out, m)
		}
	}
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }

func isDecimalRune(r rune) bool { return unicode.Is(unicode.Nd, r) }

// translateNumerals turns decimal digits of other scripts into ASCII.
func translateNumerals(s string) string {
	rs := []rune(s)
	var b strings.Builder
	for i := 0; i < len(rs); {
		if !temporal.RxDigit(rs[i]) {
			b.WriteRune(rs[i])
			i++
			continue
		}
		j := i
		for j < len(rs) && temporal.RxDigit(rs[j]) {
			j++
		}
		run := rs[i:j]
		decimal, ascii := true, true
		for _, r := range run {
			if !isDecimalRune(r) {
				decimal = false
			}
			if r >= 0x80 {
				ascii = false
			}
		}
		if decimal && !ascii {
			for _, r := range run {
				b.WriteString(itoa(temporal.DecimalValue(string(r))))
			}
		} else {
			b.WriteString(string(run))
		}
		i = j
	}
	return b.String()
}

func (l *Locale) prepare(s string) []string {
	s = translateNumerals(s)
	s = temporal.NormalizeUnicode(s)
	s = l.shared.Simplify(s)
	return l.dict.split(s)
}

func (l *Locale) isApplicable(s string) bool { return l.dict.areTokensValid(l.prepare(s)) }

const maxTranslations = 16

// translate returns the English of s for one reading of its ambiguous words; false when there is
// no such reading.
func (l *Locale) translate(s string, alternative int) (string, bool) {
	if alternative >= maxTranslations {
		return "", false
	}
	d := l.dict
	tokens := l.prepare(s)
	type ambiguous struct {
		i        int
		meanings []string
	}
	var amb []ambiguous
	hasMonth := false
	for _, t := range tokens {
		w := pyfmt.Lower(t)
		if _, conflict := d.conflicts[w]; d.months[w] && !conflict {
			hasMonth = true
		}
	}
	for i, t := range tokens {
		w := pyfmt.Lower(t)
		done := false
		for _, rt := range d.relatives {
			if m := rt.re.Search(w, 0); m != nil && m.Start == 0 {
				g := ""
				for k := 1; k <= m.NumGroups(); k++ {
					if v, ok := m.Group(k); ok {
						g = v
						break
					}
				}
				tokens[i] = strings.ReplaceAll(rt.repl, `\1`, g)
				done = true
				break
			}
		}
		if done {
			continue
		}
		if c, ok := d.conflicts[w]; hasMonth && ok {
			tokens[i] = c
		} else if d.has(w) {
			tokens[i] = d.get(w)
			if ms := d.meaningsOf(w); len(ms) > 1 {
				amb = append(amb, ambiguous{i, ms})
			}
		}
	}
	if alternative > 0 {
		combo := alternative
		total := 1
		for _, a := range amb {
			total *= len(a.meanings)
		}
		if combo >= total {
			return "", false
		}
		for k := len(amb) - 1; k >= 0; k-- {
			n := len(amb[k].meanings)
			tokens[amb[k].i] = amb[k].meanings[combo%n]
			combo /= n
		}
	}
	if slices.Contains(tokens, "in") {
		tokens = clearFutureWords(tokens)
	}
	var filtered []string
	trailing := 0
	for i := 0; i < len(tokens); {
		tok := tokens[i]
		if tok == "" {
			next := 0
			for j := i + 1; j < len(tokens) && tokens[j] == " "; j++ {
				next++
			}
			if trailing > 0 && next > 0 {
				if next > trailing {
					for range next - trailing {
						filtered = append(filtered, " ")
					}
					trailing = next
				}
				i += next + 1
				continue
			}
			i++
			continue
		}
		filtered = append(filtered, tok)
		if tok == " " {
			trailing++
		} else {
			trailing = 0
		}
		i++
	}
	return join(filtered, " "), true
}

func (l *Locale) translateText(s string) string {
	out, _ := l.translate(s, 0)
	return out
}

var freshnessWords = map[string]bool{
	"century": true, "decade": true, "fortnight": true, "day": true, "week": true, "month": true,
	"year": true, "hour": true, "minute": true, "second": true,
}

func clearFutureWords(words []string) []string {
	for _, w := range words {
		if w != "" && freshnessWords[strings.Trim(w, punctuation)] {
			return words
		}
	}
	words[slices.Index(words, "in")] = ""
	return words
}

func join(tokens []string, sep string) string {
	if len(tokens) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(tokens[0])
	for i := 1; i < len(tokens); i++ {
		if !capturing[tokens[i-1]] && !capturing[tokens[i]] {
			b.WriteString(sep)
		}
		b.WriteString(tokens[i])
	}
	return b.String()
}
