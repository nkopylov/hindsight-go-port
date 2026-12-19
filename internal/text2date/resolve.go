package text2date

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// DateRange is resolve.DateRange: whole days, both ends included; 0 is an open end.
type DateRange struct{ Start, End Date }

var (
	units    = []string{"day", "week", "month", "quarter", "year"}
	months   = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	weekdays = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	quarters = []string{"q1", "q2", "q3", "q4"}
	seasons  = map[string]int{"spring": 3, "summer": 6, "autumn": 9, "winter": 12}
	mods     = []string{"early", "mid", "late", "h1", "h2", "around"}
)

const maxN = 10_000

//go:embed holidays.json
var holidaysJSON []byte

// lunar is resolve.LUNAR: holiday -> year -> [start, end].
var lunar = func() map[string]map[string][2]string {
	var m map[string]map[string][2]string
	if err := json.Unmarshal(holidaysJSON, &m); err != nil {
		panic(err)
	}
	return m
}()

func isHoliday(tok string) bool {
	_, ok := lunar[tok]
	return ok || tok == "easter" || tok == "thanksgiving"
}

// fuzzy is resolve.FUZZY: days back from today for (start, end); -1 is open.
var fuzzy = map[string][2]int{
	"couple day":   {3, 1},
	"few day":      {5, 2},
	"couple week":  {21, 7},
	"few week":     {35, 14},
	"couple month": {90, 30},
	"few month":    {150, 60},
	"couple year":  {3 * 365, 365},
	"few year":     {5 * 365, 2 * 365},
	"recent":       {30, 0},
	"otherday":     {7, 1},
	"while":        {180, 30},
	"longago":      {-1, 365},
}

// UnknownZoneError is ZoneInfoNotFoundError for a tz name.
type UnknownZoneError struct{ Name string }

func (e *UnknownZoneError) Error() string {
	return fmt.Sprintf("No time zone found with key %s", e.Name)
}

// loadZone is ZoneInfo(tz) for IANA names; Go's own "Local" and "" are not zone keys.
func loadZone(tz string) (*time.Location, error) {
	if tz == "" || tz == "Local" {
		return nil, &UnknownZoneError{tz}
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, &UnknownZoneError{tz}
	}
	return loc, nil
}

// Resolve is resolve.resolve: the date ranges of one meaning-code line, read on the calendar day
// of anchor in tz. An unreadable line gives none; an unknown tz is an error.
func Resolve(code string, anchor time.Time, tz string) ([]DateRange, error) {
	loc, err := loadZone(tz)
	if err != nil {
		return nil, err
	}
	return resolveOn(code, FromTime(anchor.In(loc)), isSouthern(tz)), nil
}

func resolveOn(code string, today Date, south bool) (out []DateRange) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(unreadable); !ok {
				panic(r)
			}
			out = nil
		}
	}()
	return line{today: today, south: south}.read(code)
}

type line struct {
	today Date
	south bool
}

func (l line) read(code string) []DateRange {
	tokens := pyfmt.Split(strings.ReplaceAll(code, ";", " ; "))
	if len(tokens) == 1 && tokens[0] == "none" {
		return nil
	}
	var ranges []DateRange
	var part []string
	for _, t := range append(tokens, ";") {
		if t != ";" {
			part = append(part, t)
			continue
		}
		if len(part) == 0 {
			fail("empty range")
		}
		ranges = append(ranges, l.rangeOf(part))
		part = nil
	}
	return ranges
}

func (l line) rangeOf(t []string) DateRange {
	if i := slices.Index(t, ".."); i >= 0 {
		var start, end Date
		if i > 0 {
			start, _ = l.period(t[:i])
		}
		if i+1 < len(t) {
			_, end = l.period(t[i+1:])
		}
		if start != 0 && end != 0 && start > end && i == 1 && isSel(t[0]) {
			start, _ = l.cycle(t[0], -1)
		}
		if start == 0 && end == 0 {
			fail("both ends open")
		}
		if start != 0 && end != 0 && start > end {
			fail("start after end")
		}
		return DateRange{start, end}
	}
	if t[0] == "before" {
		s, _ := l.period(t[1:])
		return DateRange{0, s.add(-1)}
	}
	if t[0] == "after" {
		_, e := l.period(t[1:])
		return DateRange{e.add(1), 0}
	}
	if (t[0] == "last" || t[0] == "next") && len(t) == 3 {
		n := parseN(t[1], false)
		if t[0] == "last" {
			n = -n
		}
		moved := shift(l.today, t[2], n)
		return DateRange{min(moved, l.today), max(moved, l.today)}
	}
	if f, ok := fuzzy[strings.Join(t, " ")]; ok {
		var start Date
		if f[0] >= 0 {
			start = l.today.add(-f[0])
		}
		return DateRange{start, l.today.add(-f[1])}
	}
	s, e := l.period(t)
	return DateRange{s, e}
}

func (l line) period(t []string) (Date, Date) {
	if len(t) > 0 && slices.Contains(mods, t[0]) {
		s, e := l.base(t[1:])
		return modify(t[0], s, e)
	}
	return l.base(t)
}

func (l line) base(t []string) (Date, Date) {
	switch {
	case len(t) == 1 && t[0] == "now":
		return l.today, l.today
	case len(t) == 2 && slices.Contains(units, t[0]) && isN(t[1]):
		return unitSpan(l.today, t[0], parseN(t[1], true))
	case len(t) == 1:
		return l.absolute(t[0])
	case len(t) == 2 && isSel(t[0]) && isN(t[1]):
		return l.cycle(t[0], parseN(t[1], true))
	case len(t) == 4 && t[0] == "month" && t[2] == "day" && digitsIn(t[3], 1, 2):
		first, _ := unitSpan(l.today, "month", parseN(t[1], true))
		y, m, _ := first.ymd()
		d := mkDate(y, m, decimal(t[3]))
		return d, d
	case len(t) == 3 && (t[0] == "year" || t[0] == "week"):
		s, e := unitSpan(l.today, t[0], parseN(t[1], true))
		return l.within(s, e, t[0], t[2])
	case len(t) == 2 && digitsIn(t[0], 4, 4):
		s, e := l.absolute(t[0])
		return l.within(s, e, "year", t[1])
	}
	fail("%s", strings.Join(t, " "))
	return 0, 0
}

func (l line) absolute(tok string) (Date, Date) {
	if isSel(tok) {
		return l.cycle(tok, 0)
	}
	r := []rune(tok)
	if len(r) == 5 && allDigits(r[:3]) && string(r[3:]) == "0s" {
		y := decimal(string(r[:3])) * 10
		return mkDate(y, 1, 1), mkDate(y+9, 12, 31)
	}
	if len(r) == 7 && r[0] == '*' && r[1] == '-' && r[4] == '-' && allDigits(r[2:4]) && allDigits(r[5:7]) {
		month, day := decimal(string(r[2:4])), decimal(string(r[5:7]))
		ty := l.today.year()
		for y := ty; y > ty-9; y-- {
			if y < 1 || month < 1 || month > 12 || day < 1 || day > daysIn(y, month) {
				continue
			}
			if d := mkDate(y, month, day); d <= l.today {
				return d, d
			}
		}
		fail("%s", tok)
	}
	ys, ms, ds, ok := isoParts(r)
	if !ok {
		fail("%s", tok)
	}
	y := decimal(ys)
	var month, day int
	if ms != "" {
		month = decimal(ms)
	}
	if ds != "" {
		day = decimal(ds)
	}
	if day != 0 {
		d := mkDate(y, month, day)
		return d, d
	}
	if month != 0 {
		return monthSpan(y, month)
	}
	return mkDate(y, 1, 1), mkDate(y, 12, 31)
}

// isoParts is resolve._ISO, (\d{4})(?:-(\d{2})(?:-(\d{2}))?)?$, with re.match.
func isoParts(r []rune) (y, m, d string, ok bool) {
	if len(r) < 4 || !allDigits(r[:4]) {
		return "", "", "", false
	}
	y, i := string(r[:4]), 4
	if i+3 <= len(r) && r[i] == '-' && allDigits(r[i+1:i+3]) {
		m, i = string(r[i+1:i+3]), i+3
		if i+3 <= len(r) && r[i] == '-' && allDigits(r[i+1:i+3]) {
			d, i = string(r[i+1:i+3]), i+3
		}
	}
	return y, m, d, i == len(r)
}

// cycle is _Line.cycle: the latest sel already started, then n cycles on.
func (l line) cycle(sel string, n int) (Date, Date) {
	if wd := slices.Index(weekdays, sel); wd >= 0 {
		back := ((l.today.weekday()-wd)%7 + 7) % 7
		if back == 0 {
			back = 7
		}
		d := l.today.add(-back).add(7 * n)
		return d, d
	}
	if sel == "weekend" {
		monday := l.today.add(-l.today.weekday())
		sat := monday.add(5)
		if sat > l.today {
			sat = sat.add(-7)
		}
		sat = sat.add(7 * n)
		return sat, sat.add(1)
	}
	year := l.today.year()
	if s, _ := l.inYear(sel, year); s > l.today {
		year--
	}
	return l.inYear(sel, year+n)
}

func (l line) within(start, _ Date, unit, sel string) (Date, Date) {
	_, isSeason := seasons[sel]
	if unit == "year" && (slices.Contains(months, sel) || isSeason || slices.Contains(quarters, sel) || isHoliday(sel)) {
		return l.inYear(sel, start.year())
	}
	r := []rune(sel)
	starMD := len(r) == 7 && r[0] == '*' && r[1] == '-' && r[4] == '-' && allDigits(r[2:4]) && allDigits(r[5:7])
	if unit == "year" && (sel == "now" || starMD) {
		y := start.year()
		var month, day int
		if sel == "now" {
			_, month, day = l.today.ymd()
		} else {
			month, day = decimal(string(r[2:4])), decimal(string(r[5:7]))
		}
		if month == 2 && day == 29 && !isLeap(y) {
			day = 28
		}
		d := mkDate(y, month, day)
		return d, d
	}
	if unit == "week" {
		if wd := slices.Index(weekdays, sel); wd >= 0 {
			d := start.add(wd)
			return d, d
		}
		if sel == "weekend" {
			return start.add(5), start.add(6)
		}
	}
	fail("%s %s", unit, sel)
	return 0, 0
}

func (l line) inYear(sel string, year int) (Date, Date) {
	if m := slices.Index(months, sel); m >= 0 {
		return monthSpan(year, m+1)
	}
	if q := slices.Index(quarters, sel); q >= 0 {
		first := 3*q + 1
		_, end := monthSpan(year, first+2)
		return mkDate(year, first, 1), end
	}
	switch sel {
	case "easter":
		sunday := easter(year)
		return sunday.add(-2), sunday.add(1)
	case "thanksgiving":
		nov1 := mkDate(year, 11, 1)
		d := nov1.add(((3-nov1.weekday())%7+7)%7 + 21)
		return d, d
	}
	if h, ok := lunar[sel]; ok {
		span, ok := h[strconv.Itoa(year)]
		if !ok {
			fail("%s %d", sel, year)
		}
		return parseISODate(span[0]), parseISODate(span[1])
	}
	first := seasons[sel]
	if l.south {
		first = (first+6-1)%12 + 1
	}
	start := mkDate(year, first, 1)
	return start, addMonths(start, 3).add(-1)
}

func parseISODate(s string) Date {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return FromTime(t)
}

func isSel(tok string) bool {
	_, isSeason := seasons[tok]
	return slices.Contains(months, tok) || slices.Contains(weekdays, tok) || isSeason ||
		slices.Contains(quarters, tok) || isHoliday(tok) || tok == "weekend"
}

// easter is resolve._easter: Western Easter Sunday (anonymous Gregorian algorithm).
func easter(year int) Date {
	a, b, c := year%19, year/100, year%100
	d, e := b/4, b%4
	g := (b - (b+8)/25 + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	n := h + l - 7*((a+11*h+22*l)/451) + 114
	return mkDate(year, n/31, n%31+1)
}

// isN is resolve._N.match: [+-]?\d{1,5}$.
func isN(tok string) bool {
	r := []rune(tok)
	if len(r) > 0 && (r[0] == '+' || r[0] == '-') {
		r = r[1:]
	}
	return len(r) >= 1 && len(r) <= 5 && allDigits(r)
}

func digitsIn(tok string, lo, hi int) bool {
	r := []rune(tok)
	return len(r) >= lo && len(r) <= hi && allDigits(r)
}

// parseN is resolve._n.
func parseN(tok string, signed bool) int {
	if !isN(tok) || (!signed && (tok[0] == '+' || tok[0] == '-')) {
		fail("%s", tok)
	}
	r := []rune(tok)
	neg := r[0] == '-'
	if r[0] == '+' || r[0] == '-' {
		r = r[1:]
	}
	n := decimal(string(r))
	if neg {
		n = -n
	}
	if n > maxN || n < -maxN {
		fail("%s", tok)
	}
	return n
}

func digitValue(r rune) int {
	n := 0
	for pyre.IsDigit(r - rune(n+1)) {
		n++
	}
	return n % 10
}

// decimal is int() of a run of Unicode decimal digits.
func decimal(s string) int {
	v := 0
	for _, r := range s {
		v = v*10 + digitValue(r)
	}
	return v
}

func shift(d Date, unit string, n int) Date {
	switch unit {
	case "day":
		return d.add(n)
	case "week":
		return d.add(7 * n)
	case "month":
		return addMonths(d, n)
	case "quarter":
		return addMonths(d, 3*n)
	case "year":
		return addMonths(d, 12*n)
	}
	fail("%s", unit)
	return 0
}

func unitSpan(today Date, unit string, n int) (Date, Date) {
	switch unit {
	case "day":
		d := today.add(n)
		return d, d
	case "week":
		monday := today.add(-today.weekday()).add(7 * n)
		return monday, monday.add(6)
	}
	m := map[string]int{"month": 1, "quarter": 3, "year": 12}[unit]
	y, month, _ := today.ymd()
	start := addMonths(mkDate(y, (month-1)/m*m+1, 1), n*m)
	return start, addMonths(start, m).add(-1)
}

var modParts = map[string][2]int{"early": {3, 0}, "mid": {3, 1}, "late": {3, 2}, "h1": {2, 0}, "h2": {2, 1}}

// modify is resolve._modify: early/mid/late are thirds, h1/h2 halves, around pads both sides.
func modify(mod string, start, end Date) (Date, Date) {
	if mod == "around" {
		half, _ := floorDiv(int(end-start)+1, 2)
		pad := max(3, half)
		return start.add(-pad), end.add(pad)
	}
	parts, pick := modParts[mod][0], modParts[mod][1]
	if ms := wholeMonths(start, end); ms != 0 && ms%parts == 0 {
		step := ms / parts
		first := addMonths(start, step*pick)
		return first, addMonths(first, step).add(-1)
	}
	days := int(end-start) + 1
	size, _ := floorDiv(-days, parts)
	size = -size
	first := start.add(size * pick)
	return first, min(end, first.add(size-1))
}

func wholeMonths(start, end Date) int {
	sy, sm, sd := start.ymd()
	if sd != 1 {
		return 0
	}
	if _, _, nd := end.add(1).ymd(); nd != 1 {
		return 0
	}
	ey, em, _ := end.ymd()
	return (ey-sy)*12 + em - sm + 1
}
