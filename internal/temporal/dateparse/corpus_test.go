package dateparse

import (
	"path/filepath"
	"slices"
	"testing"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

type acceptedRow struct {
	ID        string `json:"id"`
	Query     string `json:"query"`
	Ref       string `json:"ref"`
	Class     string `json:"class"`
	Deviation string `json:"deviation"`
	Note      string `json:"note"`
}

// selectedSpan is the span SelectWindow takes the window from, or "".
func selectedSpan(query string, ms []temporal.DateMatch) string {
	best, bestScore, bestLen := -1, 0, 0
	for i, m := range ms {
		if temporal.IsEmbeddedCJKMatch(query, m.Span) {
			continue
		}
		s, l := temporal.DateMatchScore(m.Span), pyfmt.Len(m.Span)
		if s <= 0 {
			continue
		}
		if best < 0 || s > bestScore || s == bestScore && l > bestLen {
			best, bestScore, bestLen = i, s, l
		}
	}
	if best < 0 {
		return ""
	}
	return ms[best].Span
}

func hasDigit(s string) bool { return slices.ContainsFunc([]rune(s), unicode.IsDigit) }

func TestCorpus(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "testdata", "temporal")
	rows := readJSONL[corpusRow](t, filepath.Join(dir, "corpus.jsonl"))
	want := readJSONL[expectedRow](t, filepath.Join(dir, "expected.en-ru-de.jsonl"))
	if len(rows) != len(want) {
		t.Fatalf("corpus has %d rows, expected file %d", len(rows), len(want))
	}
	accepted := map[string]acceptedRow{}
	for _, a := range readJSONL[acceptedRow](t, filepath.Join(dir, "accepted.jsonl")) {
		if a.Class == "" {
			t.Fatalf("accepted %s: no class", a.ID)
		}
		accepted[a.ID] = a
	}
	an, err := temporal.NewAnalyzer([]string{"en", "ru", "de"}, Searcher{})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("dateparser/digits", func(t *testing.T) {
		n, same, sameMatches := 0, 0, 0
		classes := map[string]int{}
		for i, r := range rows {
			w := want[i]
			if w.ID != r.ID {
				t.Fatalf("row %d: id %s != %s", i, w.ID, r.ID)
			}
			if w.Path != "dateparser" || w.DateparserError != nil {
				continue
			}
			var pyMatches []temporal.DateMatch
			for _, m := range w.Matches {
				d, err := pyiso.FromISOFormat(m.Date)
				if err != nil {
					t.Fatal(err)
				}
				pyMatches = append(pyMatches, temporal.DateMatch{Span: m.Span, Date: d.Time()})
			}
			if !hasDigit(selectedSpan(r.Query, pyMatches)) {
				continue
			}
			n++
			ref, err := pyiso.FromISOFormat(r.Ref)
			if err != nil {
				t.Fatal(err)
			}
			a := an.Analyze(r.Query, ref.Time())
			if a.DateparserErr != nil {
				t.Fatalf("%s: %v", r.ID, a.DateparserErr)
			}
			if slices.Equal(matchPairs(a.Matches), w.Matches) {
				sameMatches++
			}
			acc, isAccepted := accepted[r.ID]
			if slices.Equal(windowStrings(a.Window), w.Window) {
				same++
				if isAccepted {
					t.Errorf("%s: in accepted.jsonl (%s) but matches python", r.ID, acc.Class)
				}
				continue
			}
			if isAccepted {
				classes[acc.Class]++
				continue
			}
			t.Errorf("%s %q ref %s: window %v, python %v; matches %v, python %v", r.ID, r.Query, r.Ref,
				windowStrings(a.Window), w.Window, matchPairs(a.Matches), w.Matches)
		}
		rate := float64(same) / float64(n)
		t.Logf("%d rows with digits in the selected span: window %d (%.4f), all matches %d, accepted %v",
			n, same, rate, sameMatches, classes)
		if rate < 0.99 {
			t.Errorf("window match %.4f < 0.99", rate)
		}
	})
}
