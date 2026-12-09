package dateparse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

type gateRow struct {
	ID           string          `json:"id"`
	Path         string          `json:"path"`
	Period       json.RawMessage `json:"period"`
	BestLanguage *string         `json:"best_language"`
	Matches      []expectedMatch `json:"matches"`
	Error        *string         `json:"error"`
	Window       []string        `json:"window"`

	DateparserError *string `json:"dateparser_error"`
}

func gatePeriod(p temporal.Period) string {
	switch p.Kind {
	case temporal.PeriodNoConstraint:
		return `"no_constraint"`
	case temporal.PeriodWindow:
		b, _ := json.Marshal([]string{pyfmt.Isoformat(p.Start), pyfmt.Isoformat(p.End)})
		return string(b)
	}
	return "null"
}

func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "null"
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	b, _ := json.Marshal(v)
	return string(b)
}

// deviationRow is the text of the docs/deviations.md row with this id.
func deviationRow(t *testing.T, id string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "deviations.md"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(id) + ` \|.*$`).Find(b)
	if m == nil {
		t.Fatalf("docs/deviations.md has no row %s", id)
	}
	return string(m)
}

// TestAnalyzerCorpus is gate G3-C: the analyzer with the en/ru/de date search on every corpus row.
// The period and no-signal paths match exactly; on the dateparser path the window matches or the
// row is in accepted.jsonl under a class the P3-D3 row names, for at most 1.0% of those rows; CJK
// rows (P3-D2) are only reported.
func TestAnalyzerCorpus(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "testdata", "temporal")
	rows := readJSONL[corpusRow](t, filepath.Join(dir, "corpus.jsonl"))
	want := readJSONL[gateRow](t, filepath.Join(dir, "expected.en-ru-de.jsonl"))
	if len(rows) < 5000 || len(rows) != len(want) {
		t.Fatalf("corpus has %d rows, expected file %d (need >= 5000, equal)", len(rows), len(want))
	}
	byID := map[string]corpusRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	d3 := deviationRow(t, "P3-D3")
	accepted := map[string]acceptedRow{}
	for _, a := range readJSONL[acceptedRow](t, filepath.Join(dir, "accepted.jsonl")) {
		r, ok := byID[a.ID]
		switch {
		case !ok:
			t.Errorf("accepted %s: no such corpus row", a.ID)
		case a.Query != r.Query || a.Ref != r.Ref:
			t.Errorf("accepted %s: query/ref differ from the corpus row", a.ID)
		case a.Class == "" || a.Deviation != "P3-D3" || !strings.Contains(d3, "`"+a.Class+"`"):
			t.Errorf("accepted %s: class %q must be named in the P3-D3 row and cite it (deviation %q)", a.ID, a.Class, a.Deviation)
		}
		accepted[a.ID] = a
	}
	an, err := temporal.NewAnalyzer([]string{"en", "ru", "de"}, Searcher{})
	if err != nil {
		t.Fatal(err)
	}

	var exact, dp, dpSame, dpMatches, cjk, cjkDiff int
	classes := map[string]int{}
	var lat []time.Duration
	clk := clock.Real{}
	for i, r := range rows {
		w := want[i]
		if w.ID != r.ID {
			t.Fatalf("row %d: id %s != %s", i, w.ID, r.ID)
		}
		ref, err := pyiso.FromISOFormat(r.Ref)
		if err != nil {
			t.Fatal(err)
		}
		start := clk.Now()
		a := an.Analyze(r.Query, ref.Time())
		el := clk.Now().Sub(start)
		gotWin := windowStrings(a.Window)
		sameWin := slices.Equal(gotWin, w.Window)
		if temporal.HasCJK(r.Query) {
			cjk++
			if !sameWin {
				cjkDiff++
			}
			continue
		}
		_, isAccepted := accepted[r.ID]
		if w.Path != "dateparser" {
			exact++
			if isAccepted {
				t.Errorf("%s: accepted, but on the %s path", r.ID, w.Path)
			}
			gotPeriod := "null"
			if a.Path == temporal.PathExtractPeriod {
				gotPeriod = gatePeriod(a.Period)
			}
			if string(a.Path) != w.Path || gotPeriod != compactJSON(w.Period) || !sameWin || (a.Err != nil) != (w.Error != nil) {
				t.Errorf("%s %q ref %s: path %s period %s window %v, python %s %s %v", r.ID, r.Query, r.Ref,
					a.Path, gotPeriod, gotWin, w.Path, compactJSON(w.Period), w.Window)
			}
			continue
		}
		dp++
		lat = append(lat, el)
		if a.Path != temporal.PathDateparser || (a.DateparserErr != nil) != (w.DateparserError != nil) {
			t.Errorf("%s %q: path %s dateparser error %v, python %s %v", r.ID, r.Query, a.Path, a.DateparserErr, w.Path, w.DateparserError)
			continue
		}
		if slices.Equal(matchPairs(a.Matches), w.Matches) {
			dpMatches++
		}
		switch {
		case sameWin && isAccepted:
			t.Errorf("%s: in accepted.jsonl (%s) but matches python", r.ID, accepted[r.ID].Class)
		case sameWin:
			dpSame++
		case isAccepted:
			classes[accepted[r.ID].Class]++
		default:
			t.Errorf("%s %q ref %s: window %v, python %v; matches %v, python %v", r.ID, r.Query, r.Ref,
				gotWin, w.Window, matchPairs(a.Matches), w.Matches)
		}
	}
	nAcc := dp - dpSame
	if float64(nAcc) > 0.01*float64(dp) {
		t.Errorf("%d accepted of %d dateparser-path rows > 1.0%%", nAcc, dp)
	}
	slices.Sort(lat)
	pct := func(p float64) time.Duration { return lat[min(len(lat)-1, int(p*float64(len(lat))))] }
	t.Logf("period/no-signal: %d rows exact; dateparser: %d rows, window %d, all matches %d, accepted %d %v; CJK (P3-D2, report only): %d rows, %d windows differ",
		exact, dp, dpSame, dpMatches, nAcc, classes, cjk, cjkDiff)
	t.Logf("dateparser-path Analyze latency: p50 %v, p99 %v, max %v", pct(0.5), pct(0.99), lat[len(lat)-1])
}
