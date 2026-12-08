package temporal

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

type corpusRow struct {
	ID, Query, Ref, Lang, Source, Category string
}

type expectedMatch struct {
	Span        string `json:"span"`
	Date        string `json:"date"`
	Score       int    `json:"score"`
	CJKEmbedded bool   `json:"cjk_embedded"`
}

type expectedRow struct {
	ID           string          `json:"id"`
	Path         string          `json:"path"`
	Period       json.RawMessage `json:"period"`
	CanScore     bool            `json:"can_score"`
	BestLanguage *string         `json:"best_language"`
	Matches      []expectedMatch `json:"matches"`
	Error        *string         `json:"error"`
	Window       []string        `json:"window"`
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

type corpusCase struct {
	row  corpusRow
	want expectedRow
	ref  time.Time
}

func loadCorpus(t *testing.T) []corpusCase {
	dir := filepath.Join("..", "..", "testdata", "temporal")
	rows := readJSONL[corpusRow](t, filepath.Join(dir, "corpus.jsonl"))
	want := readJSONL[expectedRow](t, filepath.Join(dir, "expected.en-ru-de.jsonl"))
	if len(rows) != len(want) {
		t.Fatalf("corpus has %d rows, expected file %d", len(rows), len(want))
	}
	out := make([]corpusCase, len(rows))
	for i, r := range rows {
		if want[i].ID != r.ID {
			t.Fatalf("row %d: id %s != %s", i, want[i].ID, r.ID)
		}
		d, err := pyiso.FromISOFormat(r.Ref)
		if err != nil {
			t.Fatalf("%s: ref %q: %v", r.ID, r.Ref, err)
		}
		out[i] = corpusCase{row: r, want: want[i], ref: d.Time()}
	}
	return out
}

func periodJSON(p Period) string {
	switch p.Kind {
	case PeriodNoConstraint:
		return `"no_constraint"`
	case PeriodWindow:
		b, _ := json.Marshal([]string{pyfmt.Isoformat(p.Start), pyfmt.Isoformat(p.End)})
		return string(b)
	}
	return "null"
}

func windowStrings(w *Window) []string {
	if w == nil {
		return nil
	}
	return []string{pyfmt.Isoformat(w.Start), pyfmt.Isoformat(w.End)}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestCorpus(t *testing.T) {
	cases := loadCorpus(t)
	an, err := NewAnalyzer([]string{"en", "ru", "de"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("period", func(t *testing.T) {
		checked, zh, zhDiff := 0, 0, 0
		for _, c := range cases {
			if c.want.Error != nil {
				t.Errorf("%s: python analyzer raised %s", c.row.ID, *c.want.Error)
				continue
			}
			p, err := ExtractPeriod(pyfmt.Lower(c.row.Query), c.ref)
			if err != nil {
				t.Errorf("%s %q: %v", c.row.ID, c.row.Query, err)
				continue
			}
			got, want := periodJSON(p), "null"
			if c.want.Path == "extract_period" {
				want = string(c.want.Period)
			}
			if HasCJK(c.row.Query) {
				zh++
				if got != want {
					zhDiff++
				}
				continue
			}
			checked++
			if got != want {
				t.Errorf("%s %q ref %s: period %s, python %s", c.row.ID, c.row.Query, c.row.Ref, got, want)
			}
		}
		t.Logf("%d rows checked; %d CJK rows report only (P3-D2), %d of them differ", checked, zh, zhDiff)
	})

	t.Run("nosignal", func(t *testing.T) {
		n := 0
		for _, c := range cases {
			if got := QueryCanScore(c.row.Query); got != c.want.CanScore {
				t.Errorf("%s %q: can_score %v, python %v", c.row.ID, c.row.Query, got, c.want.CanScore)
			}
			if c.want.Path != "no_signal" {
				continue
			}
			n++
			if a := an.Analyze(c.row.Query, c.ref); a.Path != PathNoSignal || a.Window != nil {
				t.Errorf("%s %q: path %s window %v, python no_signal", c.row.ID, c.row.Query, a.Path, windowStrings(a.Window))
			}
		}
		t.Logf("%d rows, %d on the no-signal path", len(cases), n)
	})

	t.Run("language", func(t *testing.T) {
		counts := map[string]int{}
		for _, c := range cases {
			lang, ok := an.BestLanguage(an.PreprocessText(c.row.Query))
			got := "null"
			if ok {
				got = lang
			}
			want := "null"
			if c.want.BestLanguage != nil {
				want = *c.want.BestLanguage
			}
			counts[want]++
			if got != want {
				t.Errorf("%s %q: best_language %s, python %s", c.row.ID, c.row.Query, got, want)
			}
		}
		t.Logf("%d rows: %v", len(cases), counts)
	})

	t.Run("select", func(t *testing.T) {
		n := 0
		for _, c := range cases {
			if c.want.Path != "dateparser" {
				continue
			}
			n++
			var ms []DateMatch
			for _, m := range c.want.Matches {
				d, err := pyiso.FromISOFormat(m.Date)
				if err != nil {
					t.Fatal(err)
				}
				ms = append(ms, DateMatch{Span: m.Span, Date: d.Time()})
				if got := DateMatchScore(m.Span); got != m.Score {
					t.Errorf("%s span %q: score %d, python %d", c.row.ID, m.Span, got, m.Score)
				}
				if got := IsEmbeddedCJKMatch(c.row.Query, m.Span); got != m.CJKEmbedded {
					t.Errorf("%s span %q: cjk_embedded %v, python %v", c.row.ID, m.Span, got, m.CJKEmbedded)
				}
			}
			w := SelectWindow(c.row.Query, ms)
			if got := windowStrings(w); !equalStrings(got, c.want.Window) {
				t.Errorf("%s %q: window %v, python %v", c.row.ID, c.row.Query, got, c.want.Window)
			}
		}
		t.Logf("%d dateparser-path rows", n)
	})
}
