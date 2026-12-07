package pg

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// MemoryTimeFields and DocumentTimeFields are the axes each list surface filters and orders by.
var (
	MemoryTimeFields   = []string{"created_at", "updated_at", "mentioned_at", "occurred_start", "occurred_end"}
	DocumentTimeFields = []string{"created_at", "updated_at"}
)

// TimeClause is what a time window adds to a list query: Conditions AND-ed into the WHERE
// list, Params bound from the offset on, and OrderBy replacing the default ordering ("" when no
// time parameter was given).
type TimeClause struct {
	Conditions []string
	Params     []time.Time
	Next       int
	OrderBy    string
}

// ValidateTimeWindow rejects a time field outside allowed and a window that ends at or before
// its start. Naive times carry pyfmt.Naive; comparing one with an aware time is a TypeError.
func ValidateTimeWindow(field *string, start, end *time.Time, allowed []string) error {
	if field != nil && !slices.Contains(allowed, *field) {
		return &ValueError{Msg: fmt.Sprintf("Invalid time_field '%s': expected one of %s.", *field, strings.Join(allowed, ", "))}
	}
	if start != nil && end != nil {
		if (start.Location() == pyfmt.Naive) != (end.Location() == pyfmt.Naive) {
			return &TypeError{Msg: "can't compare offset-naive and offset-aware datetimes"}
		}
		if !end.After(*start) {
			return &ValueError{Msg: "Invalid time window: end_date must be after start_date."}
		}
	}
	return nil
}

// BuildTimeClause validates the window and renders it on field, else defaultField. Rows with no
// value on that axis are excluded; ties order by id.
func BuildTimeClause(field *string, start, end *time.Time, allowed []string, defaultField string, offset int) (TimeClause, error) {
	if err := ValidateTimeWindow(field, start, end, allowed); err != nil {
		return TimeClause{}, err
	}
	if field == nil && start == nil && end == nil {
		return TimeClause{Conditions: []string{}, Params: []time.Time{}, Next: offset}, nil
	}
	col := defaultField
	if field != nil {
		col = *field
	}
	c := TimeClause{Conditions: []string{col + " IS NOT NULL"}, Params: []time.Time{}}
	if start != nil {
		c.Conditions = append(c.Conditions, fmt.Sprintf("%s >= $%d", col, offset))
		c.Params = append(c.Params, *start)
		offset++
	}
	if end != nil {
		c.Conditions = append(c.Conditions, fmt.Sprintf("%s < $%d", col, offset))
		c.Params = append(c.Params, *end)
		offset++
	}
	c.Next, c.OrderBy = offset, col+" DESC, id"
	return c, nil
}
