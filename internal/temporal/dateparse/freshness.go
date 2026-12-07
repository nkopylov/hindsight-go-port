package dateparse

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

const units = `century|decade|fortnight|year|month|week|day|hour|minute|second`

var (
	reQuantity      = temporal.RxCompile(`(?is)(?<![\d/.:])((?:[+-](?>\s*))?\d++[.,]?\d*+)\s*(` + units + `)\b`)
	reGluedQuantity = temporal.RxCompile(`(?i)\d\s*(?:` + units + `)\b`)
	reDayOfMonth    = temporal.RxCompile(`^\s*(\d{1,2})\s+(?=(?:in\s+)?\d+\s+month\b)`)
	reAgoIn         = temporal.RxCompile(`\b(?:ago|in)\b`)
	reIn            = temporal.RxCompile(`\bin\b`)
	reSpaces        = temporal.RxCompile(`\s+`)
	reNonWord       = temporal.RxCompile(`\W`)
	reUnitWord      = temporal.RxCompile(`^(?:` + units + `|ago|in|\d+|:|[ap]m)`)
)

func subEmpty(re *pyre.Regexp, s string) string {
	return re.Sub(s, 0, func(*pyre.Match) string { return "" })
}

func allWordsUnits(s string) bool {
	if reGluedQuantity.Search(subEmpty(reQuantity, s), 0) != nil {
		return false
	}
	s = reSpaces.Sub(pyfmt.Strip(s), 0, func(*pyre.Match) string { return " " })
	rs := []rune(s)
	last := 0
	words := []string{}
	for _, m := range reNonWord.FindIter(s, 0, -1) {
		words = append(words, string(rs[last:m.Start]))
		last = m.End
	}
	words = append(words, string(rs[last:]))
	for _, w := range words {
		if w != "" && reUnitWord.Search(w, 0) == nil {
			return false
		}
	}
	return true
}

// pyFloat parses a quantity matched by reQuantity: a decimal point or comma, digits of any script.
func pyFloat(s string) (float64, error) {
	var b strings.Builder
	for _, r := range strings.ReplaceAll(strings.ReplaceAll(s, ",", "."), " ", "") {
		if temporal.RxDigit(r) && r > 0x7f {
			b.WriteString(itoa(temporal.DecimalValue(string(r))))
			continue
		}
		b.WriteRune(r)
	}
	t := b.String()
	if pyfmt.Strip(t) != t {
		t = pyfmt.Strip(t)
	}
	return strconv.ParseFloat(t, 64)
}

type quantity struct {
	value    float64
	explicit bool
}

// relDelta moves the wall clock of t: years and months first, the day clamped to the month, then
// the rest as one duration.
func relDelta(t time.Time, years, months, days, hours, minutes, seconds float64) (time.Time, error) {
	if years != math.Trunc(years) || months != math.Trunc(months) {
		return time.Time{}, errValue
	}
	f := fieldsOf(t)
	total := (f.year*12 + f.month - 1) + int(years)*12 + int(months)
	if math.Abs(years) > 1e6 || math.Abs(months) > 1e7 {
		return time.Time{}, errValue
	}
	y, m := floorDiv(total, 12), total%12
	if m < 0 {
		m += 12
	}
	f.year, f.month = y, m+1
	if f.year < 1 || f.year > 9999 {
		return time.Time{}, errValue
	}
	f.day = min(f.day, daysIn(f.year, f.month))
	us := math.RoundToEven(days*86400e6 + hours*3600e6 + minutes*60e6 + seconds*1e6)
	dayCount := math.Floor(us / 86400e6)
	if math.Abs(dayCount) > 999999999 {
		return time.Time{}, errOverflow
	}
	rest := us - dayCount*86400e6
	base := time.Date(f.year, time.Month(f.month), f.day, f.hour, f.minute, f.second, f.micro*1000, time.UTC)
	if math.Abs(dayCount) > 4000000 {
		return time.Time{}, errOverflow
	}
	out := base.AddDate(0, 0, int(dayCount)).Add(time.Duration(rest) * time.Microsecond)
	if out.Year() < 1 || out.Year() > 9999 {
		return time.Time{}, errOverflow
	}
	return out, nil
}

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// parseFreshness reads s as a date relative to ref, e.g. "3 day ago"; false when it is not one.
func parseFreshness(s string, ref time.Time) (time.Time, string, bool) {
	s = stripBraces(s)
	s, tzOffset, hasTZ := temporal.PopTZOffset(s)
	day := 0
	if m := reDayOfMonth.Search(s, 0); m != nil {
		g, _ := m.Group(1)
		day = temporal.DecimalValue(g)
		s = string([]rune(s)[m.End:])
	}
	var tm *dtFields
	if f, err := timeParser(subEmpty(reAgoIn, subEmpty(reQuantity, s))); err == nil {
		tm = &f
	}
	now := ref
	if hasTZ && ref.Location() != pyfmt.Naive {
		now = ref.In(time.FixedZone("", tzOffset))
	}
	date, period, ok := freshnessDate(s, now)
	if !ok {
		return time.Time{}, "", false
	}
	if day != 0 {
		if period != "month" {
			return time.Time{}, "", false
		}
		f := fieldsOf(date)
		if day > daysIn(f.year, f.month) {
			return time.Time{}, "", false
		}
		f.day = day
		date = naiveTime(f)
		period = "day"
	}
	if tm != nil {
		f := fieldsOf(date)
		f.hour, f.minute, f.second, f.micro = tm.hour, tm.minute, tm.second, tm.micro
		date = naiveTime(f)
	}
	return date, period, true
}

func freshnessDate(s string, now time.Time) (time.Time, string, bool) {
	if !allWordsUnits(s) {
		return time.Time{}, "", false
	}
	ms := reQuantity.FindIter(s, 0, -1)
	if len(ms) == 0 {
		return time.Time{}, "", false
	}
	kw := map[string]quantity{}
	for _, m := range ms {
		num, _ := m.Group(1)
		unit, _ := m.Group(2)
		key := pyfmt.Lower(unit) + "s"
		if key == "centurys" {
			key = "centuries"
		}
		v, err := pyFloat(num)
		if err != nil {
			return time.Time{}, "", false
		}
		kw[key] = quantity{v, strings.HasPrefix(num, "+") || strings.HasPrefix(num, "-")}
	}
	period := "day"
	if _, ok := kw["days"]; !ok {
		for _, k := range []string{"weeks", "fortnights", "months", "years", "decades", "centuries"} {
			if _, ok := kw[k]; ok {
				period = map[string]string{"fortnights": "week", "decades": "year", "centuries": "year"}[k]
				if period == "" {
					period = strings.TrimSuffix(k, "s")
				}
				break
			}
		}
	}
	forward := reIn.Search(s, 0) != nil
	adj := map[string]float64{}
	for k, q := range kw {
		if q.explicit || forward {
			adj[k] = q.value
		} else {
			adj[k] = -q.value
		}
	}
	for _, fold := range []struct {
		unit   string
		factor float64
		base   string
	}{{"centuries", 100, "years"}, {"decades", 10, "years"}, {"fortnights", 2, "weeks"}} {
		if v, ok := adj[fold.unit]; ok {
			adj[fold.base] += fold.factor * v
			delete(adj, fold.unit)
		}
	}
	wall := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
	out, err := relDelta(wall, adj["years"], adj["months"], adj["days"]+7*adj["weeks"], adj["hours"], adj["minutes"], adj["seconds"])
	if err != nil {
		return time.Time{}, "", false
	}
	return naiveTime(fieldsOf(out)), period, true
}
