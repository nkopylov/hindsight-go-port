package dateparse

import (
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

type token struct {
	text string
	typ  int
}

func tokenClass(r rune) int {
	switch {
	case r >= '0' && r <= '9' || r == ':':
		return 0
	case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
		return 1
	}
	return 2
}

// tokenize splits s into runs of digits and colons (type 0), of ASCII letters (1), and of anything
// else (2).
func tokenize(s string) []token {
	rs := []rune(s)
	var out []token
	start := 0
	for i := 1; i <= len(rs); i++ {
		if i == len(rs) || switches(rs[i-1], rs[i]) {
			out = append(out, token{string(rs[start:i]), tokenClass(rs[i-1])})
			start = i
		}
	}
	return out
}

func switches(a, b rune) bool {
	switch tokenClass(a) {
	case 0:
		return tokenClass(b) != 0
	case 1:
		return tokenClass(b) != 1
	}
	return tokenClass(b) != 2
}

var timeDirectives = []string{"%H:%M:%S", "%I:%M:%S %p", "%H:%M", "%I:%M %p", "%I %p", "%H:%M:%S.%f",
	"%I:%M:%S.%f %p", "%H:%M %p"}

func timeParser(s string) (dtFields, error) {
	s = pyfmt.Strip(s)
	for _, d := range timeDirectives {
		if f, err := strptime(s, d); err == nil {
			return f, nil
		}
	}
	return dtFields{}, errValue
}

type tokVal struct {
	kind int // 0 unset, 1 token, 2 string, 3 number
	s    string
	typ  int
	n    int
}

func (v tokVal) set() bool { return v.kind != 0 }

func tupleVal(s string, typ int) tokVal { return tokVal{kind: 1, s: s, typ: typ} }

// first is the token of a tuple, or the first character of a string.
func (v tokVal) first() string {
	if v.kind == 2 {
		return string([]rune(v.s)[:1])
	}
	return v.s
}

var (
	reMicrosecond = temporal.RxCompile(`\d{1,6}`)
	reMeridian    = temporal.RxCompile(`am|pm`)
	reHourMinute  = temporal.RxCompile(`^([0-9]|0[0-9]|1[0-9]|2[0-3]):[0-5][0-9]$`)
)

type ftok struct {
	text string
	typ  int
	orig int
}

type absParser struct {
	tokens   []token
	filtered []ftok
	values   map[string]int
	timeStr  *string
	tok      map[string]tokVal
	weekday  *tokVal
	modifier string
	order    []string
	auto     []string
	unset    []ftokComp
	now      time.Time
}

type ftokComp struct {
	text, comp string
	typ        int
}

var numDirectives = map[string][]string{"month": {"%m"}, "day": {"%d"}, "year": {"%y", "%Y"}}

func resolveDateOrder(order string) []string {
	out := make([]string, 0, 3)
	for _, c := range order {
		out = append(out, map[rune]string{'D': "day", 'M': "month", 'Y': "year"}[c])
	}
	return out
}

func (p *absParser) has(c string) bool { _, ok := p.values[c]; return ok }

func newAbsParser(tokens []token, dateOrder string) (*absParser, error) {
	p := &absParser{values: map[string]int{}, tok: map[string]tokVal{}}
	for _, t := range tokens {
		p.tokens = append(p.tokens, token{pyfmt.Strip(t.text), t.typ})
	}
	for i, t := range p.tokens {
		if t.typ <= 1 {
			p.filtered = append(p.filtered, ftok{t.text, t.typ, i})
		}
	}
	for i := 0; i+1 < len(p.filtered); i++ {
		cur, next := p.filtered[i], p.filtered[i+1]
		prev := ""
		if i > 0 {
			prev = p.filtered[i-1].text
		}
		if (cur.text == "am" || cur.text == "pm") && strings.Contains(next.text, ":") && !strings.Contains(prev, ":") {
			p.filtered[i], p.filtered[i+1] = next, cur
		}
	}
	p.order = resolveDateOrder(dateOrder)
	var numbers []string
	hasAlpha := false
	for _, t := range p.filtered {
		if t.typ == 1 {
			hasAlpha = true
		}
		if t.typ == 0 && temporal.PyIsDigit(t.text) {
			numbers = append(numbers, t.text)
		}
	}
	slices.SortStableFunc(numbers, func(a, b string) int { return pyfmt.Len(a) - pyfmt.Len(b) })
	if !hasAlpha && len(numbers) == 2 && pyfmt.Len(numbers[0]) <= 2 && pyfmt.Len(numbers[1]) == 4 {
		p.order = []string{"month", "day", "year"}
	}

	var skipIndex []int
	skipComponent := ""
	nothing := true
	for index := 0; index < len(p.filtered); index++ {
		if slices.Contains(skipIndex, index) {
			continue
		}
		tk, typ, orig := p.filtered[index].text, p.filtered[index].typ, p.filtered[index].orig
		if tk == "t" || tk == "year" || tk == "hour" || tk == "minute" {
			continue
		}
		nothing = false
		if slices.Contains(weekdayModifiers, tk) {
			if p.modifier != "" {
				return nil, errValue
			}
			p.modifier = tk
			continue
		}
		if p.timeStr == nil {
			meridianIndex := index + 1
			if orig+1 < len(p.tokens) {
				before := p.tokens[orig+1].text == "."
				after := orig != 0 && p.tokens[orig-1].text == "."
				if before && !after && index+1 < len(p.filtered) {
					nextTok := p.filtered[index+1].text
					nextOrig := p.filtered[index+1].orig
					last := index+1 == len(p.filtered)-1
					ok := last
					if !last {
						if nextOrig+1 < len(p.tokens) {
							ok = p.tokens[nextOrig+1].text != "."
						} else {
							ok = false
							goto doneHM
						}
					}
					if ok {
						nt := tk + ":" + nextTok
						if reHourMinute.Search(nt, 0) != nil {
							tk = nt
							skipIndex = append(skipIndex, index+1)
							meridianIndex++
						}
					}
				}
			}
		doneHM:
			micro := ""
			if index+1 < len(p.filtered) {
				if m := reMicrosecond.Search(p.filtered[index+1].text, 0); m != nil && strings.Contains(tk, ":") {
					if k := slices.Index(p.tokens, token{tk, 0}); k >= 0 && k+1 < len(p.tokens) && strings.Contains(p.tokens[k+1].text, ".") {
						micro = m.Text()
					}
				}
			}
			if micro != "" {
				meridianIndex++
			}
			meridian := ""
			if meridianIndex < len(p.filtered) {
				if m := reMeridian.Search(p.filtered[meridianIndex].text, 0); m != nil {
					meridian = m.Text()
				}
			}
			if strings.Contains(tk, ":") || meridian != "" || micro != "" {
				var ts string
				switch {
				case meridian != "" && micro == "":
					ts = tk + " " + meridian
					skipIndex = append(skipIndex, meridianIndex)
				case micro != "" && meridian == "":
					ts = tk + "." + micro
					skipIndex = append(skipIndex, index+1)
				case meridian != "" && micro != "":
					ts = tk + "." + micro + " " + meridian
					skipIndex = append(skipIndex, index+1, meridianIndex)
				default:
					ts = tk
				}
				p.timeStr = &ts
				p.tok["time"] = tokVal{kind: 2, s: ts}
				continue
			}
		}
		res, err := p.parse(typ, tk, skipComponent)
		if err != nil {
			return nil, err
		}
		for _, r := range res {
			if pyfmt.Len(tk) == 4 && r.comp == "year" {
				skipComponent = "year"
			}
			p.values[r.comp] = r.val
		}
	}
	if nothing {
		return nil, errValue
	}
	var unknown []string
	for _, c := range []string{"year", "month", "day"} {
		if !p.has(c) {
			unknown = append(unknown, c)
		}
	}
	var unset []ftokComp
	for _, u := range p.unset {
		if d := p.tok["day"]; d.set() && p.isRange(d.first(), u.text) {
			continue
		}
		unset = append(unset, u)
	}
	if len(unset) > len(unknown) {
		return nil, errValue
	}
	for _, attr := range unknown {
		for _, u := range unset {
			if u.typ == 0 {
				p.tok[attr] = tokVal{kind: 2, s: u.text}
				p.values[attr] = temporal.DecimalValue(u.text)
			}
		}
	}
	return p, nil
}

type compVal struct {
	comp string
	val  int
}

var rangeDashes = map[string]bool{"-": true, "–": true}

func (p *absParser) isDash(i int) bool {
	return i >= 0 && i < len(p.tokens) && rangeDashes[strings.TrimLeft(p.tokens[i].text, ".")]
}

func (p *absParser) isRange(first, last string) bool {
	for i := 0; i < len(p.tokens)-2; i++ {
		if p.tokens[i].text == first && p.isDash(i+1) && p.tokens[i+2].text == last && !p.isDash(i-1) && !p.isDash(i+3) {
			return true
		}
	}
	return false
}

func componentOf(f dtFields, c string) int {
	switch c {
	case "year":
		return f.year
	case "month":
		return f.month
	}
	return f.day
}

func (p *absParser) setAndReturn(tk string, typ int, comp string, f dtFields, skipOrder bool) []compVal {
	if !skipOrder {
		p.auto = append(p.auto, comp)
	}
	if comp == "weekday" {
		v := tupleVal(tk, typ)
		p.weekday = &v
		return nil
	}
	p.tok[comp] = tupleVal(tk, typ)
	return []compVal{{comp, componentOf(f, comp)}}
}

func (p *absParser) parse(typ int, tk, skipComponent string) ([]compVal, error) {
	if typ == 0 {
		return p.parseNumber(tk, skipComponent)
	}
	return p.parseAlpha(tk, skipComponent)
}

func (p *absParser) parseNumber(tk, skipComponent string) ([]compVal, error) {
	order := p.order
	if skipComponent == "year" && !p.has("day") && !p.has("month") && p.order[0] != "year" {
		order = []string{"month", "day", "year"}
	}
	try := func(skipDirective string) ([]compVal, error) {
		for _, comp := range order {
			if comp == skipComponent {
				continue
			}
			for _, dir := range numDirectives[comp] {
				if dir == skipDirective {
					continue
				}
				f, err := strptime(tk, dir)
				if err != nil {
					continue
				}
				if !p.has(comp) {
					return p.setAndReturn(tk, 0, comp, f, false), nil
				}
				prevText, prevTyp := p.tok[comp].s, p.tok[comp].typ
				if prevTyp == 0 {
					if _, err := strptime(prevText, dir); err != nil {
						p.unset = append(p.unset, ftokComp{prevText, comp, prevTyp})
						return p.setAndReturn(tk, 0, comp, f, false), nil
					}
				}
			}
		}
		return nil, errValue
	}
	yearAt := slices.Index(p.order, "year")
	passed := false
	for _, c := range p.order[yearAt+1:] {
		if p.has(c) {
			passed = true
		}
	}
	if passed {
		if r, err := try("%y"); err == nil {
			return r, nil
		}
	}
	return try("")
}

var alphaDirectives = []struct {
	comp string
	dirs []string
}{{"weekday", []string{"%A", "%a"}}, {"month", []string{"%B", "%b"}}}

func (p *absParser) parseAlpha(tk, skipComponent string) ([]compVal, error) {
	for _, ad := range alphaDirectives {
		if ad.comp == skipComponent {
			continue
		}
		for _, dir := range ad.dirs {
			f, err := strptime(tk, dir)
			if err != nil {
				continue
			}
			var prevSet bool
			var prevVal int
			if ad.comp == "weekday" {
				prevSet = p.weekday != nil
			} else {
				prevVal, prevSet = p.values["month"]
			}
			if !prevSet {
				return p.setAndReturn(tk, 1, ad.comp, f, true), nil
			}
			if ad.comp != "month" {
				continue
			}
			if !p.has("day") || p.isRange(p.tok["month"].first(), p.tok["day"].first()) {
				if p.has("day") {
					k := slices.Index(p.auto, "day")
					if k < 0 {
						continue
					}
					p.auto = slices.Delete(p.auto, k, k+1)
				}
				k := slices.Index(p.auto, "month")
				if k < 0 {
					continue
				}
				p.auto[k] = "day"
				p.tok["day"] = p.tok["month"]
				p.tok["month"] = tupleVal(tk, 1)
				return []compVal{{"month", f.month}, {"day", prevVal}}, nil
			}
		}
	}
	return nil, errValue
}

func (p *absParser) results(ref time.Time) (time.Time, error) {
	p.now = ref
	var tm *dtFields
	if p.timeStr != nil {
		f, err := timeParser(*p.timeStr)
		if err != nil {
			return time.Time{}, err
		}
		tm = &f
	}
	f := dtFields{year: ref.Year(), month: int(ref.Month()), day: ref.Day()}
	if v, ok := p.values["day"]; ok {
		f.day = v
	}
	if v, ok := p.values["month"]; ok {
		f.month = v
	}
	if v, ok := p.values["year"]; ok {
		f.year = v
	}
	if tm != nil {
		f.hour, f.minute, f.second, f.micro = tm.hour, tm.minute, tm.second, tm.micro
	}
	err := checkDatetime(f)
	if err == nil {
		return naiveTime(f), nil
	}
	if err.Error() != "day is out of range for month" {
		return time.Time{}, err
	}
	if !p.tok["day"].set() && p.weekday == nil {
		f.day = daysIn(f.year, f.month)
		return naiveTime(f), checkDatetime(f)
	}
	if !p.tok["year"].set() && f.day == 29 && f.month == 2 && !isLeap(f.year) {
		f.year = previousLeapYear(f.year)
		return naiveTime(f), checkDatetime(f)
	}
	return time.Time{}, err
}

func previousLeapYear(y int) int {
	y--
	for !isLeap(y) {
		y--
	}
	return y
}

func naiveTime(f dtFields) time.Time {
	return time.Date(f.year, time.Month(f.month), f.day, f.hour, f.minute, f.second, f.micro*1000, pyfmt.Naive)
}

func fieldsOf(t time.Time) dtFields {
	return dtFields{t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond() / 1000}
}

func replaceYear(t time.Time, y int) (time.Time, error) {
	f := fieldsOf(t)
	f.year = y
	if err := checkDatetime(f); err != nil {
		return time.Time{}, err
	}
	return time.Date(f.year, time.Month(f.month), f.day, f.hour, f.minute, f.second, f.micro*1000, t.Location()), nil
}

func before(a, b time.Time) bool { return a.Before(b) }

var weekdayAbbrs = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

func pyWeekday(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

func addDays(t time.Time, n int) (time.Time, error) {
	out := t.AddDate(0, 0, n)
	if out.Year() < 1 || out.Year() > 9999 {
		return time.Time{}, errOverflow
	}
	return out, nil
}

var errOverflow = errDatetime("date value out of range")

func (p *absParser) correctForTimeFrame(d time.Time, tzOffset int) (time.Time, error) {
	if p.weekday != nil && !(p.tok["year"].set() || p.tok["month"].set() || p.tok["day"].set()) {
		target := slices.Index(weekdayAbbrs, strings.ToLower(string([]rune(p.weekday.s)[:min(3, pyfmt.Len(p.weekday.s))])))
		wd := pyWeekday(d)
		fwd := ((target-wd)%7 + 7) % 7
		back := ((wd-target)%7 + 7) % 7
		var steps int
		switch p.modifier {
		case "next":
			steps = fwd
			if steps == 0 {
				steps = 7
			}
		case "this":
			steps = fwd
		default:
			steps = back
			if steps == 0 {
				steps = 7
			}
			steps = -steps
		}
		var err error
		if d, err = addDays(d, steps); err != nil {
			return time.Time{}, err
		}
		p.tok["month"] = tokVal{kind: 3, n: int(d.Month())}
	} else if p.modifier != "" && !(p.weekday != nil && p.tok["day"].set()) {
		return time.Time{}, errValue
	}
	_, hasMonth := p.values["month"]
	_, hasYear := p.values["year"]
	if hasMonth && !hasYear {
		if before(p.now, p.correctForDay(d)) {
			nd, err := replaceYear(d, d.Year()-1)
			if err != nil {
				if d.Day() == 29 && d.Month() == 2 {
					nd, err = replaceYear(d, previousLeapYear(d.Year()))
				}
				if err != nil {
					return time.Time{}, err
				}
			}
			d = nd
		}
	}
	if y := p.tok["year"]; y.set() && pyfmt.Len(y.first()) == 2 {
		if before(p.now, d) {
			nd, err := replaceYear(d, d.Year()-100)
			if err != nil {
				return time.Time{}, err
			}
			d = nd
		}
	}
	if p.tok["time"].set() && !(p.tok["year"].set() || p.tok["month"].set() || p.tok["day"].set() || p.weekday != nil) {
		if before(p.now, d.Add(-time.Duration(tzOffset)*time.Second)) {
			var err error
			if d, err = addDays(d, -1); err != nil {
				return time.Time{}, err
			}
		}
	}
	return d, nil
}

func (p *absParser) correctForDay(d time.Time) time.Time {
	if p.tok["day"].set() || p.weekday != nil || p.tok["time"].set() {
		return d
	}
	return setDay(d, p.now.Day())
}

func setDay(d time.Time, day int) time.Time {
	f := fieldsOf(d)
	if day > daysIn(f.year, f.month) {
		day = daysIn(f.year, f.month)
	}
	return time.Date(f.year, time.Month(f.month), day, f.hour, f.minute, f.second, f.micro*1000, d.Location())
}

func setMonth(d time.Time, month int) time.Time {
	f := fieldsOf(d)
	if f.day > daysIn(f.year, month) {
		month = 12
	}
	return time.Date(f.year, time.Month(month), f.day, f.hour, f.minute, f.second, f.micro*1000, d.Location())
}

func (p *absParser) correctForMonth(d time.Time) time.Time {
	if p.tok["month"].set() {
		return d
	}
	return setMonth(d, int(p.now.Month()))
}

func (p *absParser) period() string {
	if p.timeStr != nil || p.has("day") {
		return "day"
	}
	if p.has("month") {
		return "month"
	}
	if p.has("year") {
		return "year"
	}
	return "day"
}

var braces = temporal.RxCompile(`[{}()<>\[\]]+`)

func stripBraces(s string) string { return braces.Sub(s, 0, func(*pyre.Match) string { return "" }) }

// parseAbsolute reads s, without its timezone, as an absolute date.
func parseAbsolute(s string, ref time.Time, dateOrder string) (time.Time, string, bool, error) {
	if pyfmt.Strip(s) == "" {
		return time.Time{}, "", false, errValue
	}
	s = stripBraces(s)
	s, tzOffset, _ := temporal.PopTZOffset(s)
	if s == "" {
		return time.Time{}, "", false, errValue
	}
	p, err := newAbsParser(tokenize(s), dateOrder)
	if err != nil {
		return time.Time{}, "", false, err
	}
	d, err := p.results(ref)
	if err != nil {
		return time.Time{}, "", false, err
	}
	if d, err = p.correctForTimeFrame(d, tzOffset); err != nil {
		return time.Time{}, "", false, err
	}
	d = p.correctForMonth(d)
	d = p.correctForDay(d)
	return d, p.period(), p.has("year"), nil
}
