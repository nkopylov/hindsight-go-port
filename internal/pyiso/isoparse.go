package pyiso

import (
	"strings"
)

// IsoParse is dateutil.parser.isoparse (dateutil 2.9.0): any single separator character, 24:00
// as the next midnight, comma or dot fractions truncated to microseconds, and offsets ±HH, ±HHMM,
// ±HH:MM or Z. Every failure is reported as one *Error; callers that need dateutil's own message
// do not exist.
func IsoParse(s string) (DateTime, error) {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return DateTime{}, &Error{Msg: "ISO-8601 strings should contain only ASCII characters"}
		}
	}
	date, pos, err := isoDate(s)
	if err != nil {
		return DateTime{}, err
	}
	d := DateTime{Year: date[0], Month: date[1], Day: date[2]}
	if len(s) > pos {
		if err := isoTime(s[pos+1:], &d); err != nil {
			return DateTime{}, err
		}
	}
	if err := checkDate(d.Year, d.Month, d.Day); err != nil {
		return DateTime{}, err
	}
	hour24 := d.Hour == 24
	if hour24 {
		d.Hour = 0
	}
	if err := checkTime(d.Hour, d.Minute, d.Second, d.Microsecond); err != nil {
		return DateTime{}, err
	}
	if !hour24 {
		return d, nil
	}
	z, err := Zoned{DateTime: d}.AddMicros(86400 * usPerSecond)
	if err != nil {
		return DateTime{}, &Error{Msg: err.Error()}
	}
	return z.DateTime, nil
}

var errISO = &Error{Msg: "invalid ISO-8601 string"}

func isoDate(s string) ([3]int, int, error) {
	if c, pos, err := isoDateCommon(s); err == nil {
		return c, pos, nil
	}
	return isoDateUncommon(s)
}

func isoDateCommon(s string) ([3]int, int, error) {
	c := [3]int{1, 1, 1}
	n := len(s)
	if n < 4 {
		return c, 0, errISO
	}
	var ok bool
	if c[0], ok = pyIntBytes(s[0:4]); !ok {
		return c, 0, errISO
	}
	pos := 4
	if pos >= n {
		return c, pos, nil
	}
	hasSep := s[pos] == '-'
	if hasSep {
		pos++
	}
	if n-pos < 2 {
		return c, 0, errISO
	}
	if c[1], ok = pyIntBytes(s[pos : pos+2]); !ok {
		return c, 0, errISO
	}
	pos += 2
	if pos >= n {
		if hasSep {
			return c, pos, nil
		}
		return c, 0, errISO
	}
	if hasSep {
		if s[pos] != '-' {
			return c, 0, errISO
		}
		pos++
	}
	if n-pos < 2 {
		return c, 0, errISO
	}
	if c[2], ok = pyIntBytes(s[pos : pos+2]); !ok {
		return c, 0, errISO
	}
	return c, pos + 2, nil
}

func isoDateUncommon(s string) ([3]int, int, error) {
	var c [3]int
	if len(s) < 4 {
		return c, 0, errISO
	}
	year, ok := pyIntBytes(s[0:4])
	if !ok {
		return c, 0, errISO
	}
	hasSep := sliceByte(s, 4) == "-"
	pos := 4
	if hasSep {
		pos++
	}
	var ord int
	if sliceByte(s, pos) == "W" {
		pos++
		week, ok := pyIntBytes(sliceN(s, pos, 2))
		if !ok {
			return c, 0, errISO
		}
		pos += 2
		day := 1
		if len(s) > pos {
			if (sliceByte(s, pos) == "-") != hasSep {
				return c, 0, errISO
			}
			if hasSep {
				pos++
			}
			if day, ok = pyIntBytes(sliceN(s, pos, 1)); !ok {
				return c, 0, errISO
			}
			pos++
		}
		if week <= 0 || week >= 54 || day <= 0 || day >= 8 || checkDate(year, 1, 4) != nil {
			return c, 0, errISO
		}
		jan4 := ymdToOrd(year, 1, 4)
		ord = jan4 - (jan4+6)%7 + (week-1)*7 + day - 1
	} else {
		if len(s)-pos < 3 {
			return c, 0, errISO
		}
		day, ok := pyIntBytes(s[pos : pos+3])
		if !ok {
			return c, 0, errISO
		}
		pos += 3
		leap := 0
		if isLeap(year) {
			leap = 1
		}
		if day < 1 || day > 365+leap || checkDate(year, 1, 1) != nil {
			return c, 0, errISO
		}
		ord = ymdToOrd(year, 1, 1) + day - 1
	}
	if ord < 1 || ord > ymdToOrd(9999, 12, 31) {
		return c, 0, errISO
	}
	c[0], c[1], c[2] = ordToYMD(ord)
	return c, pos, nil
}

func isoTime(t string, d *DateTime) error {
	n := len(t)
	comps := [4]int{}
	pos, comp := 0, -1
	if n < 2 {
		return errISO
	}
	hasSep := false
	for pos < n && comp < 5 {
		comp++
		if strings.IndexByte("-+Zz", t[pos]) >= 0 {
			off, err := isoTZ(t[pos:])
			if err != nil {
				return err
			}
			d.Aware, d.OffsetUS = true, off
			pos = n
			break
		}
		if comp == 1 && t[pos] == ':' {
			hasSep = true
			pos++
		} else if comp == 2 && hasSep {
			if sliceByte(t, pos) != ":" {
				return errISO
			}
			pos++
		}
		if comp < 3 {
			v, ok := pyIntBytes(sliceN(t, pos, 2))
			if !ok {
				return errISO
			}
			comps[comp] = v
			pos += 2
		}
		if comp == 3 {
			m := fractionAt(t[min(pos, n):])
			if m == 0 {
				continue
			}
			digits := t[pos+1 : pos+m]
			us := digits[:min(len(digits), 6)]
			v, _ := pyIntBytes(us)
			for range 6 - len(us) {
				v *= 10
			}
			comps[comp] = v
			pos += m
		}
	}
	if pos < n {
		return errISO
	}
	if comps[0] == 24 && (comps[1] != 0 || comps[2] != 0 || comps[3] != 0) {
		return errISO
	}
	d.Hour, d.Minute, d.Second, d.Microsecond = comps[0], comps[1], comps[2], comps[3]
	return nil
}

// fractionAt is the length of a `[.,][0-9]+` match at the start of s, 0 when none.
func fractionAt(s string) int {
	if len(s) < 2 || (s[0] != '.' && s[0] != ',') {
		return 0
	}
	i := 1
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	if i == 1 {
		return 0
	}
	return i
}

func isoTZ(tz string) (int64, error) {
	if tz == "Z" || tz == "z" {
		return 0, nil
	}
	if len(tz) != 3 && len(tz) != 5 && len(tz) != 6 {
		return 0, errISO
	}
	var mult int64
	switch tz[0] {
	case '-':
		mult = -1
	case '+':
		mult = 1
	default:
		return 0, errISO
	}
	hours, ok := pyIntBytes(tz[1:3])
	if !ok {
		return 0, errISO
	}
	minutes := 0
	if len(tz) != 3 {
		rest := tz[3:]
		if tz[3] == ':' {
			rest = tz[4:]
		}
		if minutes, ok = pyIntBytes(rest); !ok {
			return 0, errISO
		}
	}
	if hours == 0 && minutes == 0 {
		return 0, nil
	}
	if minutes > 59 || hours > 23 {
		return 0, errISO
	}
	return mult * int64(hours*60+minutes) * 60 * usPerSecond, nil
}

func sliceByte(s string, i int) string { return sliceN(s, i, 1) }

// sliceN is s[i:i+n] with Python's clamping.
func sliceN(s string, i, n int) string {
	if i >= len(s) {
		return ""
	}
	return s[i:min(i+n, len(s))]
}

// pyIntBytes is int(b) for an ASCII bytes value in base 10: surrounding whitespace, one sign,
// digits with single underscores between them.
func pyIntBytes(b string) (int, bool) {
	b = strings.Trim(b, " \t\n\r\x0b\x0c")
	neg := false
	if b != "" && (b[0] == '+' || b[0] == '-') {
		neg = b[0] == '-'
		b = b[1:]
	}
	if b == "" || !isDigit(b[0]) || !isDigit(b[len(b)-1]) {
		return 0, false
	}
	v := 0
	for i := 0; i < len(b); i++ {
		switch {
		case isDigit(b[i]):
			v = v*10 + int(b[i]-'0')
		case b[i] == '_' && isDigit(b[i+1]):
		default:
			return 0, false
		}
	}
	if neg {
		v = -v
	}
	return v, true
}
