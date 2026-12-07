// Package temporal is the recall query analyzer: explicit period rules, the cheap no-signal
// rejection, dateparser language detection for en/ru/de, match scoring and the day window.
package temporal

import (
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// PeriodKind says what ExtractPeriod found.
type PeriodKind int

const (
	PeriodNone PeriodKind = iota
	PeriodNoConstraint
	PeriodWindow
)

// Period is the result of ExtractPeriod; Start and End are set for PeriodWindow.
type Period struct {
	Kind       PeriodKind
	Start, End time.Time
}

// PyError is a Python exception the analyzer would raise; Class is its type name.
type PyError struct{ Class, Msg string }

func (e *PyError) Error() string { return e.Class + ": " + e.Msg }

func errOverflow() error { return &PyError{"OverflowError", "date value out of range"} }

func rx(p string) *pyre.Regexp { return pyre.MustCompile("(?i)" + p) }

var (
	reYesterday    = rx(`\b(yesterday|ayer|ieri|hier|gestern|вчера)\b`)
	reBeforeYday   = rx(`\b(позавчера)\b`)
	reToday        = rx(`\b(today|hoy|oggi|aujourd\'?hui|heute|сегодня)\b`)
	reCoupleDays   = rx(`\b(a\s+)?couple\s+(of\s+)?days?\s+ago\b`)
	reFewDays      = rx(`\b(a\s+)?few\s+days?\s+ago\b`)
	reRuCoupleDays = rx(`\b(пару|пар[ыу]?)\s+дн(?:ей|я)\s+назад\b`)
	reRuFewDays    = rx(`\bнесколько\s+дней\s+назад\b`)
	reCoupleWeeks  = rx(`\b(a\s+)?couple\s+(of\s+)?weeks?\s+ago\b`)
	reFewWeeks     = rx(`\b(a\s+)?few\s+weeks?\s+ago\b`)
	reRuCoupleWks  = rx(`\b(пару|пар[ыу]?)\s+недель\s+назад\b`)
	reRuFewWeeks   = rx(`\bнесколько\s+недель\s+назад\b`)
	reCoupleMonths = rx(`\b(a\s+)?couple\s+(of\s+)?months?\s+ago\b`)
	reFewMonths    = rx(`\b(a\s+)?few\s+months?\s+ago\b`)
	reRuCoupleMons = rx(`\b(пару|пар[ыу]?)\s+месяцев\s+назад\b`)
	reRuFewMonths  = rx(`\bнесколько\s+месяцев\s+назад\b`)
	reLastWeek     = rx(`\b(last\s+week|la\s+semana\s+pasada|la\s+settimana\s+scorsa|la\s+semaine\s+derni[eè]re|letzte\s+woche` +
		`|(?:на\s+)?прошлой\s+неделе|прошлая\s+неделя)\b`)
	reLastMonth = rx(`\b(last\s+month|el\s+mes\s+pasado|il\s+mese\s+scorso|le\s+mois\s+dernier|letzten?\s+monat` +
		`|(?:в\s+)?прошлом\s+месяце|прошлый\s+месяц)\b`)
	reLastYear = rx(`\b(last\s+year|el\s+a[ñn]o\s+pasado|l\'anno\s+scorso|l\'ann[ée]e\s+derni[eè]re|letztes?\s+jahr` +
		`|(?:в\s+)?прошлом\s+году|прошлый\s+год)\b`)
	reLastWeekend = rx(`\b(last\s+weekend|el\s+fin\s+de\s+semana\s+pasado|lo\s+scorso\s+fine\s+settimana|le\s+week-?end\s+dernier` +
		`|letztes?\s+wochenende|(?:на\s+|в\s+)?прошлых?\s+выходных|прошлые\s+выходные)\b`)
	reYearOnly = rx(`\b(?:in|during|throughout|year|en|durante|a[nñ]o|nel|anno|dans|pendant|ann[ée]e|im|w[äa]hrend|jahr|в)\s+` +
		`(?P<year>\d{4})\b(?![-/.]\d)`)
)

var monthPatterns = []string{
	"january|enero|gennaio|janvier|januar|январ[ьяе]",
	"february|febrero|febbraio|f[ée]vrier|februar|феврал[ьяе]",
	"march|marzo|mars|m[äa]rz|март[ае]?",
	"april|abril|aprile|avril|апрел[ьяе]",
	"may|mayo|maggio|mai|ма[йяе]",
	"june|junio|giugno|juin|juni|июн[ьяе]",
	"july|julio|luglio|juillet|juli|июл[ьяе]",
	"august|agosto|ao[uû]t|август[ае]?",
	"september|septiembre|settembre|septembre|сентябр[ьяе]",
	"october|octubre|ottobre|octobre|oktober|октябр[ьяе]",
	"november|noviembre|novembre|ноябр[ьяе]",
	"december|diciembre|dicembre|d[ée]cembre|dezember|декабр[ьяе]",
}

type monthRule struct{ dayFirst, monthYear *pyre.Regexp }

var monthRules = func() []monthRule {
	out := make([]monthRule, len(monthPatterns))
	for i, p := range monthPatterns {
		out[i] = monthRule{rx(`\b\d{1,2}\s+(` + p + `)\b`), rx(`\b(` + p + `)\s+(\d{4})\b`)}
	}
	return out
}()

func isCJK(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }

// HasCJK reports a character in U+4E00..U+9FFF, the test that routes a query to the Chinese rules.
func HasCJK(s string) bool {
	for _, r := range s {
		if isCJK(r) {
			return true
		}
	}
	return false
}

func found(re *pyre.Regexp, s string) bool { return re.Search(s, 0) != nil }

func dayStart(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func dayEnd(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 999999000, t.Location())
}

func window(start, end time.Time) Period {
	return Period{Kind: PeriodWindow, Start: dayStart(start), End: dayEnd(end)}
}

func minusDays(t time.Time, days int) (time.Time, error) {
	r := t.AddDate(0, 0, -days)
	if r.Year() < 1 {
		return time.Time{}, errOverflow()
	}
	return r, nil
}

func plusDays(t time.Time, days int) (time.Time, error) {
	r := t.AddDate(0, 0, days)
	if r.Year() > 9999 {
		return time.Time{}, errOverflow()
	}
	return r, nil
}

func naiveDate(year int, month time.Month, day int) (time.Time, error) {
	if year < 1 || year > 9999 {
		return time.Time{}, &PyError{"ValueError", "year " + itoa(year) + " is out of range"}
	}
	return time.Date(year, month, day, 0, 0, 0, 0, naive), nil
}

func ago(ref time.Time, from, to int) (Period, error) {
	s, err := minusDays(ref, from)
	if err != nil {
		return Period{}, err
	}
	e, err := minusDays(ref, to)
	if err != nil {
		return Period{}, err
	}
	return window(s, e), nil
}

func weekday(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

// ExtractPeriod applies the non-Chinese explicit period rules to query, first match wins. The
// query is NFKC-normalized here; the analyzer lowercases it before the call. The Chinese rules a
// CJK query would try first are not ported (P3-D2).
func ExtractPeriod(query string, ref time.Time) (Period, error) {
	q := norm.NFKC.String(query)
	ranges := []struct {
		re       *pyre.Regexp
		from, to int
	}{
		{reCoupleDays, 3, 1}, {reFewDays, 5, 2}, {reRuCoupleDays, 3, 1}, {reRuFewDays, 5, 2},
		{reCoupleWeeks, 21, 7}, {reFewWeeks, 35, 14}, {reRuCoupleWks, 21, 7}, {reRuFewWeeks, 35, 14},
		{reCoupleMonths, 90, 30}, {reFewMonths, 150, 60}, {reRuCoupleMons, 90, 30}, {reRuFewMonths, 150, 60},
	}
	switch {
	case found(reYesterday, q):
		return ago(ref, 1, 1)
	case found(reBeforeYday, q):
		return ago(ref, 2, 2)
	case found(reToday, q):
		return window(ref, ref), nil
	}
	for _, r := range ranges {
		if found(r.re, q) {
			return ago(ref, r.from, r.to)
		}
	}
	if found(reLastWeek, q) {
		start, err := minusDays(ref, weekday(ref)+7)
		if err != nil {
			return Period{}, err
		}
		end, err := plusDays(start, 6)
		if err != nil {
			return Period{}, err
		}
		return window(start, end), nil
	}
	if found(reLastMonth, q) {
		first := time.Date(ref.Year(), ref.Month(), 1, ref.Hour(), ref.Minute(), ref.Second(), ref.Nanosecond(), ref.Location())
		end, err := minusDays(first, 1)
		if err != nil {
			return Period{}, err
		}
		start := time.Date(end.Year(), end.Month(), 1, end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), end.Location())
		return window(start, end), nil
	}
	if found(reLastYear, q) {
		start, err := naiveDate(ref.Year()-1, time.January, 1)
		if err != nil {
			return Period{}, err
		}
		end, _ := naiveDate(ref.Year()-1, time.December, 31)
		return window(start, end), nil
	}
	if found(reLastWeekend, q) {
		back := (weekday(ref) + 2) % 7
		if back <= 1 {
			back += 7
		}
		sat, err := minusDays(ref, back)
		if err != nil {
			return Period{}, err
		}
		sun, err := plusDays(sat, 1)
		if err != nil {
			return Period{}, err
		}
		return window(sat, sun), nil
	}
	for i, m := range monthRules {
		if found(m.dayFirst, q) {
			continue
		}
		match := m.monthYear.Search(q, 0)
		if match == nil {
			continue
		}
		y, _ := match.Group(2)
		year := decimalValue(y)
		if year < 1 {
			return Period{Kind: PeriodNoConstraint}, nil
		}
		month := time.Month(i + 1)
		start := time.Date(year, month, 1, 0, 0, 0, 0, naive)
		return window(start, start.AddDate(0, 1, -1)), nil
	}
	if m := reYearOnly.Search(q, 0); m != nil {
		g, _ := reYearOnly.GroupIndex("year")
		y, _ := m.Group(g)
		year := decimalValue(y)
		if max(1, ref.Year()-120) <= year && year <= ref.Year()+20 {
			start, err := naiveDate(year, time.January, 1)
			if err != nil {
				return Period{}, err
			}
			end, _ := naiveDate(year, time.December, 31)
			return window(start, end), nil
		}
	}
	return Period{}, nil
}
