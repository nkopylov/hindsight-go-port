package temporal

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// DateSearcher is dateparser's search for one detected language: the (span, date) pairs it finds
// in text, relative to ref, preferring past dates, as naive datetimes.
type DateSearcher interface {
	SearchParse(language, text string, ref time.Time) ([]DateMatch, error)
}

// Analyzer is DateparserQueryAnalyzer restricted to locales from en, ru and de.
type Analyzer struct {
	languages []string
	locales   []*locale
	search    DateSearcher
}

// NewAnalyzer builds an analyzer for languages (each of en, ru, de); search may be nil until the
// date search is ported, and then the dateparser path finds nothing.
func NewAnalyzer(languages []string, search DateSearcher) (*Analyzer, error) {
	a := &Analyzer{languages: slices.Clone(languages), search: search}
	var unknown []string
	for _, code := range languages {
		l := newLocale(code)
		if l == nil {
			unknown = append(unknown, code)
			continue
		}
		a.locales = append(a.locales, l)
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		unknown = slices.Compact(unknown)
		quoted := make([]string, len(unknown))
		for i, u := range unknown {
			quoted[i], _ = pyfmt.Repr(u)
		}
		return nil, &PyError{"ValueError", "Unknown language(s): " + strings.Join(quoted, ", ")}
	}
	return a, nil
}

// PreprocessText replaces a Russian "с" before a number with "[FROM] " when ru is a language.
func (a *Analyzer) PreprocessText(text string) string {
	if !slices.Contains(a.languages, "ru") {
		return text
	}
	rs := []rune(text)
	var b strings.Builder
	for i := 0; i < len(rs); i++ {
		if rs[i] == 'с' && (i == 0 || !rxWord(rs[i-1])) {
			j := i + 1
			for j < len(rs) && rxSpace(rs[j]) {
				j++
			}
			if j > i+1 && j < len(rs) && rxDigit(rs[j]) {
				b.WriteString("[FROM] ")
				i = j - 1
				continue
			}
		}
		b.WriteRune(rs[i])
	}
	return b.String()
}

// BestLanguage is the detected locale of text among the analyzer's locales, or false.
func (a *Analyzer) BestLanguage(text string) (string, bool) { return bestLanguage(text, a.locales) }

// Path is the analyzer stage that decided the result.
type Path string

const (
	PathExtractPeriod Path = "extract_period"
	PathNoSignal      Path = "no_signal"
	PathDateparser    Path = "dateparser"
	PathError         Path = "error"
)

// Analysis is the staged result of Analyze; Window is the temporal constraint or nil.
type Analysis struct {
	Path          Path
	Period        Period
	Language      string
	Matches       []DateMatch
	DateparserErr error
	Err           error
	Window        *Window
}

// Analyze is DateparserQueryAnalyzer.analyze as extract_temporal_constraint calls it: an exception
// anywhere gives no window, a date search error gives no window on the dateparser path.
func (a *Analyzer) Analyze(query string, ref time.Time) Analysis {
	p, err := ExtractPeriod(pyfmt.Lower(query), ref)
	switch {
	case err != nil:
		return Analysis{Path: PathError, Err: err}
	case p.Kind == PeriodNoConstraint:
		return Analysis{Path: PathExtractPeriod, Period: p}
	case p.Kind == PeriodWindow:
		return Analysis{Path: PathExtractPeriod, Period: p, Window: &Window{p.Start, p.End}}
	case !QueryCanScore(query):
		return Analysis{Path: PathNoSignal}
	}
	out := Analysis{Path: PathDateparser}
	text := a.PreprocessText(query)
	lang, ok := a.BestLanguage(text)
	if !ok || a.search == nil {
		return out
	}
	out.Language = lang
	ms, err := a.search.SearchParse(lang, text, ref)
	if err != nil {
		out.DateparserErr = fmt.Errorf("dateparser: %w", err)
		return out
	}
	out.Matches = ms
	out.Window = SelectWindow(query, ms)
	return out
}
