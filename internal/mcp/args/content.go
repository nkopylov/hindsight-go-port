package args

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// ParseTimestamp reads a retain timestamp or recall query_timestamp: fromisoformat after every
// "Z" becomes "+00:00"; a naive value stays naive; year 1 and 9999 are refused.
func ParseTimestamp(ts string) (pyiso.DateTime, error) {
	d, err := pyiso.FromISOFormatReplaceZ(ts)
	if err != nil {
		return pyiso.DateTime{}, &pyiso.Error{Msg: "Invalid timestamp format '" + ts + "'. " +
			"Expected ISO format like '2024-01-15T10:30:00' or '2024-01-15T10:30:00Z'"}
	}
	if pyiso.IsPlaceholderDate(d) {
		return pyiso.DateTime{}, &pyiso.Error{Msg: fmt.Sprintf("Timestamp year %d is a placeholder, not a date.", d.Year)}
	}
	return d, nil
}

// ContentDict is the retain item of the retain tools. A nil field is a key the item leaves out.
type ContentDict struct {
	Content    string
	Context    string
	EventDate  *pyiso.DateTime
	Tags       []string
	Metadata   *pyjson.OrderedMap
	DocumentID *string
	Strategy   *string
	UpdateMode *string
	// ObservationScopes is a mode name or a [][]string; nil leaves the bank default.
	ObservationScopes any
}

// BuildContentDict builds the retain item; the second result is the tool-level error text, "" when
// the item is good. Tags arrive as a list (a string never passes argument validation).
func BuildContentDict(content, context string, timestamp *string, tagList []string, metadata *pyjson.OrderedMap,
	documentID, strategy, updateMode *string, observationScopes any) (ContentDict, string) {
	if pyfmt.Strip(content) == "" {
		return ContentDict{}, "content cannot be empty"
	}
	d := ContentDict{Content: content, Context: context, Tags: tagList, Metadata: metadata,
		DocumentID: documentID, Strategy: strategy, UpdateMode: updateMode, ObservationScopes: observationScopes}
	if timestamp != nil && *timestamp != "" {
		ts, err := ParseTimestamp(*timestamp)
		if err != nil {
			return ContentDict{}, err.Error()
		}
		d.EventDate = &ts
	}
	return d, ""
}

// ValidateMentalModelInputs checks the mental model tool inputs that were given; "" when valid.
func ValidateMentalModelInputs(name, sourceQuery *string, maxTokens *int, tagsMatch *string) string {
	if name != nil && pyfmt.Strip(*name) == "" {
		return "name cannot be empty"
	}
	if sourceQuery != nil && pyfmt.Strip(*sourceQuery) == "" {
		return "source_query cannot be empty"
	}
	if maxTokens != nil && (*maxTokens < 256 || *maxTokens > 8192) {
		return fmt.Sprintf("max_tokens must be between 256 and 8192, got %d", *maxTokens)
	}
	if tagsMatch != nil {
		valid := make([]string, len(tags.Matches))
		for i, m := range tags.Matches {
			valid[i] = string(m)
			if string(m) == *tagsMatch {
				return ""
			}
		}
		r, _ := pyfmt.Repr(*tagsMatch)
		return fmt.Sprintf("tags_match must be one of %s, got %s", strings.Join(valid, ", "), r)
	}
	return ""
}
