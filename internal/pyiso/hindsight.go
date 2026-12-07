package pyiso

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// ParseISODatetime reads a date-window query parameter: only a trailing "Z" means UTC, a naive
// value is read as UTC, and anything unparsable is a 400 naming param.
func ParseISODatetime(value, param string) (DateTime, error) {
	text := value
	if strings.HasSuffix(value, "Z") {
		text = value[:len(value)-1] + "+00:00"
	}
	d, err := FromISOFormat(text)
	if err != nil {
		return DateTime{}, &HTTPError{Status: 400,
			Detail: fmt.Sprintf("Invalid %s: '%s' is not an ISO-8601 datetime.", param, value)}
	}
	if !d.Aware {
		d.Aware, d.OffsetUS = true, 0
	}
	return d, nil
}

// FromISOFormatReplaceZ is fromisoformat(s.replace("Z", "+00:00")): every "Z" is replaced,
// wherever it stands.
func FromISOFormatReplaceZ(s string) (DateTime, error) {
	return FromISOFormat(strings.ReplaceAll(s, "Z", "+00:00"))
}

// ParseQueryTimestamp reads the recall query_timestamp: nil for "", a naive value stays naive,
// and a parse error is a 400 that carries the ValueError text.
func ParseQueryTimestamp(v string) (*DateTime, error) {
	if v == "" {
		return nil, nil
	}
	d, err := FromISOFormatReplaceZ(v)
	if err != nil {
		return nil, &HTTPError{Status: 400, Detail: "Invalid query_timestamp format. Expected ISO format " +
			"(e.g., '2023-05-30T23:40:00'): " + err.Error()}
	}
	return &d, nil
}

// ValidateRetainTimestamp is the retain item's timestamp validator for a string value: nil for "",
// unset for any casing of "unset", else the parsed value (naive stays naive). Errors are the
// ValueError texts that become a 422.
func ValidateRetainTimestamp(v string) (d *DateTime, unset bool, err error) {
	if v == "" {
		return nil, false, nil
	}
	if pyfmt.Lower(v) == "unset" {
		return nil, true, nil
	}
	parsed, perr := FromISOFormatReplaceZ(v)
	if perr != nil {
		return nil, false, &Error{Msg: "Invalid timestamp/event_date format: '" + v + "'. Expected ISO format " +
			"like '2024-01-15T10:30:00' or '2024-01-15T10:30:00Z', or the special value 'unset' to store " +
			"without a timestamp."}
	}
	if IsPlaceholderDate(parsed) {
		return nil, false, &Error{Msg: fmt.Sprintf("timestamp year %d is a placeholder, not a date; "+
			"send a real date or 'unset' to store without one.", parsed.Year)}
	}
	return &parsed, false, nil
}
