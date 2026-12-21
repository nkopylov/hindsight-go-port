package text2date

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

type corpusRow struct {
	ID, Text, Anchor, TZ, Lang, Source string
}

type expectedRow struct {
	ID     string       `json:"id"`
	Chunks [][3]any     `json:"chunks"`
	Ranges [][2]*string `json:"ranges"`
}

// acceptedRow is a committed difference from Python on one piece of a corpus row: class
// float-argmax (the codes differ where Go's top two logits are margin apart) or
// confidence-threshold (same code, the lowest token probability on the other side of 0.5).
type acceptedRow struct {
	ID           string  `json:"id"`
	Chunk        int     `json:"chunk"`
	Class        string  `json:"class"`
	PyCode       string  `json:"py_code"`
	GoCode       string  `json:"go_code"`
	PyConfidence float64 `json:"py_confidence"`
	GoConfidence float64 `json:"go_confidence"`
	Margin       float32 `json:"margin"`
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

func rangesJSON(rs []DateRange) [][2]*string {
	out := [][2]*string{}
	for _, r := range rs {
		var pair [2]*string
		for i, d := range []Date{r.Start, r.End} {
			if d != 0 {
				s := d.String()
				pair[i] = &s
			}
		}
		out = append(out, pair)
	}
	return out
}

func parseAnchor(t testing.TB, s string) time.Time {
	t.Helper()
	for _, layout := range []string{"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05.999999Z07:00"} {
		if a, err := time.Parse(layout, s); err == nil {
			return a
		}
	}
	a, err := time.Parse("2006-01-02T15:04:05.999999", s)
	if err != nil {
		t.Fatalf("anchor %q: %v", s, err)
	}
	return a
}

type rowResult struct {
	pieces   []string
	codes    []string
	confs    []float64
	margins  [][]float32
	ranges   [][2]*string
	parseErr error
}

// TestCorpus runs the committed corpus (tools/text2date/corpus.py) and wants Python's pieces,
// codes and ranges exactly, except the differences listed in accepted.jsonl.
func TestCorpus(t *testing.T) {
	rows := readJSONL[corpusRow](t, "../../testdata/text2date/corpus.jsonl")
	exp := readJSONL[expectedRow](t, "../../testdata/text2date/expected.jsonl")
	acc := readJSONL[acceptedRow](t, "../../testdata/text2date/accepted.jsonl")
	if len(rows) != len(exp) {
		t.Fatalf("%d corpus rows, %d expected", len(rows), len(exp))
	}
	p, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	res := make([]rowResult, len(rows))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(runtime.GOMAXPROCS(0), 8) {
		wg.Go(func() {
			for i := range next {
				r := rows[i]
				var rr rowResult
				rr.pieces = Chunks(r.Text)
				for _, piece := range rr.pieces {
					var m []float32
					c, conf := p.code(piece, &m)
					rr.codes, rr.confs, rr.margins = append(rr.codes, c), append(rr.confs, conf), append(rr.margins, m)
				}
				rs, err := p.Parse(r.Text, parseAnchor(t, r.Anchor), r.TZ, DefaultMinConfidence)
				rr.ranges, rr.parseErr = rangesJSON(rs), err
				res[i] = rr
			}
		})
	}
	for i := 0; i < len(rows); i += corpusStride {
		next <- i
	}
	close(next)
	wg.Wait()

	accepted := map[string]acceptedRow{}
	for _, a := range acc {
		accepted[fmt.Sprintf("%s/%d", a.ID, a.Chunk)] = a
	}
	seen, checked := map[string]bool{}, map[string]bool{}
	pieces, codeDiff, threshDiff, rangeDiff, rowsExact := 0, 0, 0, 0, 0
	maxConf := 0.0
	n := 0
	for i := 0; i < len(rows); i += corpusStride {
		r, e, g := rows[i], exp[i], res[i]
		if e.ID != r.ID {
			t.Fatalf("row %d: expected id %s, corpus %s", i, e.ID, r.ID)
		}
		n++
		checked[r.ID] = true
		if g.parseErr != nil {
			t.Errorf("%s: %v", r.ID, g.parseErr)
			continue
		}
		var want []string
		for _, c := range e.Chunks {
			want = append(want, c[0].(string))
		}
		if !slices.Equal(want, g.pieces) {
			t.Errorf("%s: chunks %q, python %q", r.ID, g.pieces, want)
			continue
		}
		rowDiff := false
		for j, c := range e.Chunks {
			pieces++
			pyCode, pyConf := c[1].(string), c[2].(float64)
			key := fmt.Sprintf("%s/%d", r.ID, j)
			class := ""
			switch {
			case pyCode != g.codes[j]:
				class = "float-argmax"
				codeDiff++
			case pyCode != "none" && (pyConf >= DefaultMinConfidence) != (g.confs[j] >= DefaultMinConfidence):
				class = "confidence-threshold"
				threshDiff++
			default:
				maxConf = max(maxConf, math.Abs(pyConf-g.confs[j]))
			}
			if class == "" {
				continue
			}
			rowDiff = true
			a, ok := accepted[key]
			seen[key] = true
			if !ok || a.Class != class || a.PyCode != pyCode || a.GoCode != g.codes[j] {
				b, _ := json.Marshal(acceptedRow{ID: r.ID, Chunk: j, Class: class, PyCode: pyCode, GoCode: g.codes[j],
					PyConfidence: pyConf, GoConfidence: g.confs[j], Margin: slices.Min(g.margins[j])})
				t.Errorf("%s %q: difference not in accepted.jsonl:\n%s", r.ID, g.pieces[j], b)
			}
		}
		if !slices.EqualFunc(e.Ranges, g.ranges, func(a, b [2]*string) bool {
			return eqStr(a[0], b[0]) && eqStr(a[1], b[1])
		}) {
			rangeDiff++
			if !rowDiff {
				t.Errorf("%s %q: ranges %s, python %s", r.ID, r.Text, show(g.ranges), show(e.Ranges))
			}
		}
		if !rowDiff {
			rowsExact++
		}
	}
	for k, a := range accepted {
		if checked[a.ID] && !seen[k] {
			t.Errorf("accepted.jsonl %s: Go now agrees with Python; drop the row", k)
		}
	}
	t.Logf("%d rows, %d pieces: %d code differences, %d threshold differences, %d rows with other ranges; "+
		"rows exact %.3f%%, pieces exact %.3f%%; max confidence difference on equal codes %.3g",
		n, pieces, codeDiff, threshDiff, rangeDiff, 100*float64(rowsExact)/float64(n),
		100*float64(pieces-codeDiff-threshDiff)/float64(pieces), maxConf)
	if maxConf > 1e-4 {
		t.Errorf("confidence differs by %g on an equal code", maxConf)
	}
}

func eqStr(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func show(rs [][2]*string) string {
	b, _ := json.Marshal(rs)
	return string(b)
}
