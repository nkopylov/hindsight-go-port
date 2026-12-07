// Package embed holds the texts retain derives from an extracted fact: the date- and
// entity-augmented text that gets embedded, the text_signals column and the pgvector literal.
package embed

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

func strftime(z pyiso.Zoned, format string) string {
	s, err := pyfmt.Strftime(time.Date(z.Year, time.Month(z.Month), z.Day, 0, 0, 0, 0, time.UTC), format)
	if err != nil {
		panic(err)
	}
	return s
}

// FormatReadableDate is the "Month Year" form of a fact's date in its embedded text.
func FormatReadableDate(z pyiso.Zoned) string { return strftime(z, "%B %Y") }

func differentEnd(start, end *pyiso.Zoned) bool {
	return end != nil && (start == nil || !end.Equal(*start))
}

// AugmentText is the text embedded for a fact: its text, the date it happened (occurred_start,
// else mentioned_at) or the range it spans, and its distinct entity names sorted.
func AugmentText(f extract.ExtractedFact) string {
	text := f.FactText
	d := f.OccurredStart
	if d == nil {
		d = f.MentionedAt
	}
	if d != nil {
		if differentEnd(f.OccurredStart, f.OccurredEnd) {
			text = text + " (happened from " + FormatReadableDate(*d) + " to " + FormatReadableDate(*f.OccurredEnd) + ")"
		} else {
			text = text + " (happened in " + FormatReadableDate(*d) + ")"
		}
	}
	if len(f.Entities) > 0 {
		names := slices.Clone(f.Entities)
		slices.Sort(names)
		text = text + " [" + strings.Join(slices.Compact(names), ", ") + "]"
	}
	return text
}

// AugmentTextsWithDates is AugmentText of each fact.
func AugmentTextsWithDates(facts []extract.ExtractedFact) []string {
	out := make([]string, len(facts))
	for i, f := range facts {
		out[i] = AugmentText(f)
	}
	return out
}

func signalDate(z pyiso.Zoned) string {
	return strings.ReplaceAll(strings.TrimLeft(strftime(z, "%B %d %Y"), "0"), " 0", " ")
}

// TextSignals is the memory_units.text_signals value: the fact's entity names, then its
// occurred_start and a different occurred_end as "June 5 2024"; nil when there is nothing.
func TextSignals(entityNames []string, occurredStart, occurredEnd *pyiso.Zoned) *string {
	parts := slices.Clone(entityNames)
	if occurredStart != nil {
		parts = append(parts, signalDate(*occurredStart))
	}
	if differentEnd(occurredStart, occurredEnd) {
		parts = append(parts, signalDate(*occurredEnd))
	}
	if len(parts) == 0 {
		return nil
	}
	s := strings.Join(parts, " ")
	return &s
}

// ToPgvector renders an embedding as the '[x,y,...]' literal bound to a vector column: "%.9g"
// per element, or Python float repr for every element when any is not finite.
func ToPgvector(values []float32) string {
	b := make([]byte, 0, len(values)*16+2)
	b = append(b, '[')
	finite := true
	for i, v := range values {
		if i > 0 {
			b = append(b, ',')
		}
		x := float64(v)
		if math.IsInf(x, 0) || math.IsNaN(x) {
			finite = false
			break
		}
		b = strconv.AppendFloat(b, x, 'g', 9, 64)
	}
	if !finite {
		parts := make([]string, len(values))
		for i, v := range values {
			parts[i] = pyfmt.FloatRepr(float64(v))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	return string(append(b, ']'))
}
