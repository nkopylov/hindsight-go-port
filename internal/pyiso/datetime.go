// Package pyiso parses ISO 8601 text exactly as CPython 3.12's datetime.fromisoformat does, and
// wraps it the ways the server reads caller timestamps.
//
// Input strings are Python str values in Go form: UTF-8, with a lone surrogate stored as its
// three-byte surrogatepass sequence (as internal/pyjson decodes it).
package pyiso

import (
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const usPerSecond = 1_000_000

// DateTime is a Python datetime as fromisoformat builds it: fold 0, and either naive or with a
// fixed-offset tzinfo. OffsetUS is the UTC offset in microseconds; it is meaningful only when Aware.
type DateTime struct {
	Year, Month, Day                  int
	Hour, Minute, Second, Microsecond int
	Aware                             bool
	OffsetUS                          int64
}

// Error is a ValueError; Msg is str(e).
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// HTTPError is an HTTPException a request parser raises.
type HTTPError struct {
	Status int
	Detail string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%d: %s", e.Status, e.Detail) }

// Isoformat is datetime.isoformat().
func (d DateTime) Isoformat() string {
	s := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", d.Year, d.Month, d.Day, d.Hour, d.Minute, d.Second)
	if d.Microsecond != 0 {
		s += fmt.Sprintf(".%06d", d.Microsecond)
	}
	if d.Aware {
		s += formatOffset(d.OffsetUS)
	}
	return s
}

// TZName is str(tzinfo) of an aware value ("UTC" or "UTC±HH:MM[:SS[.ffffff]]"), "" when naive.
func (d DateTime) TZName() string {
	if !d.Aware {
		return ""
	}
	if d.OffsetUS == 0 {
		return "UTC"
	}
	return "UTC" + formatOffset(d.OffsetUS)
}

// Time is the value as a time.Time: naive values carry pyfmt.Naive; an offset with a fraction of a
// second, which time.FixedZone cannot hold, comes back as the same instant in UTC.
func (d DateTime) Time() time.Time {
	ns := d.Microsecond * 1000
	if !d.Aware {
		return time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, ns, pyfmt.Naive)
	}
	if d.OffsetUS%usPerSecond == 0 {
		off := int(d.OffsetUS / usPerSecond)
		loc := time.UTC
		if off != 0 {
			loc = time.FixedZone("", off)
		}
		return time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, ns, loc)
	}
	utc := time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, ns, time.UTC)
	return utc.Add(-time.Duration(d.OffsetUS) * time.Microsecond)
}

// IsPlaceholderDate reports a year-1 or year-9999 value: an open bound, not a date.
func IsPlaceholderDate(d DateTime) bool { return d.Year == 1 || d.Year == 9999 }

// formatOffset renders ±HH:MM, adding :SS and .ffffff only when non-zero.
func formatOffset(us int64) string {
	sign := byte('+')
	if us < 0 {
		sign, us = '-', -us
	}
	frac, secs := us%usPerSecond, us/usPerSecond
	s := fmt.Sprintf("%c%02d:%02d", sign, secs/3600, secs/60%60)
	switch {
	case frac != 0:
		s += fmt.Sprintf(":%02d.%06d", secs%60, frac)
	case secs%60 != 0:
		s += fmt.Sprintf(":%02d", secs%60)
	}
	return s
}

// timedeltaRepr is repr() of the normalized timedelta of us microseconds.
func timedeltaRepr(us int64) string {
	days := floorDiv(us, 86400*usPerSecond)
	rem := us - days*86400*usPerSecond
	secs, micro := rem/usPerSecond, rem%usPerSecond
	var parts []string
	if days != 0 {
		parts = append(parts, fmt.Sprintf("days=%d", days))
	}
	if secs != 0 {
		parts = append(parts, fmt.Sprintf("seconds=%d", secs))
	}
	if micro != 0 {
		parts = append(parts, fmt.Sprintf("microseconds=%d", micro))
	}
	if len(parts) == 0 {
		return "datetime.timedelta(0)"
	}
	return "datetime.timedelta(" + strings.Join(parts, ", ") + ")"
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}
