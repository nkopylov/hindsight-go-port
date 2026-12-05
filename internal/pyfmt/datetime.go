package pyfmt

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Naive marks a time.Time as a naive datetime (tzinfo None): wall fields only, no offset printed.
var Naive = time.FixedZone("naive", 0)

// Timespec is the timespec argument of datetime.isoformat.
type Timespec string

const (
	TimespecAuto         Timespec = "auto"
	TimespecHours        Timespec = "hours"
	TimespecMinutes      Timespec = "minutes"
	TimespecSeconds      Timespec = "seconds"
	TimespecMilliseconds Timespec = "milliseconds"
	TimespecMicroseconds Timespec = "microseconds"
)

func micros(t time.Time) int { return t.Nanosecond() / 1000 }

// Isoformat is datetime.isoformat(): "T" separator, microseconds only when non-zero.
func Isoformat(t time.Time) string { return IsoformatSpec(t, 'T', TimespecAuto) }

// IsoformatSpec is datetime.isoformat(sep, timespec). It panics on a timespec outside the constants.
func IsoformatSpec(t time.Time, sep rune, ts Timespec) string {
	var b strings.Builder
	b.WriteString(IsoformatDate(t))
	b.WriteRune(sep)
	us := micros(t)
	if ts == TimespecAuto {
		ts = TimespecSeconds
		if us != 0 {
			ts = TimespecMicroseconds
		}
	}
	switch ts {
	case TimespecHours:
		fmt.Fprintf(&b, "%02d", t.Hour())
	case TimespecMinutes:
		fmt.Fprintf(&b, "%02d:%02d", t.Hour(), t.Minute())
	case TimespecSeconds:
		fmt.Fprintf(&b, "%02d:%02d:%02d", t.Hour(), t.Minute(), t.Second())
	case TimespecMilliseconds:
		fmt.Fprintf(&b, "%02d:%02d:%02d.%03d", t.Hour(), t.Minute(), t.Second(), us/1000)
	case TimespecMicroseconds:
		fmt.Fprintf(&b, "%02d:%02d:%02d.%06d", t.Hour(), t.Minute(), t.Second(), us)
	default:
		panic("pyfmt: unknown timespec " + string(ts))
	}
	if t.Location() != Naive {
		b.WriteString(formatOffset(t, ":"))
	}
	return b.String()
}

// IsoformatDate is date.isoformat() of t's wall date.
func IsoformatDate(t time.Time) string {
	return fmt.Sprintf("%04d-%02d-%02d", t.Year(), int(t.Month()), t.Day())
}

// formatOffset renders a UTC offset as ±HH<sep>MM, adding <sep>SS when the seconds are non-zero.
func formatOffset(t time.Time, sep string) string {
	_, off := t.Zone()
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	s := fmt.Sprintf("%c%02d%s%02d", sign, off/3600, sep, off/60%60)
	if off%60 != 0 {
		s += fmt.Sprintf("%s%02d", sep, off%60)
	}
	return s
}

func tzName(t time.Time) string {
	if t.Location() == Naive {
		return ""
	}
	if name, off := t.Zone(); name != "" || off == 0 {
		if name == "" {
			return "UTC"
		}
		return name
	}
	return "UTC" + formatOffset(t, ":")
}

var (
	weekdayNames = [...]string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
	monthNames   = [...]string{"January", "February", "March", "April", "May", "June", "July", "August",
		"September", "October", "November", "December"}
)

// Strftime is datetime.strftime(format) for the directives a A b B d f G H I j m M p S V y Y z Z %
// in the C locale, as glibc prints them: %Y and %G are not zero-padded below year 1000 (H-21).
func Strftime(t time.Time, format string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		if i++; i == len(format) {
			return "", fmt.Errorf("pyfmt: strftime format %q ends with %%", format)
		}
		switch format[i] {
		case 'a':
			b.WriteString(weekdayNames[t.Weekday()][:3])
		case 'A':
			b.WriteString(weekdayNames[t.Weekday()])
		case 'b':
			b.WriteString(monthNames[t.Month()-1][:3])
		case 'B':
			b.WriteString(monthNames[t.Month()-1])
		case 'd':
			fmt.Fprintf(&b, "%02d", t.Day())
		case 'f':
			fmt.Fprintf(&b, "%06d", micros(t))
		case 'G':
			y, _ := t.ISOWeek()
			b.WriteString(strconv.Itoa(y))
		case 'H':
			fmt.Fprintf(&b, "%02d", t.Hour())
		case 'I':
			fmt.Fprintf(&b, "%02d", (t.Hour()+11)%12+1)
		case 'j':
			fmt.Fprintf(&b, "%03d", t.YearDay())
		case 'm':
			fmt.Fprintf(&b, "%02d", int(t.Month()))
		case 'M':
			fmt.Fprintf(&b, "%02d", t.Minute())
		case 'p':
			if t.Hour() < 12 {
				b.WriteString("AM")
			} else {
				b.WriteString("PM")
			}
		case 'S':
			fmt.Fprintf(&b, "%02d", t.Second())
		case 'V':
			_, w := t.ISOWeek()
			fmt.Fprintf(&b, "%02d", w)
		case 'y':
			fmt.Fprintf(&b, "%02d", t.Year()%100)
		case 'Y':
			b.WriteString(strconv.Itoa(t.Year()))
		case 'z':
			if t.Location() != Naive {
				b.WriteString(formatOffset(t, ""))
			}
		case 'Z':
			b.WriteString(tzName(t))
		case '%':
			b.WriteByte('%')
		default:
			return "", fmt.Errorf("pyfmt: unsupported strftime directive %%%c", format[i])
		}
	}
	return b.String(), nil
}
