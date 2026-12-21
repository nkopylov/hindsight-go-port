package binding

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

// DateTime is a validated datetime: Python's naive or fixed-offset aware datetime. T carries the
// wall clock in its location (UTC for a naive value).
type DateTime struct {
	T     time.Time
	Aware bool
	// Py is the exact value when a validator function produced it (T cannot hold an offset with
	// a fraction of a second).
	Py *pyiso.DateTime
}

// JSON is the value's pydantic JSON form: ISO 8601, six fraction digits when there are
// microseconds, Z for a zero offset.
func (d DateTime) JSON() string {
	t := d.T
	s := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", t.Year(), int(t.Month()), t.Day(), t.Hour(), t.Minute(), t.Second())
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	if !d.Aware {
		return s
	}
	_, off := t.Zone()
	if off == 0 {
		return s + "Z"
	}
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	s += fmt.Sprintf("%c%02d:%02d", sign, off/3600, off/60%60)
	if off%60 != 0 {
		s += fmt.Sprintf(":%02d", off%60)
	}
	return s
}

const (
	errTooShort      = "input is too short"
	errExtra         = "unexpected extra characters at the end of the input"
	errYear          = "invalid character in year"
	errDateSep       = "invalid date separator, expected `-`"
	errMonth         = "invalid character in month"
	errDay           = "invalid character in day"
	errMonthRange    = "month value is outside expected range of 1-12"
	errDayRange      = "day value is outside expected range"
	errDateTooLarge  = "dates after 9999 are not supported as unix timestamps"
	errDateTooSmall  = "dates before 0000 are not supported as unix timestamps"
	errNaN           = "NaN values not permitted"
	errYear0         = "year 0 is out of range"
	msWatershed      = 20_000_000_000
	unixYear0        = -62_167_219_200
	unixYear1        = -62_135_596_800
	unixYear10000    = 253_402_300_800
	microsPerSecond  = 1_000_000
	maxFractionKept  = 6
	secondsPerMinute = 60
)

func (v *validator) datetime(s *Schema, in any) (any, []ErrorDetail) {
	switch x := in.(type) {
	case DateTime:
		return x, nil
	case string:
		v.seen(lax)
		if d, ok := parseDateTime(x); ok {
			return d, nil
		}
		if d, msg, ok := stringTimestamp(x); ok {
			switch msg {
			case "":
				return d, nil
			case errYear0:
				return nil, []ErrorDetail{newErr("datetime_parsing", in, ctx("error", msg))}
			}
		}
		d, msg := parseDate(x)
		if msg != "" {
			return nil, []ErrorDetail{newErr("datetime_from_date_parsing", in, ctx("error", msg))}
		}
		return d, nil
	case int64:
		v.seen(lax)
		d, msg := fromTimestamp(x, 0)
		if msg != "" {
			return nil, []ErrorDetail{newErr("datetime_parsing", in, ctx("error", msg))}
		}
		return d, nil
	case float64:
		v.seen(lax)
		d, msg := fromFloat(x)
		if msg != "" {
			return nil, []ErrorDetail{newErr("datetime_parsing", in, ctx("error", msg))}
		}
		return d, nil
	case *big.Int:
		v.seen(lax)
		msg := errDateTooLarge
		if x.Sign() < 0 {
			msg = errDateTooSmall
		}
		return nil, []ErrorDetail{newErr("datetime_parsing", in, ctx("error", msg))}
	}
	return nil, []ErrorDetail{newErr("datetime_type", in, nil)}
}

func digits(s string) (int, bool) {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// datePrefix reads YYYY-MM-DD from the start of s.
func datePrefix(s string) (y, m, d int, msg string) {
	if len(s) < 10 {
		return 0, 0, 0, errTooShort
	}
	y, ok := digits(s[0:4])
	if !ok {
		return 0, 0, 0, errYear
	}
	if s[4] != '-' {
		return 0, 0, 0, errDateSep
	}
	if m, ok = digits(s[5:7]); !ok {
		return 0, 0, 0, errMonth
	}
	if s[7] != '-' {
		return 0, 0, 0, errDateSep
	}
	if d, ok = digits(s[8:10]); !ok {
		return 0, 0, 0, errDay
	}
	if m < 1 || m > 12 {
		return 0, 0, 0, errMonthRange
	}
	if d < 1 || d > daysIn(y, m) {
		return 0, 0, 0, errDayRange
	}
	return y, m, d, ""
}

// parseDate is a date string, or an integer timestamp of an exact midnight, as a naive midnight.
func parseDate(s string) (DateTime, string) {
	y, m, d, msg := datePrefix(s)
	if msg == "" && len(s) > 10 {
		msg = errExtra
	}
	if msg == "" {
		return DateTime{T: time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)}, ""
	}
	if ts, ok := timestampOf(s); ok {
		dt, tmsg := fromTimestamp(ts, 0)
		if tmsg != "" {
			return DateTime{}, tmsg
		}
		if dt.T.Hour() != 0 || dt.T.Minute() != 0 || dt.T.Second() != 0 || dt.T.Nanosecond() != 0 {
			return DateTime{}, "Datetimes provided to dates should have zero time - e.g. be exact dates"
		}
		return DateTime{T: dt.T}, ""
	}
	return DateTime{}, msg
}

// parseDateTime is the RFC 3339 form: date, a T, t, _ or space, HH:MM[:SS[(.|,)fraction]] and an
// optional Z, z or ±HH[:]MM offset; a missing offset gives a naive value.
func parseDateTime(s string) (DateTime, bool) {
	y, mo, d, msg := datePrefix(s)
	if msg != "" || len(s) < 16 {
		return DateTime{}, false
	}
	switch s[10] {
	case 'T', 't', '_', ' ':
	default:
		return DateTime{}, false
	}
	rest := s[11:]
	h, ok1 := digits(rest[0:2])
	if !ok1 || rest[2] != ':' {
		return DateTime{}, false
	}
	mi, ok2 := digits(rest[3:5])
	if !ok2 || h > 23 || mi > 59 {
		return DateTime{}, false
	}
	rest = rest[5:]
	sec, micro := 0, 0
	if len(rest) >= 3 && rest[0] == ':' {
		v, ok := digits(rest[1:3])
		if !ok || v > 59 {
			return DateTime{}, false
		}
		sec, rest = v, rest[3:]
		if len(rest) > 0 && (rest[0] == '.' || rest[0] == ',') {
			n := 1
			for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
				n++
			}
			frac := rest[1:n]
			if frac == "" {
				return DateTime{}, false
			}
			for i := 0; i < maxFractionKept; i++ {
				micro *= 10
				if i < len(frac) {
					micro += int(frac[i] - '0')
				}
			}
			rest = rest[n:]
		}
	}
	loc, aware := time.UTC, false
	if rest != "" {
		switch rest[0] {
		case 'Z', 'z':
			aware, rest = true, rest[1:]
		case '+', '-':
			if len(rest) < 3 {
				return DateTime{}, false
			}
			oh, ok := digits(rest[1:3])
			if !ok {
				return DateTime{}, false
			}
			r := rest[3:]
			if len(r) > 0 && r[0] == ':' {
				r = r[1:]
			}
			if len(r) < 2 {
				return DateTime{}, false
			}
			om, ok := digits(r[0:2])
			if !ok || oh > 23 || om > 59 {
				return DateTime{}, false
			}
			off := (oh*60 + om) * secondsPerMinute
			if rest[0] == '-' {
				off = -off
			}
			loc, aware, rest = time.FixedZone("", off), true, r[2:]
		default:
			return DateTime{}, false
		}
	}
	if rest != "" {
		return DateTime{}, false
	}
	return DateTime{T: time.Date(y, time.Month(mo), d, h, mi, sec, micro*1000, loc), Aware: aware}, true
}

// timestampOf is an optional sign and decimal digits that fit an int64.
func timestampOf(s string) (int64, bool) {
	t := s
	if len(t) > 0 && (t[0] == '-' || t[0] == '+') {
		t = t[1:]
	}
	if t == "" {
		return 0, false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}

// stringTimestamp is s read as an integer or a float timestamp; ok is false when it is neither.
func stringTimestamp(s string) (DateTime, string, bool) {
	if t, ok := timestampOf(s); ok {
		d, msg := fromTimestamp(t, 0)
		return d, msg, true
	}
	if f, ok := floatOf(s); ok {
		d, msg := fromFloat(f)
		return d, msg, true
	}
	return DateTime{}, "", false
}

// floatOf is an optional sign and digits with one point, at least one digit on either side ("5.", ".5").
func floatOf(s string) (float64, bool) {
	t := s
	if len(t) > 0 && (t[0] == '-' || t[0] == '+') {
		t = t[1:]
	}
	dot := -1
	for i := 0; i < len(t); i++ {
		switch {
		case t[i] == '.' && dot < 0:
			dot = i
		case t[i] < '0' || t[i] > '9':
			return 0, false
		}
	}
	if dot < 0 || len(t) < 2 {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil
}

func fromFloat(f float64) (DateTime, string) {
	if math.IsNaN(f) {
		return DateTime{}, errNaN
	}
	fl := math.Floor(f)
	frac := f - fl
	var ts int64
	switch {
	case fl >= math.MaxInt64:
		ts = math.MaxInt64
	case fl <= math.MinInt64:
		ts = math.MinInt64
	default:
		ts = int64(fl)
	}
	if math.Abs(f) > msWatershed {
		return fromMillis(ts, int64(math.Round(frac*1000)))
	}
	return fromSeconds(ts, int64(math.Round(frac*microsPerSecond)))
}

// fromTimestamp is a Unix timestamp in seconds, or in milliseconds beyond 2e10 in magnitude, as
// an aware UTC value.
func fromTimestamp(ts, micro int64) (DateTime, string) {
	if ts == math.MinInt64 {
		return DateTime{}, errDateTooSmall
	}
	if max(ts, -ts) > msWatershed {
		return fromMillis(ts, micro)
	}
	return fromSeconds(ts, micro)
}

func fromMillis(ms, micro int64) (DateTime, string) {
	sec, rem := ms/1000, ms%1000
	if rem < 0 {
		sec--
		rem += 1000
	}
	return fromSeconds(sec, micro+rem*1000)
}

func fromSeconds(sec, micro int64) (DateTime, string) {
	sec += micro / microsPerSecond
	micro %= microsPerSecond
	switch {
	case sec < unixYear0:
		return DateTime{}, errDateTooSmall
	case sec >= unixYear10000:
		return DateTime{}, errDateTooLarge
	case sec < unixYear1:
		return DateTime{}, errYear0
	}
	return DateTime{T: time.Unix(sec, micro*1000).UTC(), Aware: true}, ""
}
