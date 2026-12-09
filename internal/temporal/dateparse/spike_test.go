package dateparse

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	dps "github.com/markusmobius/go-dateparser"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

// goDateparser adapts go-dateparser v1.4.8 to temporal.DateSearcher: one language, CurrentTime is
// ref's wall clock, past preferred, and the result keeps only its wall fields (a naive datetime).
type goDateparser struct{ p *dps.Parser }

func (g goDateparser) SearchParse(language, text string, ref time.Time) (ms []temporal.DateMatch, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	wall := time.Date(ref.Year(), ref.Month(), ref.Day(), ref.Hour(), ref.Minute(), ref.Second(), ref.Nanosecond(), time.UTC)
	cfg := &dps.Configuration{
		Languages:           []string{language},
		CurrentTime:         wall,
		DefaultTimezone:     time.UTC,
		PreferredDateSource: dps.Past,
	}
	rs, err := g.p.SearchWithLanguage(cfg, language, text)
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		d := r.Date.Time
		ms = append(ms, temporal.DateMatch{
			Span: r.Text,
			Date: time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), d.Second(), d.Nanosecond(), pyfmt.Naive),
		})
	}
	return ms, nil
}

type corpusRow struct {
	ID, Query, Ref, Lang, Source, Category string
}

type expectedMatch struct {
	Span string `json:"span"`
	Date string `json:"date"`
}

type expectedRow struct {
	ID           string          `json:"id"`
	Path         string          `json:"path"`
	BestLanguage *string         `json:"best_language"`
	Matches      []expectedMatch `json:"matches"`
	Window       []string        `json:"window"`

	DateparserError *string `json:"dateparser_error"`
}

func readJSONL[T any](t *testing.T, path string) []T {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var v T
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		out = append(out, v)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func windowStrings(w *temporal.Window) []string {
	if w == nil {
		return nil
	}
	return []string{pyfmt.Isoformat(w.Start), pyfmt.Isoformat(w.End)}
}

func matchPairs(ms []temporal.DateMatch) []expectedMatch {
	out := make([]expectedMatch, len(ms))
	for i, m := range ms {
		out[i] = expectedMatch{m.Span, pyfmt.Isoformat(m.Date)}
	}
	return out
}

type spikeCase struct {
	ID       string          `json:"id"`
	Query    string          `json:"query"`
	Ref      string          `json:"ref"`
	Language string          `json:"language"`
	Python   []expectedMatch `json:"python_matches"`
	Go       []expectedMatch `json:"go_matches"`
	PyWindow []string        `json:"python_window"`
	GoWindow []string        `json:"go_window"`
	GoError  string          `json:"go_error,omitempty"`
	class    string
}

type spikeClass struct {
	Class    string      `json:"class"`
	Rows     int         `json:"rows"`
	Examples []spikeCase `json:"examples"`
}

type spikeReport struct {
	Library        string         `json:"library"`
	Languages      []string       `json:"languages"`
	DateparserRows int            `json:"dateparser_rows"`
	WindowMatches  int            `json:"window_matches"`
	MatchRate      float64        `json:"match_rate"`
	MatchesEqual   int            `json:"matches_equal"`
	ByLanguage     map[string]any `json:"by_language"`
	Classes        []spikeClass   `json:"classes"`
	P50Ms          float64        `json:"p50_ms"`
	P99Ms          float64        `json:"p99_ms"`
	MaxMs          float64        `json:"max_ms"`
	Decision       string         `json:"decision"`
}

func TestSpikeReport(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "testdata", "temporal")
	rows := readJSONL[corpusRow](t, filepath.Join(dir, "corpus.jsonl"))
	want := readJSONL[expectedRow](t, filepath.Join(dir, "expected.en-ru-de.jsonl"))
	if len(rows) != len(want) {
		t.Fatalf("corpus has %d rows, expected file %d", len(rows), len(want))
	}
	langs := []string{"en", "ru", "de"}
	an, err := temporal.NewAnalyzer(langs, goDateparser{&dps.Parser{}})
	if err != nil {
		t.Fatal(err)
	}
	an.Analyze("today", time.Date(2024, 1, 1, 0, 0, 0, 0, pyfmt.Naive))

	rep := spikeReport{Library: "github.com/markusmobius/go-dateparser v1.4.8", Languages: langs}
	byLang := map[string][2]int{}
	var lat []float64
	var bad []spikeCase
	clk := clock.Real{}
	for i, r := range rows {
		w := want[i]
		if w.ID != r.ID {
			t.Fatalf("row %d: id %s != %s", i, w.ID, r.ID)
		}
		if w.Path != "dateparser" {
			continue
		}
		ref, err := pyiso.FromISOFormat(r.Ref)
		if err != nil {
			t.Fatalf("%s: ref %q: %v", r.ID, r.Ref, err)
		}
		start := clk.Now()
		got := an.Analyze(r.Query, ref.Time())
		lat = append(lat, float64(clk.Now().Sub(start).Nanoseconds())/1e6)
		if got.Path != temporal.PathDateparser {
			t.Fatalf("%s: path %s, python dateparser", r.ID, got.Path)
		}
		lang := "null"
		if w.BestLanguage != nil {
			lang = *w.BestLanguage
		}
		if got.Language != "" && got.Language != lang {
			t.Fatalf("%s: language %s, python %s", r.ID, got.Language, lang)
		}
		rep.DateparserRows++
		c := byLang[lang]
		c[0]++
		gw := windowStrings(got.Window)
		gm := matchPairs(got.Matches)
		if slices.Equal(gm, w.Matches) || len(gm) == 0 && len(w.Matches) == 0 {
			rep.MatchesEqual++
		}
		if slices.Equal(gw, w.Window) {
			rep.WindowMatches++
			c[1]++
		} else {
			sc := spikeCase{ID: r.ID, Query: r.Query, Ref: r.Ref, Language: lang, Python: w.Matches, Go: gm, PyWindow: w.Window, GoWindow: gw}
			if got.DateparserErr != nil {
				sc.GoError = got.DateparserErr.Error()
			}
			sc.class = classify(sc)
			bad = append(bad, sc)
		}
		byLang[lang] = c
	}
	rep.MatchRate = float64(rep.WindowMatches) / float64(rep.DateparserRows)
	rep.ByLanguage = map[string]any{}
	for l, c := range byLang {
		rep.ByLanguage[l] = map[string]any{"rows": c[0], "window_matches": c[1], "match_rate": float64(c[1]) / float64(c[0])}
	}
	slices.Sort(lat)
	pct := func(p float64) float64 { return lat[min(len(lat)-1, int(p*float64(len(lat))))] }
	rep.P50Ms, rep.P99Ms, rep.MaxMs = pct(0.50), pct(0.99), lat[len(lat)-1]

	idx := map[string]int{}
	for _, b := range bad {
		k, ok := idx[b.class]
		if !ok {
			k = len(rep.Classes)
			idx[b.class] = k
			rep.Classes = append(rep.Classes, spikeClass{Class: b.class})
		}
		rep.Classes[k].Rows++
		if len(rep.Classes[k].Examples) < 8 {
			rep.Classes[k].Examples = append(rep.Classes[k].Examples, b)
		}
	}
	slices.SortStableFunc(rep.Classes, func(a, b spikeClass) int { return b.Rows - a.Rows })
	rep.Decision = "B"
	if rep.MatchRate >= 0.95 && len(rep.Classes) <= 10 {
		rep.Decision = "A"
	}

	out := filepath.Join("..", "..", "..", "out", "p3")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "dateparse-spike.json"), append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if all := os.Getenv("HS_SPIKE_ALL"); all != "" {
		var sb strings.Builder
		for _, c := range bad {
			line, _ := json.Marshal(map[string]any{"class": c.class, "case": c})
			sb.Write(line)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(all, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("dateparser rows %d, window matches %d (%.4f), matches equal %d, classes %d, p50 %.3f ms, p99 %.3f ms, decision %s",
		rep.DateparserRows, rep.WindowMatches, rep.MatchRate, rep.MatchesEqual, len(rep.Classes), rep.P50Ms, rep.P99Ms, rep.Decision)
	for _, c := range rep.Classes {
		t.Logf("  %-28s %d", c.Class, c.Rows)
	}
}

var spikeClasses = []struct {
	name string
	re   *regexp.Regexp
}{
	{"dotted-numeric-date", regexp.MustCompile(`^\d{1,2}\.\d{1,2}\.\d{2,4}$`)},
	{"dates-joined-by-words", regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)},
	{"number-words-13-99", regexp.MustCompile(`(?i)\b(thirteen|fourteen|fifteen|sixteen|seventeen|eighteen|nineteen|twenty|thirty|forty|fifty|sixty|seventy|eighty|ninety)`)},
	{"fortnight-century", regexp.MustCompile(`(?i)\b(fortnight|century)\b`)},
	{"this-next-weekday", regexp.MustCompile(`(?i)^(this|next|last) (monday|tuesday|wednesday|thursday|friday|saturday|sunday)$`)},
	{"am-pm-time", regexp.MustCompile(`(?i)\d(am|pm)\b`)},
	{"time-of-day-past", regexp.MustCompile(`\d{1,2}:\d{2}`)},
	{"day-part-words", regexp.MustCompile(`(?i)^(this morning|this afternoon|this evening|tonight|last night)$`)},
}

func classify(c spikeCase) string {
	if c.GoError != "" {
		return "go-error"
	}
	for _, k := range spikeClasses {
		for _, m := range c.Python {
			if k.re.MatchString(m.Span) {
				return k.name
			}
		}
	}
	if len(c.Go) > len(c.Python) && slices.Equal(c.Go[:len(c.Python)], c.Python) {
		return "extra-match-not-a-date"
	}
	py, gs := make([]string, len(c.Python)), make([]string, len(c.Go))
	for i, m := range c.Python {
		py[i] = m.Span
	}
	for i, m := range c.Go {
		gs[i] = m.Span
	}
	if !slices.Equal(py, gs) {
		return "span-split"
	}
	return "other"
}
