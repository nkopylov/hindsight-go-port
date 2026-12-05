package pyiso

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FromISOFormat is datetime.fromisoformat(s) of CPython 3.12.3, including the C parser's
// leniencies (any separator character, "HH.f" fractions, a NUL ending the string early).
func FromISOFormat(s string) (DateTime, error) {
	rs := decodeChars(s)
	invalid := func() (DateTime, error) {
		return DateTime{}, &Error{Msg: "Invalid isoformat string: " + reprRunes(rs)}
	}
	if len(rs) < 7 {
		return invalid()
	}
	clean := rs
	for _, pos := range [...]int{7, 8, 10} {
		if pos > len(rs) {
			break
		}
		if pos < len(rs) && isSurrogate(rs[pos]) {
			clean = append([]rune(nil), rs...)
			clean[pos] = 'T'
			break
		}
	}
	for _, c := range clean {
		if isSurrogate(c) {
			return invalid()
		}
	}

	p := parser{b: []byte(string(clean))}
	n := len(p.b)
	sep := p.separator()
	var d DateTime
	var tzSec, tzUS int
	rv := p.date(sep, &d)
	if rv == 0 && n > sep {
		start := sep + leadLen(p.at(sep))
		rv = p.time(start, n-start, &d, &tzSec, &tzUS)
	}
	if rv < 0 {
		return invalid()
	}
	if rv == 1 {
		d.Aware = true
		if tzSec != 0 {
			d.OffsetUS = int64(tzSec)*usPerSecond + int64(tzUS)
			if d.OffsetUS <= -86400*usPerSecond || d.OffsetUS >= 86400*usPerSecond {
				return DateTime{}, &Error{Msg: "offset must be a timedelta strictly between " +
					"-timedelta(hours=24) and timedelta(hours=24), not " + timedeltaRepr(d.OffsetUS) + "."}
			}
		}
	}
	if err := checkDate(d.Year, d.Month, d.Day); err != nil {
		return DateTime{}, err
	}
	if err := checkTime(d.Hour, d.Minute, d.Second, d.Microsecond); err != nil {
		return DateTime{}, err
	}
	return d, nil
}

// parser reads the UTF-8 bytes the way the C code reads its NUL-terminated buffer: at(i) past
// the end is 0.
type parser struct{ b []byte }

func (p parser) at(i int) byte {
	if i >= 0 && i < len(p.b) {
		return p.b[i]
	}
	return 0
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p parser) digits(i, count int, v *int) bool {
	for k := range count {
		c := p.at(i + k)
		if !isDigit(c) {
			return false
		}
		*v = *v*10 + int(c-'0')
	}
	return true
}

// leadLen is how far the separator skip advances, judged by the separator's first byte.
func leadLen(c byte) int {
	switch {
	case c&0x80 == 0:
		return 1
	case c&0xf0 == 0xe0:
		return 3
	case c&0xf0 == 0xf0:
		return 4
	}
	return 2
}

// separator returns the byte offset of the date/time separator, or -1.
func (p parser) separator() int {
	n := len(p.b)
	if n == 7 {
		return 7
	}
	if p.at(4) == '-' {
		if p.at(5) != 'W' {
			return 10
		}
		if n < 8 {
			return -1
		}
		if n > 8 && p.at(8) == '-' {
			if n == 9 {
				return -1
			}
			if n > 10 && isDigit(p.at(10)) {
				return 8
			}
			return 10
		}
		return 8
	}
	if p.at(4) != 'W' {
		return 8
	}
	idx := 7
	for idx < n && isDigit(p.at(idx)) {
		idx++
	}
	if idx < 9 {
		return idx
	}
	if idx%2 == 0 {
		return 7
	}
	return 8
}

// date parses the date part; limit only bounds the ISO weekday, and a negative limit means
// unbounded, as the C size_t conversion of -1 does.
func (p parser) date(limit int, d *DateTime) int {
	i := 0
	if !p.digits(i, 4, &d.Year) {
		return -1
	}
	i += 4
	usesSep := p.at(i) == '-'
	if usesSep {
		i++
	}
	if p.at(i) == 'W' {
		i++
		week, wday := 0, 0
		if !p.digits(i, 2, &week) {
			return -3
		}
		i += 2
		if limit < 0 || i < limit {
			if usesSep {
				c := p.at(i)
				i++
				if c != '-' {
					return -2
				}
			}
			if !p.digits(i, 1, &wday) {
				return -4
			}
		} else {
			wday = 1
		}
		if rv := isoToYMD(d.Year, week, wday, d); rv != 0 {
			return -3 + rv
		}
		return 0
	}
	if !p.digits(i, 2, &d.Month) {
		return -1
	}
	i += 2
	if usesSep {
		c := p.at(i)
		i++
		if c != '-' {
			return -2
		}
	}
	if !p.digits(i, 2, &d.Day) {
		return -1
	}
	return 0
}

// time parses the time part and the offset: 0 naive, 1 with offset, <0 invalid.
func (p parser) time(start, length int, d *DateTime, tzSec, tzUS *int) int {
	end := start + length
	tz := start
	for {
		if c := p.at(tz); c == 'Z' || c == '+' || c == '-' {
			break
		}
		tz++
		if tz >= end {
			break
		}
	}
	rv := p.hms(start, tz, &d.Hour, &d.Minute, &d.Second, &d.Microsecond)
	if rv < 0 {
		return rv
	}
	if tz == end {
		if rv == 1 {
			return -5
		}
		return 0
	}
	if p.at(tz) == 'Z' {
		*tzSec, *tzUS = 0, 0
		if p.at(tz+1) != 0 {
			return -5
		}
		return 1
	}
	sign := 1
	if p.at(tz) == '-' {
		sign = -1
	}
	var h, m, s int
	rv = p.hms(tz+1, end, &h, &m, &s, tzUS)
	*tzSec = sign * (h*3600 + m*60 + s)
	*tzUS *= sign
	if rv != 0 {
		return -5
	}
	return 1
}

var fracScale = [...]int{100000, 10000, 1000, 100, 10}

// hms parses [HH[:?MM[:?SS]]][.,ffffff…] between i and end: 0 at the end of the text, 1 if
// text follows, <0 invalid.
func (p parser) hms(i, end int, hour, minute, second, micro *int) int {
	*hour, *minute, *second, *micro = 0, 0, 0, 0
	vals := [3]*int{hour, minute, second}
	hasSep := true
	for k := 0; k < 3; k++ {
		if !p.digits(i, 2, vals[k]) {
			return -3
		}
		i += 2
		c := p.at(i)
		i++
		if k == 0 {
			hasSep = c == ':'
		}
		if i >= end {
			if c != 0 {
				return 1
			}
			return 0
		}
		if hasSep && c == ':' {
			continue
		}
		if c == '.' || c == ',' {
			break
		}
		if !hasSep {
			i--
			continue
		}
		return -4
	}
	toParse := min(end-i, 6)
	if !p.digits(i, toParse, micro) {
		return -3
	}
	i += toParse
	if toParse < 6 {
		*micro *= fracScale[toParse-1]
	}
	for isDigit(p.at(i)) {
		i++
	}
	if p.at(i) != 0 {
		return 1
	}
	return 0
}

func isLeap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

var (
	daysInMonthTable = [...]int{0, 31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	daysBeforeMonth  = [...]int{0, 0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}
)

func daysInMonth(y, m int) int {
	if m == 2 && isLeap(y) {
		return 29
	}
	return daysInMonthTable[m]
}

// ymdToOrd uses truncating division like the C code, which matters for year 0.
func ymdToOrd(y, m, d int) int {
	y1 := y - 1
	days := y1*365 + y1/4 - y1/100 + y1/400 + daysBeforeMonth[m]
	if m > 2 && isLeap(y) {
		days++
	}
	return days + d
}

func weekdayOf(y, m, d int) int { return (ymdToOrd(y, m, d) + 6) % 7 }

func isoToYMD(year, week, wday int, d *DateTime) int {
	if week <= 0 || week >= 53 {
		fw := weekdayOf(year, 1, 1)
		long := fw == 3 || (fw == 2 && isLeap(year))
		if week != 53 || !long {
			return -2
		}
	}
	if wday <= 0 || wday >= 8 {
		return -3
	}
	first := ymdToOrd(year, 1, 1)
	fw := (first + 6) % 7
	monday := first - fw
	if fw > 3 {
		monday += 7
	}
	d.Year, d.Month, d.Day = ordToYMD(monday + (week-1)*7 + wday - 1)
	return 0
}

// ordToYMD converts a day ordinal (0001-01-01 is 1). Ordinals below 1 come only from ISO year 0;
// there CPython's arithmetic gives year 1 and a month below 1, so month 0 stands for it.
func ordToYMD(ord int) (int, int, int) {
	if ord < 1 {
		return 1, 0, 0
	}
	const di4y, di100y, di400y = 1461, 36524, 146097
	n := ord - 1
	n400, n := n/di400y, n%di400y
	n100, n := n/di100y, n%di100y
	n4, n := n/di4y, n%di4y
	n1, n := n/365, n%365
	year := n400*400 + 1 + n100*100 + n4*4 + n1
	if n1 == 4 || n100 == 4 {
		return year - 1, 12, 31
	}
	leap := n1 == 3 && (n4 != 24 || n100 == 3)
	month := (n + 50) >> 5
	preceding := daysBeforeMonth[month]
	if month > 2 && leap {
		preceding++
	}
	if preceding > n {
		month--
		preceding -= daysInMonth(year, month)
	}
	return year, month, n - preceding + 1
}

func checkDate(y, m, d int) error {
	switch {
	case y < 1 || y > 9999:
		return &Error{Msg: fmt.Sprintf("year %d is out of range", y)}
	case m < 1 || m > 12:
		return &Error{Msg: "month must be in 1..12"}
	case d < 1 || d > daysInMonth(y, m):
		return &Error{Msg: "day is out of range for month"}
	}
	return nil
}

func checkTime(h, m, s, us int) error {
	switch {
	case h < 0 || h > 23:
		return &Error{Msg: "hour must be in 0..23"}
	case m < 0 || m > 59:
		return &Error{Msg: "minute must be in 0..59"}
	case s < 0 || s > 59:
		return &Error{Msg: "second must be in 0..59"}
	case us < 0 || us > 999999:
		return &Error{Msg: "microsecond must be in 0..999999"}
	}
	return nil
}

func isSurrogate(c rune) bool { return c >= 0xd800 && c <= 0xdfff }

// decodeChar decodes one code point, accepting a surrogatepass sequence; any other invalid byte
// reads as U+FFFD.
func decodeChar(s string) (rune, int) {
	r, n := utf8.DecodeRuneInString(s)
	if r != utf8.RuneError || n != 1 {
		return r, n
	}
	if len(s) >= 3 && s[0] == 0xed && s[1]&0xe0 == 0xa0 && s[2]&0xc0 == 0x80 {
		return 0xd000 | rune(s[1]&0x3f)<<6 | rune(s[2]&0x3f), 3
	}
	return utf8.RuneError, 1
}

func decodeChars(s string) []rune {
	rs := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		r, n := decodeChar(s[i:])
		rs = append(rs, r)
		i += n
	}
	return rs
}

// reprRunes is repr() of a str.
func reprRunes(rs []rune) string {
	quote := '\''
	if containsRune(rs, '\'') && !containsRune(rs, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range rs {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f || (!isSurrogate(r) && unicode.IsPrint(r)):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}

func containsRune(rs []rune, c rune) bool {
	for _, r := range rs {
		if r == c {
			return true
		}
	}
	return false
}
