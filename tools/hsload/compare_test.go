package main

import (
	"os"
	"path/filepath"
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
