package maintenance

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// The cron expressions of croniter 7.0.0 without a hash id, evaluated in UTC: is_valid, and
// get_prev as the scheduled mental-model refresh calls it.

const (
	cronMinute = iota
	cronHour
	cronDay
	cronMonth
	cronDOW
	cronSecond
	cronYear
)

const (
	cronStar = -1
	cronLast = -2

	cronUnixLen = 5
	cronYearLen = 7

	cronMaxYearsBetweenMatches = 50
)

// CronError is a croniter exception; Class is its Python class name.
type CronError struct {
	Class string
	Msg   string
}

func (e *CronError) Error() string { return e.Msg }

func badCron(format string, a ...any) error {
	return &CronError{Class: "CroniterBadCronError", Msg: fmt.Sprintf(format, a...)}
}

var (
	cronFieldRanges = [7][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 6}, {0, 59}, {1970, 2099}}
	cronLenMeansAll = [7]int{60, 24, 31, 12, 7, 60, 130}
	cronMonthAlphas = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	cronDOWAlphas   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
	cronExprAliases = map[string]string{"@midnight": "0 0 * * *", "@hourly": "0 * * * *", "@daily": "0 0 * * *",
		"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *"}
	cronDaysInMonth = [12]int{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}

	cronFieldRe     = regexp.MustCompile(`[^ \t\n\r\f\v]+`)
	cronStepRe      = regexp.MustCompile(`^([^-]+)-([^-/]+)(/([0-9]+))?$`)
	cronOnlyIntRe   = regexp.MustCompile(`^[0-9]+$`)
	cronStarOrIntRe = regexp.MustCompile(`^([0-9]+|\*)$`)
	cronSpecialDOW  = regexp.MustCompile(`^(?P<pre>((?P<he>((sun|mon|tue|wed|thu|fri|sat)(-(sun|mon|tue|wed|thu|fri|sat))?)` +
		`|((jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)(-(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec))?)|[A-Za-z0-9_]+)#)|l)(?P<last>[0-9]+)$`)
	cronNearestWeekdayRe = regexp.MustCompile(`^(?:([0-9]+)w|w([0-9]+))$`)
	cronHashRe           = regexp.MustCompile(`^(h|r)(\(([0-9]+)-([0-9]+)\))?(/([0-9]+))?$`)
	cronStarStepRe       = regexp.MustCompile(`^\*(/.+)$`)
	cronStartStepRe      = regexp.MustCompile(`^(.+)/(.+)$`)

	cronSpecialHe   = cronSpecialDOW.SubexpIndex("he")
	cronSpecialPre  = cronSpecialDOW.SubexpIndex("pre")
	cronSpecialLast = cronSpecialDOW.SubexpIndex("last")
)

// cronExpansion is croniter's expansion: per field the sorted values (cronStar, cronLast or a
// number), the nth-weekday map of the day-of-week field and the W days of the day field.
type cronExpansion struct {
	fields  [][]int
	nth     map[int][]int
	nearest []int
}

func cronFields(expr string) []string {
	efl := pyfmt.Lower(expr)
	if a, ok := cronExprAliases[efl]; ok {
		efl = a
	}
	return cronFieldRe.FindAllString(efl, -1)
}

// InSubset reports whether expr is in the subset whose get_prev the port matches croniter on:
// 5, 6 or 7 fields, none of them hashed (H) or random (R).
func InSubset(expr string) bool {
	fields := cronFields(expr)
	if n := len(fields); n < cronUnixLen || n > cronYearLen {
		return false
	}
	for _, f := range fields {
		if cronHashRe.MatchString(f) {
			return false
		}
	}
	return true
}

// IsValid is croniter.is_valid(expr).
func IsValid(expr string) bool {
	_, err := cronExpand(expr)
	return err == nil
}

func cronAtoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1 << 62
	}
	return n
}

func cronValueAlias(v, idx int) int {
	if idx == cronDOW && v == 7 {
		return 0
	}
	return v
}

// cronAlphaconv maps a name of field idx to its value ("l" in the day field to cronLast).
func cronAlphaconv(idx int, key string, fields []string) (int, error) {
	switch idx {
	case cronDay:
		if key == "l" {
			return cronLast, nil
		}
	case cronMonth:
		if v, ok := cronMonthAlphas[key]; ok {
			return v, nil
		}
	case cronDOW:
		if v, ok := cronDOWAlphas[key]; ok {
			return v, nil
		}
	}
	return 0, &CronError{Class: "CroniterNotAlphaError", Msg: fmt.Sprintf("[%s] is not acceptable", strings.Join(fields, " "))}
}

func cronValueString(v int) string {
	if v == cronLast {
		return "l"
	}
	return strconv.Itoa(v)
}

// cronHashExpand replaces an H or R field by its value; R draws it at random.
func cronHashExpand(idx int, f string) (string, error) {
	m := cronHashRe.FindStringSubmatch(f)
	if m == nil {
		return f, nil
	}
	if m[1] == "h" {
		return "", badCron("Hashed definitions must include hash_id")
	}
	begin, end := cronFieldRanges[idx][0], cronFieldRanges[idx][1]
	hasRange, hasDivisor := m[2] != "", m[5] != ""
	if hasRange {
		b, e := cronAtoi(m[3]), cronAtoi(m[4])
		if b >= e {
			return "", badCron("Range end must be greater than range begin")
		}
		for _, bound := range []int{b, e} {
			if v := cronValueAlias(bound, idx); v < cronFieldRanges[idx][0] || v > cronFieldRanges[idx][1] {
				return "", badCron("[%s] is not acceptable, out of range", f)
			}
		}
		begin, end = b, e
	}
	draw := func(lo, hi int) int { return int((rand.Uint32()>>idx)%uint32(hi-lo+1)) + lo }
	if hasDivisor {
		divisor := cronAtoi(m[6])
		if divisor == 0 {
			return "", badCron("Bad expression: %s", f)
		}
		x := draw(begin, min(begin+divisor-1, end))
		if x == end {
			return strconv.Itoa(x), nil
		}
		return fmt.Sprintf("%d-%d/%d", x, end, divisor), nil
	}
	return strconv.Itoa(draw(begin, end)), nil
}

func cronExpand(expr string) (*cronExpansion, error) {
	fields := cronFields(expr)
	if n := len(fields); n < cronUnixLen || n > cronYearLen {
		return nil, badCron("Exactly 5, 6 or 7 columns has to be specified for iterator expression.")
	}
	x := &cronExpansion{nth: map[int][]int{}}
	for idx, f := range fields {
		f, err := cronHashExpand(idx, f)
		if err != nil {
			return nil, err
		}
		if strings.Contains(f, "?") {
			if f != "?" {
				return nil, badCron("[%s] is not acceptable. Question mark can not used with other characters", expr)
			}
			if idx != cronDay && idx != cronDOW {
				return nil, badCron("[%s] is not acceptable. Question mark can only used in day_of_month or day_of_week", expr)
			}
			f = "*"
		}
		res, err := x.expandField(expr, idx, f, fields)
		if err != nil {
			return nil, err
		}
		x.fields = append(x.fields, res)
	}
	if len(x.nth) > 0 {
		rest := false
		for _, v := range x.fields[cronDOW] {
			if _, ok := x.nth[v]; !ok && v != cronStar {
				rest = true
			}
		}
		if rest && len(x.fields[cronDOW]) != cronLenMeansAll[cronDOW] {
			return nil, &CronError{Class: "CroniterUnsupportedSyntaxError",
				Msg: fmt.Sprintf("day-of-week field does not support mixing literal values and nth day of week syntax.  Cron: '%s'", expr)}
		}
	}
	return x, nil
}

func (x *cronExpansion) addNth(dow, nth int) {
	if !slices.Contains(x.nth[dow], nth) {
		x.nth[dow] = append(x.nth[dow], nth)
	}
}

func (x *cronExpansion) expandField(expr string, idx int, f string, fields []string) ([]int, error) {
	lo, hi := cronFieldRanges[idx][0], cronFieldRanges[idx][1]
	queue := strings.Split(f, ",")
	var res []int
	for len(queue) > 0 {
		e := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		nth := 0
		if idx == cronDOW {
			if m := cronSpecialDOW.FindStringSubmatch(e); m != nil {
				if he := m[cronSpecialHe]; he != "" {
					e = he
					n, err := strconv.Atoi(m[cronSpecialLast])
					if err != nil || n < 1 || n > 5 {
						return nil, badCron("[%s] is not acceptable. Invalid day_of_week value: '%s'", expr, m[cronSpecialLast])
					}
					nth = n
				} else if m[cronSpecialLast] != "" {
					e = m[cronSpecialLast]
					if m[cronSpecialPre] == "l" {
						nth = cronLast
					}
				}
			}
		}
		if idx == cronDay {
			if m := cronNearestWeekdayRe.FindStringSubmatch(e); m != nil {
				d := cronAtoi(m[1] + m[2])
				if d < 1 || d > 31 {
					return nil, badCron("[%s] is not acceptable, nearest weekday day value '%d' out of range", expr, d)
				}
				if len(queue) > 0 || len(res) > 0 {
					return nil, badCron("[%s] is not acceptable. 'W' can only be used with a single day value, not in a list or range", expr)
				}
				if !slices.Contains(x.nearest, d) {
					x.nearest = append(x.nearest, d)
				}
				res = append(res, d)
				continue
			}
		}
		t := cronStarStepRe.ReplaceAllString(e, fmt.Sprintf("%d-%d$1", lo, hi))
		m := cronStepRe.FindStringSubmatch(t)
		startWithStep := false
		if m == nil {
			t = cronStartStepRe.ReplaceAllString(e, fmt.Sprintf("$1-%d/$2", hi))
			m = cronStepRe.FindStringSubmatch(t)
			startWithStep = m != nil
		}
		if m != nil {
			lowS, highS, stepS := m[1], m[2], m[4]
			if stepS == "" {
				stepS = "1"
			}
			if idx == cronDay && highS == "l" {
				highS = "31"
			}
			if !cronOnlyIntRe.MatchString(lowS) {
				v, err := cronAlphaconv(idx, lowS, fields)
				if err != nil {
					return nil, err
				}
				lowS = cronValueString(v)
			}
			if !cronOnlyIntRe.MatchString(highS) {
				v, err := cronAlphaconv(idx, highS, fields)
				if err != nil {
					return nil, err
				}
				highS = cronValueString(v)
			}
			step := cronAtoi(stepS)
			if step == 0 {
				return nil, badCron("[%s] step '%s' in field %d is not acceptable", expr, stepS, idx)
			}
			if !cronOnlyIntRe.MatchString(lowS) || !cronOnlyIntRe.MatchString(highS) {
				return nil, badCron("[%s] bands '%s-%s' in field %d are not acceptable", expr, lowS, highS, idx)
			}
			low, high := cronValueAlias(cronAtoi(lowS), idx), cronValueAlias(cronAtoi(highS), idx)
			if max(low, high) > max(lo, hi) {
				return nil, badCron("%s is out of bands", expr)
			}
			startAtFieldMax := startWithStep && low == high
			if low == high && !startWithStep {
				low, high = lo, hi
			}
			var rng []int
			switch {
			case startAtFieldMax:
				rng = []int{low}
			case low > high:
				for v := low; v <= hi; v += step {
					rng = append(rng, v)
				}
				toSkip := 0
				if len(rng) > 0 {
					last := rng[len(rng)-1]
					alreadySkipped, curpos := hi-last, last-lo
					if curpos+step > hi-lo+1 && alreadySkipped < step {
						toSkip = step - alreadySkipped
					}
				}
				for v := lo + toSkip; v <= high; v += step {
					rng = append(rng, v)
				}
			default:
				for v := low; v <= high; v += step {
					rng = append(rng, v)
				}
			}
			for _, v := range rng {
				item := strconv.Itoa(v)
				if idx == cronDOW && nth != 0 && nth != cronLast {
					item += "#" + strconv.Itoa(nth)
				}
				queue = append(queue, item)
			}
			continue
		}
		if strings.HasPrefix(t, "-") {
			return nil, badCron("[%s] is not acceptable, negative numbers not allowed", expr)
		}
		var v int
		switch {
		case t == "*":
			v = cronStar
		case cronStarOrIntRe.MatchString(t):
			v = cronValueAlias(cronAtoi(t), idx)
		default:
			a, err := cronAlphaconv(idx, t, fields)
			if err != nil {
				return nil, err
			}
			v = cronValueAlias(a, idx)
		}
		if v != cronStar && v != cronLast && (v < lo || v > hi) {
			return nil, badCron("[%s] is not acceptable, out of range", expr)
		}
		res = append(res, v)
		if idx == cronDOW && nth != 0 {
			x.addNth(v, nth)
		}
	}
	slices.SortFunc(res, cronValueOrder)
	res = slices.Compact(res)
	if len(res) == cronLenMeansAll[idx] {
		keep := (idx == cronDay && !strings.Contains(fields[cronDOW], "*")) || (idx == cronDOW && !strings.Contains(fields[cronDay], "*"))
		if !keep {
			res = []int{cronStar}
		}
	}
	return res, nil
}

// cronValueOrder is croniter's sort key: numbers as two-digit strings, "*" before them, "l" after.
func cronValueOrder(a, b int) int {
	rank := func(v int) int {
		switch v {
		case cronStar:
			return 0
		case cronLast:
			return 2
		}
		return 1
	}
	if ra, rb := rank(a), rank(b); ra != rb {
		return ra - rb
	}
	return a - b
}

func cronHasStar(vals []int) bool { return slices.Contains(vals, cronStar) }

func cronIsLeap(year int) bool { return year%400 == 0 || (year%4 == 0 && year%100 != 0) }

func cronLastDayOfMonth(year, month int) int {
	d := cronDaysInMonth[month-1]
	if month == 2 && cronIsLeap(year) {
		d++
	}
	return d
}

// relDelta is dateutil's relativedelta as croniter uses it: absolute year, month, day, hour,
// minute and second (-1: unset) and relative years, months, days, hours, minutes and seconds.
type relDelta struct {
	year, month, day, hour, minute, second int
	years, months, days, hours, minutes    int
	seconds, microseconds                  int
}

func rd() relDelta { return relDelta{year: -1, month: -1, day: -1, hour: -1, minute: -1, second: -1} }

func (r relDelta) addTo(d time.Time) time.Time {
	y, m := d.Year(), int(d.Month())
	if r.year >= 0 {
		y = r.year
	}
	if r.month >= 0 {
		m = r.month
	}
	total := y*12 + (m - 1) + r.years*12 + r.months
	y, m = total/12, total%12+1
	day := d.Day()
	if r.day >= 0 {
		day = r.day
	}
	day = min(day, cronLastDayOfMonth(y, m))
	h, mi, s := d.Hour(), d.Minute(), d.Second()
	if r.hour >= 0 {
		h = r.hour
	}
	if r.minute >= 0 {
		mi = r.minute
	}
	if r.second >= 0 {
		s = r.second
	}
	out := time.Date(y, time.Month(m), day, h, mi, s, d.Nanosecond(), time.UTC)
	return out.AddDate(0, 0, r.days).Add(time.Duration(r.hours)*time.Hour + time.Duration(r.minutes)*time.Minute +
		time.Duration(r.seconds)*time.Second + time.Duration(r.microseconds)*time.Microsecond)
}

func endOfDay(r relDelta) relDelta {
	r.hour, r.minute, r.second = 23, 59, 59
	return r
}

// cronPrevNearestDiff is _get_prev_nearest_diff; ok is false for its None.
func cronPrevNearestDiff(x int, toCheck []int, rangeVal int, looped bool) (int, bool) {
	for i := len(toCheck) - 1; i >= 0; i-- {
		if d := toCheck[i]; d != cronLast && d <= x {
			return d - x, true
		}
	}
	if slices.Contains(toCheck, cronLast) {
		return -x, true
	}
	if !looped {
		return 0, false
	}
	candidate := toCheck[len(toCheck)-1]
	for i := len(toCheck) - 1; i >= 0; i-- {
		if toCheck[i] <= rangeVal {
			candidate = toCheck[i]
			break
		}
	}
	if candidate > rangeVal {
		return -rangeVal, true
	}
	return candidate - x - rangeVal, true
}

// nthWeekdaysOfMonth are the days of the month falling on dow (0 = Sunday), in order.
func nthWeekdaysOfMonth(year, month, dow int) []int {
	var out []int
	for d := 1; d <= cronLastDayOfMonth(year, month); d++ {
		if int(time.Date(year, time.Month(month), d, 0, 0, 0, 0, time.UTC).Weekday()) == dow {
			out = append(out, d)
		}
	}
	return out
}

func nearestWeekday(year, month, day int) int {
	last := cronLastDayOfMonth(year, month)
	day = min(day, last)
	switch time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Weekday() {
	case time.Saturday:
		if day > 1 {
			return day - 1
		}
		return day + 2
	case time.Sunday:
		if day < last {
			return day + 1
		}
		return day - 2
	}
	return day
}

var errNoPrevDate = &CronError{Class: "CroniterBadDateError", Msg: "failed to find prev date"}

// GetPrev is croniter(expr, base).get_prev(datetime) for a base in UTC: the latest fire strictly
// before base, in UTC. An R field draws its value at random on each call.
func GetPrev(expr string, base time.Time) (time.Time, error) {
	x, err := cronExpand(expr)
	if err != nil {
		return time.Time{}, err
	}
	return x.prev(base.UTC().Truncate(time.Microsecond))
}

func (x *cronExpansion) prev(now time.Time) (time.Time, error) {
	fields := slices.Clone(x.fields)
	if fields[cronDay][0] != cronStar && fields[cronDOW][0] != cronStar {
		cleanSplit := len(x.nth) == 0 && len(x.nearest) == 0
		bak := fields[cronDOW]
		fields[cronDOW] = []int{cronStar}
		t1, err1 := x.calcPrev(now, fields)
		if err1 != nil && !cleanSplit {
			return time.Time{}, err1
		}
		fields[cronDOW] = bak
		fields[cronDay] = []int{cronStar}
		t2, err2 := x.calcPrev(now, fields)
		if err2 != nil && !cleanSplit {
			return time.Time{}, err2
		}
		switch {
		case err1 != nil && err2 != nil:
			return time.Time{}, errNoPrevDate
		case err1 != nil:
			return t2, nil
		case err2 != nil:
			return t1, nil
		case t1.After(t2):
			return t1, nil
		}
		return t2, nil
	}
	return x.calcPrev(now, fields)
}

// calcPrev is croniter's _calc with is_prev on a UTC time.
func (x *cronExpansion) calcPrev(now time.Time, fields [][]int) (time.Time, error) {
	withSeconds := len(fields) > cronUnixLen
	d := now.Add(-time.Microsecond)
	if withSeconds {
		d = d.Truncate(time.Second)
	} else {
		d = d.Truncate(time.Minute)
	}
	year, month := d.Year(), int(d.Month())
	currentYear := year

	procYear := func(d time.Time) (time.Time, bool, bool) {
		if len(fields) == cronYearLen && !cronHasStar(fields[cronYear]) {
			diff, ok := cronPrevNearestDiff(d.Year(), fields[cronYear], 0, false)
			if !ok {
				return d, false, true
			}
			if diff != 0 {
				r := endOfDay(rd())
				r.years, r.month, r.day = diff, 12, 31
				return r.addTo(d), true, false
			}
		}
		return d, false, false
	}
	procMonth := func(d time.Time) (time.Time, bool, bool) {
		if !cronHasStar(fields[cronMonth]) {
			diff, _ := cronPrevNearestDiff(int(d.Month()), fields[cronMonth], 12, true)
			if diff != 0 {
				r := rd()
				r.months = diff
				d = r.addTo(d)
				r = endOfDay(rd())
				r.day = cronLastDayOfMonth(d.Year(), int(d.Month()))
				return r.addTo(d), true, false
			}
		}
		return d, false, false
	}
	byDays := func(d time.Time, diff int) time.Time {
		r := endOfDay(rd())
		r.days = diff
		return r.addTo(d)
	}
	procDayOfMonth := func(d time.Time) (time.Time, bool, bool) {
		if !cronHasStar(fields[cronDay]) {
			days := cronLastDayOfMonth(year, month)
			if slices.Contains(fields[cronDay], cronLast) && days == d.Day() {
				return d, false, false
			}
			prevMonth := (month-2+12)%12 + 1
			prevYear := year
			if month == 1 {
				prevYear--
			}
			diff, _ := cronPrevNearestDiff(d.Day(), fields[cronDay], cronLastDayOfMonth(prevYear, prevMonth), true)
			if diff != 0 {
				return byDays(d, diff), true, false
			}
		}
		return d, false, false
	}
	procDayOfWeek := func(d time.Time) (time.Time, bool, bool) {
		if !cronHasStar(fields[cronDOW]) {
			diff, _ := cronPrevNearestDiff(int(d.Weekday()), fields[cronDOW], 7, true)
			if diff != 0 {
				return byDays(d, diff), true, false
			}
		}
		return d, false, false
	}
	candidateDay := func(d time.Time, candidates []int) (time.Time, bool, bool) {
		if len(candidates) == 0 {
			return byDays(d, -d.Day()), true, false
		}
		if diff := slices.Max(candidates) - d.Day(); diff != 0 {
			return byDays(d, diff), true, false
		}
		return d, false, false
	}
	procDayOfWeekNth := func(d time.Time) (time.Time, bool, bool) {
		var candidates []int
		for wday, nths := range x.nth {
			c := nthWeekdaysOfMonth(d.Year(), int(d.Month()), wday)
			for _, n := range nths {
				var candidate int
				switch {
				case n == cronLast:
					candidate = c[len(c)-1]
				case len(c) < n:
					continue
				default:
					candidate = c[n-1]
				}
				if candidate <= d.Day() {
					candidates = append(candidates, candidate)
				}
			}
		}
		return candidateDay(d, candidates)
	}
	procNearestWeekday := func(d time.Time) (time.Time, bool, bool) {
		var candidates []int
		for _, w := range x.nearest {
			if c := nearestWeekday(d.Year(), int(d.Month()), w); c <= d.Day() {
				candidates = append(candidates, c)
			}
		}
		return candidateDay(d, candidates)
	}
	procHour := func(d time.Time) (time.Time, bool, bool) {
		if !cronHasStar(fields[cronHour]) {
			diff, _ := cronPrevNearestDiff(d.Hour(), fields[cronHour], 24, true)
			if diff != 0 {
				r := rd()
				r.hours, r.minute, r.second = diff, 59, 59
				return r.addTo(d), true, false
			}
		}
		return d, false, false
	}
	procMinute := func(d time.Time) (time.Time, bool, bool) {
		if !cronHasStar(fields[cronMinute]) {
			diff, _ := cronPrevNearestDiff(d.Minute(), fields[cronMinute], 60, true)
			if diff != 0 {
				r := rd()
				r.minutes, r.second = diff, 59
				return r.addTo(d), true, false
			}
		}
		return d, false, false
	}
	procSecond := func(d time.Time) (time.Time, bool, bool) {
		if withSeconds {
			if !cronHasStar(fields[cronSecond]) {
				diff, _ := cronPrevNearestDiff(d.Second(), fields[cronSecond], 60, true)
				if diff != 0 {
					r := rd()
					r.seconds = diff
					return r.addTo(d), true, false
				}
			}
			return d, false, false
		}
		r := rd()
		r.second = 0
		return r.addTo(d), false, false
	}

	dayProc, dowProc := procDayOfMonth, procDayOfWeek
	if len(x.nearest) > 0 {
		dayProc = procNearestWeekday
	}
	if len(x.nth) > 0 {
		dowProc = procDayOfWeekNth
	}
	procs := []func(time.Time) (time.Time, bool, bool){procYear, procMonth, dayProc, dowProc, procHour, procMinute, procSecond}

	for abs(year-currentYear) <= cronMaxYearsBetweenMatches {
		changed, stop := false, false
		for _, proc := range procs {
			var ch bool
			d, ch, stop = proc(d)
			if stop {
				break
			}
			if ch {
				year, month = d.Year(), int(d.Month())
				changed = true
				break
			}
		}
		if stop {
			break
		}
		if changed {
			continue
		}
		return d.Truncate(time.Second), nil
	}
	return time.Time{}, errNoPrevDate
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
