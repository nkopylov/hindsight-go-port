package temporal

import (
	"log/slog"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/text2date"
)

// QueryAnalyzer is what recall asks for the temporal window of a query: the dateparser Analyzer
// or the Text2DateAnalyzer.
type QueryAnalyzer interface {
	Analyze(query string, ref time.Time) Analysis
}

// PathText2Date is the path of every Text2DateAnalyzer analysis.
const PathText2Date Path = "text2date"

// DefaultLanguages are the dateparser analyzer's languages when none are configured (D7).
var DefaultLanguages = []string{"en", "ru", "de"}

// NewQueryAnalyzer is create_query_analyzer: name "dateparser" gives the dateparser Analyzer on
// languages (nil: DefaultLanguages), any other name text2date. Languages given with text2date
// are ignored with upstream's warning.
func NewQueryAnalyzer(name string, languages *[]string, search DateSearcher) (QueryAnalyzer, error) {
	if name == "dateparser" {
		langs := DefaultLanguages
		if languages != nil {
			langs = *languages
		}
		return NewAnalyzer(langs, search)
	}
	if languages != nil && len(*languages) > 0 {
		slog.Warn("HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES only applies to HINDSIGHT_API_QUERY_ANALYZER=dateparser; " +
			"ignored with '" + name + "', which reads every language it supports.")
	}
	return NewText2DateAnalyzer()
}

// Text2DateAnalyzer is Text2DateQueryAnalyzer: the first range text2date finds, as whole days,
// when it has both ends.
type Text2DateAnalyzer struct {
	parser        *text2date.Parser
	minConfidence float64
}

// NewText2DateAnalyzer loads the shipped model (once per process) and reads
// TEXT2DATE_MIN_CONFIDENCE.
func NewText2DateAnalyzer() (*Text2DateAnalyzer, error) {
	p, err := text2date.Default()
	if err != nil {
		return nil, err
	}
	mc, err := text2date.MinConfidence()
	if err != nil {
		return nil, err
	}
	return &Text2DateAnalyzer{parser: p, minConfidence: mc}, nil
}

// Analyze reads the query on ref's own wall-clock day: the zone is dropped and the time read as
// UTC, as upstream passes reference_date.replace(tzinfo=None). The window is naive.
func (a *Text2DateAnalyzer) Analyze(query string, ref time.Time) Analysis {
	anchor := time.Date(ref.Year(), ref.Month(), ref.Day(), ref.Hour(), ref.Minute(), ref.Second(), ref.Nanosecond(), time.UTC)
	ranges, err := a.parser.Parse(query, anchor, "UTC", a.minConfidence)
	if err != nil {
		return Analysis{Path: PathError, Err: err}
	}
	out := Analysis{Path: PathText2Date}
	if len(ranges) == 0 || ranges[0].Start == 0 || ranges[0].End == 0 {
		return out
	}
	out.Window = &Window{dayStart(ranges[0].Start.Time().In(naive)), dayEnd(ranges[0].End.Time().In(naive))}
	return out
}
