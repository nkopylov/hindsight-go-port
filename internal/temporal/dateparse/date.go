package dateparse

import (
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

var (
	reSanitizeSkip     = temporal.RxCompile("(?m)\t|\n|\r|\u00bb|,\\s\u0432\\b|\u200e|\u00b7|\u200f|\u064e|\u064f")
	reSanitizeRussian  = temporal.RxCompile("(?i)([\\W\\d])\u0433\\.")
	reSanitizeCroatian = temporal.RxCompile(`(?i)(?<!\d)(\d+)\.\s?(\d+)\.\s?(\d+)\.( u)?`)
	reSanitizePeriod   = temporal.RxCompile(`(?<=[^0-9\s])\.`)
	reRomanYear        = temporal.RxCompile(`\bM{1,3}(?:CM|CD|D?C{0,4})(?:XC|XL|L?X{0,4})(?:IX|IV|V?I{0,4})\b`)
	reFourDigits       = temporal.RxCompile(`\d{4}`)
	reCopyright        = temporal.RxCompile(`(?i)(?:©|\(c\)|\bcopyright)\s*$`)
	reDecimalComma     = temporal.RxCompile(`(?i)(?<=\d:\d{2}:\d{2}),(?=(\d{3,})(\s*[ap]\.?m\b)?)`)
	reSanitizeOn       = temporal.RxCompile(`^.*?on:\s+(.*)`)
	reApostrophe       = temporal.RxCompile("\u2019|\u02bc|\u02bb|\u055a|\ua78c|\u2032|\u2035|\u02b9|\uff07")
	reDash             = temporal.RxCompile("\u058a|\u05be|\u1400|\u1806|\u2010|\u2011|\u2012|\u2013|\u2014|\u2015|\u2053|\u207b|\u208b|\u2212|\u2e17|\u2e1a|\u2e3a|\u2e3b|\u2e40|\u2e5d|\u301c|\u3030|\u30a0|\ufe31|\ufe32|\ufe58|\ufe63|\uff0d|\U00010d6e|\U00010ead")
	reTrimSpaces       = temporal.RxCompile(`^\s+(\S.*?)\s+$`)
	reQuarter          = temporal.RxCompile(`(?i)\s*(?:((?:19|20)\d\d)[-\s]?Q0?([1-4])|Q0?([1-4])[-\s]?((?:19|20)\d\d))\s*`)
	reTimestamp        = temporal.RxCompile(`^(\d{10})(\d{3})?(\d{3})?(?![^.])`)
)

func sub(re *pyre.Regexp, s string, f func(*pyre.Match) string) string { return re.Sub(s, 0, f) }

func group(m *pyre.Match, i int) string {
	g, _ := m.Group(i)
	return g
}

var romanValues = map[rune]int{'M': 1000, 'D': 500, 'C': 100, 'L': 50, 'X': 10, 'V': 5, 'I': 1}

func romanToInt(s string) int {
	rs := []rune(s)
	n := 0
	for i, r := range rs {
		v := romanValues[r]
		if i+1 < len(rs) && v < romanValues[rs[i+1]] {
			n -= v
		} else {
			n += v
		}
	}
	return n
}

func isShortRomanYear(s string) bool {
	n := pyfmt.Len(s)
	return n >= 3 && n < 5 && !strings.HasPrefix(s, "MMM")
}

func sanitizeSpaces(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = sub(reSpaces, s, func(*pyre.Match) string { return " " })
	return sub(reTrimSpaces, s, func(m *pyre.Match) string { return group(m, 1) })
}

func sanitizeDate(s string) string {
	s = sub(reSanitizeSkip, s, func(*pyre.Match) string { return " " })
	s = sub(reSanitizeRussian, s, func(m *pyre.Match) string { return group(m, 1) + " " })
	s = sub(reSanitizeCroatian, s, func(m *pyre.Match) string {
		return group(m, 1) + "." + group(m, 2) + "." + group(m, 3) + " "
	})
	s = sanitizeSpaces(s)
	s = sub(reSanitizePeriod, s, func(*pyre.Match) string { return "" })
	rs := []rune(s)
	s = sub(reRomanYear, s, func(m *pyre.Match) string {
		n := m.Text()
		if pyfmt.Len(n) >= 5 || isShortRomanYear(n) && reCopyright.Search(string(rs[max(0, m.Start-10):m.Start]), 0) != nil {
			return itoa(romanToInt(n))
		}
		return n
	})
	yearEnd := pyfmt.Len(s)
	if m := reFourDigits.Search(s, 0); m != nil {
		yearEnd = m.End
	}
	s = sub(reDecimalComma, s, func(m *pyre.Match) string {
		_, pm := m.Group(2)
		if pyfmt.Len(group(m, 1)) == 4 && !pm && yearEnd > m.Start {
			return ","
		}
		return "."
	})
	s = sub(reSanitizeOn, s, func(m *pyre.Match) string { return group(m, 1) })
	s = strings.TrimRight(s, ":")
	s = sub(reApostrophe, s, func(*pyre.Match) string { return "'" })
	s = sub(reDash, s, func(*pyre.Match) string { return "-" })
	return pyfmt.Strip(s)
}

func replaceQuarter(s string, ref time.Time) (string, bool) {
	m := reQuarter.Search(s, 0)
	if m == nil || m.Start != 0 || m.End != pyfmt.Len(s) {
		return "", false
	}
	year := group(m, 1)
	if year == "" {
		year = group(m, 4)
	}
	q := group(m, 2)
	if q == "" {
		q = group(m, 3)
	}
	month := 3*temporal.DecimalValue(q) - 2 + (int(ref.Month())-1)%3
	ms := itoa(month)
	if month < 10 {
		ms = "0" + ms
	}
	return year + "-" + ms, true
}

type dateData struct {
	date    *time.Time
	period  string
	hasYear bool
}

var validPeriods = map[string]bool{"time": true, "day": true, "week": true, "month": true, "year": true}

// enParser parses English relative to ref, preferring the past.
type enParser struct{ ref time.Time }

var en = func() *Locale { return locales["en"] }

func (p enParser) getDateData(s string) dateData {
	s = sanitizeDate(s)
	q, isQuarter := replaceQuarter(s, p.ref)
	if isQuarter {
		s = q
	}
	d := p.parseApplicable(s)
	if d == nil {
		d = p.parseShortRomanYear(s)
	}
	if d == nil {
		return dateData{period: "day"}
	}
	if isQuarter {
		d.period = "quarter"
	}
	return *d
}

func (p enParser) applicable(s string) bool {
	if en().isApplicable(s) {
		return true
	}
	stripped, _, ok := temporal.PopTZOffset(s)
	return ok && stripped != s && en().isApplicable(stripped)
}

func (p enParser) parseApplicable(s string) *dateData {
	if !p.applicable(s) {
		return nil
	}
	failed := map[string]bool{}
	if d, ok := p.parseTranslation(s, 0, failed); ok {
		return d
	}
	for alt := 1; ; alt++ {
		tr, ok := en().translate(s, alt)
		if !ok {
			return nil
		}
		tr = replacePartOfDay(tr)
		if failed[tr] {
			continue
		}
		if d := p.parseTranslated(s, tr); d != nil {
			return d
		}
		failed[tr] = true
	}
}

func (p enParser) parseTranslation(s string, alt int, failed map[string]bool) (*dateData, bool) {
	tr, _ := en().translate(s, alt)
	tr = replacePartOfDay(tr)
	if d := p.parseTranslated(s, tr); d != nil {
		return d, true
	}
	failed[tr] = true
	return nil, false
}

// parseTranslated tries a timestamp, then a relative date, then an absolute one.
func (p enParser) parseTranslated(s, tr string) *dateData {
	if d, ok := timestamp(s); ok {
		return &dateData{date: &d, period: "day", hasYear: true}
	}
	if d, period, ok := parseFreshness(tr, p.ref); ok && validPeriods[period] {
		return &dateData{date: &d, period: period, hasYear: true}
	}
	if d, period, hasYear, err := parseAbsolute(tr, p.ref, en().dateOrder); err == nil && validPeriods[period] {
		return &dateData{date: &d, period: period, hasYear: hasYear}
	}
	return nil
}

// timestamp reads a Unix timestamp at UTC, not at the local timezone (P3-D3).
func timestamp(s string) (time.Time, bool) {
	m := reTimestamp.Search(s, 0)
	if m == nil {
		return time.Time{}, false
	}
	sec := temporal.DecimalValue(group(m, 1))
	micro := temporal.DecimalValue(group(m, 2))*1000 + temporal.DecimalValue(group(m, 3))
	t := time.Unix(int64(sec), 0).UTC()
	return naiveTime(dtFields{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second(), micro}), true
}

func (p enParser) parseShortRomanYear(s string) *dateData {
	var ms []*pyre.Match
	for _, m := range reRomanYear.FindIter(s, 0, -1) {
		if isShortRomanYear(m.Text()) {
			ms = append(ms, m)
		}
	}
	if len(ms) != 1 {
		return nil
	}
	rs := []rune(s)
	rest := string(rs[:ms[0].Start]) + " " + string(rs[ms[0].End:])
	d := p.parseApplicable(rest)
	if d == nil || d.hasYear {
		return nil
	}
	found := false
	for _, w := range pyfmt.Split(en().translateText(rest)) {
		for _, mn := range monthNames {
			if w == mn {
				found = true
			}
		}
	}
	if !found {
		return nil
	}
	return p.parseApplicable(string(rs[:ms[0].Start]) + itoa(romanToInt(ms[0].Text())) + string(rs[ms[0].End:]))
}

var (
	rePartOfDay      = temporal.RxCompile(`(?<!\S)(early_morning|morning|afternoon|evening|night)(?!\S)`)
	reTimeInRest     = temporal.RxCompile(`\d\s*(?::|(?:am|pm)(?!\S))`)
	reTrailingNumber = temporal.RxCompile(`(?<![\d:/.-])((?<!\d\s*)(?:january|february|march|april|may|june|july|august|september|october|november|december)\s+)?(\d{1,2})(:\d{2})?\s*$`)
)

var partTimes = map[string]string{"early_morning": "03:00:00", "morning": "09:00:00", "afternoon": "15:00:00", "evening": "18:00:00", "night": "20:00:00"}

// replacePartOfDay turns a part of day, e.g. "evening", into the time it stands for.
func replacePartOfDay(tr string) string {
	m := rePartOfDay.Search(tr, 0)
	if m == nil {
		return tr
	}
	part := group(m, 1)
	rs := []rune(tr)
	before, after := string(rs[:m.Start]), string(rs[m.End:])
	if n := reTrailingNumber.Search(before, 0); n != nil {
		if _, month := n.Group(1); !month {
			hour := temporal.DecimalValue(group(n, 2))
			if hour > 12 {
				return tr
			}
			minutes := group(n, 3)
			if minutes == "" {
				minutes = ":00"
			}
			mer := "pm"
			if part == "early_morning" || part == "morning" || part == "night" && !(6 <= hour && hour <= 11) {
				mer = "am"
			}
			return string([]rune(before)[:n.Start]) + itoa(hour) + minutes + " " + mer + " " + after
		}
	}
	rest := before + " " + after
	if pyfmt.Strip(rest) == "" {
		return tr
	}
	if reTimeInRest.Search(rest, 0) != nil {
		return rest
	}
	return rest + " " + partTimes[part]
}
