package extract

import (
	"fmt"
	"math"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var relativeDays = []struct {
	re   *pyre.Regexp
	days int
}{
	{pyre.MustCompile(`\blast night\b`), -1},
	{pyre.MustCompile(`\byesterday\b`), -1},
	{pyre.MustCompile(`\btoday\b`), 0},
	{pyre.MustCompile(`\bthis morning\b`), 0},
	{pyre.MustCompile(`\bthis afternoon\b`), 0},
	{pyre.MustCompile(`\bthis evening\b`), 0},
	{pyre.MustCompile(`\btonigh?t\b`), 0},
	{pyre.MustCompile(`\btomorrow\b`), 1},
	{pyre.MustCompile(`\blast week\b`), -7},
	{pyre.MustCompile(`\bthis week\b`), 0},
	{pyre.MustCompile(`\bnext week\b`), 7},
	{pyre.MustCompile(`\blast month\b`), -30},
	{pyre.MustCompile(`\bthis month\b`), 0},
	{pyre.MustCompile(`\bnext month\b`), 30},
}

// InferTemporalDate dates an event fact from an English relative expression in its lowercased
// text: the first matching expression's day offset from eventDate, at midnight, as isoformat.
// nil when there is no event date or no expression.
func InferTemporalDate(factText string, eventDate *pyiso.Zoned) (*string, error) {
	if eventDate == nil {
		return nil, nil
	}
	lower := pyfmt.Lower(factText)
	for _, p := range relativeDays {
		if p.re.Search(lower, 0) == nil {
			continue
		}
		d, err := eventDate.AddDays(p.days)
		if err != nil {
			return nil, &pyval.Exception{Class: "OverflowError", Msg: err.Error()}
		}
		s := d.Midnight().Isoformat()
		return &s, nil
	}
	return nil, nil
}

// ParseDatetime reads an LLM date with dateutil's isoparse: nil when unparsable or a year-1/9999
// placeholder; a value with no offset is read in defaultTZ.
func ParseDatetime(s string, defaultTZ pyiso.TZ) *pyiso.Zoned {
	d, err := pyiso.IsoParse(s)
	if err != nil || pyiso.IsPlaceholderDate(d) {
		return nil
	}
	z := pyiso.Zoned{DateTime: d}
	if !d.Aware {
		z = z.Replace(defaultTZ)
	}
	return &z
}

// ParseDatetimeFlexible is parse_datetime_flexible of a string (fromisoformat after every "Z"
// becomes "+00:00") or of a datetime: a placeholder year is a ValueError, a naive value is read
// in defaultTZ.
func ParseDatetimeFlexible(value any, defaultTZ pyiso.TZ) (pyiso.Zoned, error) {
	var z pyiso.Zoned
	switch x := value.(type) {
	case string:
		d, err := pyiso.FromISOFormatReplaceZ(x)
		if err != nil {
			return pyiso.Zoned{}, &pyval.Exception{Class: "ValueError", Msg: err.Error()}
		}
		z = pyiso.Zoned{DateTime: d}
	case pyiso.Zoned:
		z = x
	case *pyiso.Zoned:
		z = *x
	default:
		return pyiso.Zoned{}, &pyval.Exception{Class: "TypeError",
			Msg: "Expected datetime or string, got " + pyval.TypeName(value)}
	}
	if pyiso.IsPlaceholderDate(z.DateTime) {
		return pyiso.Zoned{}, pyval.ValueError(fmt.Sprintf("Date year %d is a placeholder, not a date.", z.Year))
	}
	if !z.Aware {
		return z.Replace(defaultTZ), nil
	}
	return z, nil
}

// TemporalOffsetMicros is timedelta(seconds=i*0.01) in microseconds: the float product, its
// fraction rounded half-even to the microsecond.
func TemporalOffsetMicros(i int) int64 {
	whole, frac := math.Modf(float64(i) * 0.01)
	us, _ := pyfmt.RoundHalfEven(frac * 1e6)
	return int64(whole)*1_000_000 + int64(us)
}

// AddTemporalOffsets shifts the dates of fact i by i*0.01 s so facts keep their order in time.
func AddTemporalOffsets(facts []ExtractedFact) error {
	for i := range facts {
		f := &facts[i]
		off := TemporalOffsetMicros(i)
		for _, p := range []**pyiso.Zoned{&f.OccurredStart, &f.OccurredEnd, &f.MentionedAt} {
			if *p == nil {
				continue
			}
			z, err := ParseDatetimeFlexible(**p, pyiso.UTC)
			if err != nil {
				return err
			}
			z, err = z.AddMicros(off)
			if err != nil {
				return &pyval.Exception{Class: "OverflowError", Msg: err.Error()}
			}
			*p = &z
		}
	}
	return nil
}
