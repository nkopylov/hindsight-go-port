package present

import (
	"errors"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// CompactTimestamp turns an ISO timestamp string into "%Y-%m-%d %H:%M" in tz (a value without an
// offset is read as UTC); other values, and year-1/year-9999 placeholders, come back unchanged.
// A string shaped like a timestamp that fromisoformat rejects is a ValueError.
func CompactTimestamp(value any, tz *time.Location) (any, error) {
	s, ok := value.(string)
	if !ok || !timestampShaped(s) {
		return value, nil
	}
	d, err := pyiso.FromISOFormat(s)
	if err != nil {
		var pe *pyiso.Error
		if errors.As(err, &pe) {
			return nil, pyval.ValueError(pe.Msg)
		}
		return nil, err
	}
	if pyiso.IsPlaceholderDate(d) {
		return value, nil
	}
	var t time.Time
	if d.Aware {
		t = d.Time()
	} else {
		t = time.Date(d.Year, time.Month(d.Month), d.Day, d.Hour, d.Minute, d.Second, d.Microsecond*1000, time.UTC)
	}
	if tz == nil {
		tz = time.UTC
	}
	return pyfmt.Strftime(t.In(tz), "%Y-%m-%d %H:%M")
}

// timestampShaped is re.match(r"^\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|[+-]\d{2}:?\d{2})?$", s).
func timestampShaped(s string) bool {
	rs := make([]rune, 0, len(s))
	for i := 0; i < len(s); {
		r, w := char(s, i)
		rs = append(rs, r)
		i += w
	}
	i := 0
	digits := func(n int) bool {
		for range n {
			if i >= len(rs) || !pyre.IsDigit(rs[i]) {
				return false
			}
			i++
		}
		return true
	}
	lit := func(cs string) bool {
		if i < len(rs) {
			for _, c := range cs {
				if rs[i] == c {
					i++
					return true
				}
			}
		}
		return false
	}
	if !digits(4) || !lit("-") || !digits(2) || !lit("-") || !digits(2) || !lit("T ") || !digits(2) || !lit(":") || !digits(2) {
		return false
	}
	if lit(":") {
		if !digits(2) {
			return false
		}
		if lit(".") {
			if !digits(1) {
				return false
			}
			for i < len(rs) && pyre.IsDigit(rs[i]) {
				i++
			}
		}
	}
	if !lit("Z") && lit("+-") {
		if !digits(2) {
			return false
		}
		lit(":")
		if !digits(2) {
			return false
		}
	}
	return i == len(rs) || (i == len(rs)-1 && rs[i] == '\n')
}
