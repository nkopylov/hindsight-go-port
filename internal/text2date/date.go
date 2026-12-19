package text2date

import (
	"fmt"
	"time"
)

// Date is a proleptic Gregorian day as Python's date.toordinal() counts it (0001-01-01 is 1); 0 is
// an open range end.
type Date int

const (
	maxOrdinal  = 3652059
	unixOrdinal = 719163
)

// unreadable is raised (panicked) where resolve.py raises Unreadable, ValueError or OverflowError,
// and recovered in Resolve.
type unreadable struct{ msg string }

func fail(format string, args ...any) { panic(unreadable{fmt.Sprintf(format, args...)}) }

func daysIn(year, month int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func isLeap(year int) bool { return year%4 == 0 && (year%100 != 0 || year%400 == 0) }

// mkDate is date(year, month, day).
func mkDate(year, month, day int) Date {
	if year < 1 || year > 9999 || month < 1 || month > 12 || day < 1 || day > daysIn(year, month) {
		fail("date(%d, %d, %d)", year, month, day)
	}
	return Date(time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC).Unix()/86400 + unixOrdinal)
}

// FromTime is the calendar day of t in its location.
func FromTime(t time.Time) Date {
	y, m, d := t.Date()
	return mkDate(y, int(m), d)
}

func (d Date) ymd() (int, int, int) {
	y, m, day := time.Unix(int64(d-unixOrdinal)*86400, 0).UTC().Date()
	return y, int(m), day
}

func (d Date) year() int { y, _, _ := d.ymd(); return y }

// Weekday is date.weekday(): Monday is 0.
func (d Date) weekday() int { return int(d+6) % 7 }

// add is date + timedelta(days=n).
func (d Date) add(n int) Date {
	r := int(d) + n
	if r < 1 || r > maxOrdinal {
		fail("date value out of range")
	}
	return Date(r)
}

// String is date.isoformat(), or "" for an open end.
func (d Date) String() string {
	if d == 0 {
		return ""
	}
	y, m, day := d.ymd()
	return fmt.Sprintf("%04d-%02d-%02d", y, m, day)
}

// Time is the day's midnight in UTC.
func (d Date) Time() time.Time {
	y, m, day := d.ymd()
	return time.Date(y, time.Month(m), day, 0, 0, 0, 0, time.UTC)
}

func floorDiv(a, b int) (int, int) {
	q, r := a/b, a%b
	if r < 0 {
		q, r = q-1, r+b
	}
	return q, r
}

// addMonths is resolve._add_months: n months on, the day clamped to the month's length.
func addMonths(d Date, n int) Date {
	year, month, day := d.ymd()
	y, m := floorDiv(month-1+n, 12)
	year, month = year+y, m+1
	if year < 1 || year > 9999 {
		fail("year %d is out of range", year)
	}
	return mkDate(year, month, min(day, daysIn(year, month)))
}

func monthSpan(year, month int) (Date, Date) {
	if year < 1 || year > 9999 || month < 1 || month > 12 {
		fail("month %d-%d", year, month)
	}
	return mkDate(year, month, 1), mkDate(year, month, daysIn(year, month))
}
