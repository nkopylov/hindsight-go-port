package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestJaccard(t *testing.T) {
	a, b, c := result{"a", "1/2"}, result{"b", "1/2"}, result{"c", "/2"}
	for _, x := range []struct {
		a, b         []result
		want         float64
		common, same int
	}{
		{nil, nil, 1, 0, 0},
		{[]result{a, b}, []result{b, a}, 1, 2, 2},
		{[]result{a, b}, []result{{"b", "1/3"}, c}, 1.0 / 3, 1, 0},
		{[]result{a}, nil, 0, 0, 0},
	} {
		if v, common, same := jaccard(x.a, x.b); v != x.want || common != x.common || same != x.same {
			t.Errorf("jaccard(%v, %v) = %v, %d, %d, want %v, %d, %d", x.a, x.b, v, common, same, x.want, x.common, x.same)
		}
	}
}

func TestMedian(t *testing.T) {
	for _, c := range []struct {
		xs   []float64
		want float64
	}{{[]float64{3}, 3}, {[]float64{4, 1}, 2.5}, {[]float64{9, 1, 2}, 2}} {
		if got := median(c.xs); got != c.want {
			t.Errorf("median(%v) = %v, want %v", c.xs, got, c.want)
		}
	}
}

func TestSpread(t *testing.T) {
	for n := 1; n < 200; n++ {
		xs := make([]string, n)
		for i := range xs {
			xs[i] = string(rune(i + 1))
		}
		spread(xs)
		seen := map[string]bool{}
		for _, x := range xs {
			seen[x] = true
		}
		if len(seen) != n {
			t.Fatalf("spread of %d lost %d", n, n-len(seen))
		}
	}
}

// The data set is downloaded by the first benchmark run; without it there is nothing to check.
func TestDefaultLoadFits(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "runs", "cache", "locomo10.json"))
	if err != nil {
		t.Skip(err)
	}
	for _, c := range []struct{ convs, n, warm int }{{5, 80, 10}, {2, 8, 3}} {
		d, err := buildData(raw, c.convs)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%d conversations: %d sessions, %d retain texts, %d queries without a date, %d with", c.convs, len(d.seed), len(d.retain), d.plainQ, d.datedQ)
		if _, err := d.phases(c.n, c.warm, 8); err != nil {
			t.Error(err)
		}
	}
}

func TestPgStream(t *testing.T) {
	msg := func(typ byte, body string) string {
		return string(typ) + string(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))) + body
	}
	in := "\x00\x00\x00\x08\x04\xd2\x16\x2f" + "\x00\x00\x00\x09\x00\x03\x00\x00\x00" +
		msg('P', "s1\x00SELECT 1\x00\x00\x00") + msg('S', "") + msg('B', "\x00s1\x00") + msg('E', "\x00") + msg('Q', "BEGIN\x00")
	p := &pgStream{names: map[string]string{}}
	var got []stmt
	for i := range in {
		got = append(got, p.feed([]byte(in[i:i+1]))...)
	}
	if want := []stmt{{"SELECT 1", "parse"}, {"SELECT 1", "run"}, {"BEGIN", "run"}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestCovered(t *testing.T) {
	xs := []*exchange{{To: "postgres", Start: 5, End: 15}, {To: "stub", Start: 12, End: 30}, {To: "postgres", Start: 0, End: 8}, {To: "postgres", Start: 40, End: 0}}
	if got := covered(xs, 2, 20, "postgres"); got != 13 {
		t.Errorf("postgres: %d", got)
	}
	if got := covered(xs, 2, 20, "postgres", "stub"); got != 18 {
		t.Errorf("both: %d", got)
	}
}

func TestCPUSets(t *testing.T) {
	for _, c := range []struct {
		siblings       string
		cpus, ncpu     int
		server, others string
	}{{"0-1", 2, 4, "0,1", "2,3"}, {"0,2", 2, 4, "0,2", "1,3"}, {"0", 2, 4, "0,1", "2,3"}, {"0,4", 3, 8, "0,1,2", "3,4,5,6,7"}} {
		if s, o := cpuSets(c.siblings, c.cpus, c.ncpu); s != c.server || o != c.others {
			t.Errorf("%+v: got %s and %s", c, s, o)
		}
	}
}

func TestFillDoc(t *testing.T) {
	run := func(server string, ms float64) *serverRun {
		return &serverRun{Server: server, LoadStart: "0.1 0 0", Phases: []*phaseResult{{Kind: "recall", Conc: 1, MS: []float64{ms, ms}, WallS: 1}}}
	}
	r := &compareRun{Kind: "full", Rounds: []*serverRun{run("python", 10), run("go", 20)}, Settings: map[string]any{"concurrency": 8}}
	doc := filepath.Join(t.TempDir(), "doc.md")
	if err := os.WriteFile(doc, []byte("# T\n\n> **No final numbers yet.** a\n> b\n\nText.\n\n## Results\n\nTo be filled in.\n\n## Not measured\n\n- x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := fillDoc(doc, "raw.json", r); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(doc)
	s := string(b)
	if !strings.HasPrefix(s, "# T\n\nText.\n\n## Results\n") || !strings.HasSuffix(s, "\n## Not measured\n\n- x\n") || strings.Contains(s, "filled in") {
		t.Errorf("document:\n%s", s)
	}
	for _, want := range []string{"| Recall, no date, p50 | 10.0 ms | – | 20.0 ms | **2.0× worse** |", "- Recall, no date, p50: Python 10.0 ms, the port 20.0 ms.\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	r.Kind = "smoke"
	if fillDoc(doc, "raw.json", r) == nil {
		t.Error("a smoke run went into the document")
	}
}
