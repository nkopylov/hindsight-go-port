package dateparse

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

var errValue = errors.New("ValueError")

var (
	monthNames = []string{"january", "february", "march", "april", "may", "june", "july", "august",
		"september", "october", "november", "december"}
	monthAbbr = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dayAbbr   = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
)

func seqToRE(names []string, directive string) string {
	sorted := slices.Clone(names)
	slices.SortStableFunc(sorted, func(a, b string) int { return len(b) - len(a) })
	return "(?P<" + directive + ">" + strings.Join(sorted, "|") + ")"
}

var directiveRE = map[byte]string{
	'd': `(?P<d>3[0-1]|[1-2]\d|0[1-9]|[1-9]| [1-9])`,
	'f': `(?P<f>[0-9]{1,6})`,
	'H': `(?P<H>2[0-3]|[0-1]\d|\d)`,
	'I': `(?P<I>1[0-2]|0[1-9]|[1-9])`,
	'm': `(?P<m>1[0-2]|0[1-9]|[1-9])`,
	'M': `(?P<M>[0-5]\d|\d)`,
	'S': `(?P<S>6[0-1]|[0-5]\d|\d)`,
	'y': `(?P<y>\d\d)`,
	'Y': `(?P<Y>\d\d\d\d)`,
	'A': seqToRE(weekdays, "A"),
	'a': seqToRE(dayAbbr, "a"),
	'B': seqToRE(monthNames, "B"),
	'b': seqToRE(monthAbbr, "b"),
	'p': seqToRE([]string{"am", "pm"}, "p"),
}

var (
	formatCache   sync.Map
	formatEscapes = regexp.MustCompile(`([\\.^$*+?(){}\[\]|])`)
	formatSpaces  = regexp.MustCompile(`\s+`)
)

func compileFormat(format string) *regexp.Regexp {
	if re, ok := formatCache.Load(format); ok {
		return re.(*regexp.Regexp)
	}
	f := formatEscapes.ReplaceAllString(format, `\$1`)
	f = formatSpaces.ReplaceAllString(f, `\s+`)
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		if f[i] == '%' && i+1 < len(f) {
			p, ok := directiveRE[f[i+1]]
			if !ok {
				panic("dateparse: unsupported strptime directive %" + string(f[i+1]))
			}
			b.WriteString(p)
			i++
			continue
		}
		b.WriteByte(f[i])
	}
	p := strings.ReplaceAll(b.String(), `\d`, `\p{Nd}`)
	re := regexp.MustCompile(`(?i)^(?:` + p + `)`)
	formatCache.Store(format, re)
	return re
}

type dtFields struct {
	year, month, day, hour, minute, second, micro int
}

func isLeap(y int) bool { return y%4 == 0 && (y%100 != 0 || y%400 == 0) }

func daysIn(y, m int) int {
	switch m {
	case 2:
		if isLeap(y) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}

func indexFold(names []string, s string) int {
	for i, n := range names {
		if strings.EqualFold(n, s) {
			return i
		}
	}
	return -1
}

// strptime reads all of s by format; a format with a day and no year is read in a leap-neutral
// year, as only January can be its month.
func strptime(s, format string) (dtFields, error) {
	if strings.Contains(format, "%d") && !strings.Contains(format, "%y") && !strings.Contains(format, "%Y") {
		s, format = "2001 "+s, "%Y "+format
	}
	re := compileFormat(format)
	m := re.FindStringSubmatchIndex(s)
	if m == nil || m[1] != len(s) {
		return dtFields{}, errValue
	}
	f := dtFields{year: -1, month: 1, day: 1}
	hourI, ampm := -1, ""
	for gi, name := range re.SubexpNames() {
		if name == "" || m[2*gi] < 0 {
			continue
		}
		v := s[m[2*gi]:m[2*gi+1]]
		switch name {
		case "y":
			f.year = temporal.DecimalValue(v)
			if f.year <= 68 {
				f.year += 2000
			} else {
				f.year += 1900
			}
		case "Y":
			f.year = temporal.DecimalValue(v)
		case "m":
			f.month = temporal.DecimalValue(v)
		case "B":
			f.month = indexFold(monthNames, v) + 1
		case "b":
			f.month = indexFold(monthAbbr, v) + 1
		case "d":
			f.day = temporal.DecimalValue(strings.TrimLeft(v, " "))
		case "H":
			f.hour = temporal.DecimalValue(v)
		case "I":
			hourI = temporal.DecimalValue(v)
		case "M":
			f.minute = temporal.DecimalValue(v)
		case "S":
			f.second = temporal.DecimalValue(v)
		case "f":
			f.micro = temporal.DecimalValue(v + strings.Repeat("0", 6-len(v)))
		case "p":
			ampm = strings.ToLower(v)
		}
	}
	if hourI >= 0 {
		f.hour = hourI
		if ampm == "" || ampm == "am" {
			if hourI == 12 {
				f.hour = 0
			}
		} else if hourI != 12 {
			f.hour += 12
		}
	}
	leapFix := false
	if f.year < 0 {
		f.year = 1900
		if f.month == 2 && f.day == 29 {
			f.year, leapFix = 1904, true
		}
	}
	if f.year < 1 || f.day > daysIn(f.year, f.month) {
		return dtFields{}, errValue
	}
	if leapFix {
		f.year = 1900
	}
	if err := checkDatetime(f); err != nil {
		return dtFields{}, err
	}
	return f, nil
}

func checkDatetime(f dtFields) error {
	switch {
	case f.year < 1 || f.year > 9999:
		return errDatetime("year " + itoa(f.year) + " is out of range")
	case f.month < 1 || f.month > 12:
		return errDatetime("month must be in 1..12")
	case f.day < 1 || f.day > daysIn(f.year, f.month):
		return errDatetime("day is out of range for month")
	case f.hour < 0 || f.hour > 23:
		return errDatetime("hour must be in 0..23")
	case f.minute < 0 || f.minute > 59:
		return errDatetime("minute must be in 0..59")
	case f.second < 0 || f.second > 59:
		return errDatetime("second must be in 0..59")
	}
	return nil
}

type datetimeError struct{ msg string }

func (e *datetimeError) Error() string { return e.msg }

func errDatetime(msg string) error { return &datetimeError{msg} }
