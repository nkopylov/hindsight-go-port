package difflib

import (
	"math"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRatioTable(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want float64
	}{
		{"abcd", "bcde", 0.75},
		{"John Smith", "Jane Smith", 0.8},
		{"", "", 1.0},
		{"abc", "", 0.0},
		{"", "abc", 0.0},
		{"Dr Waler", "Dr Wall", 0.8},
		{strings.Repeat("x", 250) + "y", "y" + strings.Repeat("x", 240), 0.0040650406504065045},
		{strings.Repeat("x", 250), strings.Repeat("x", 250), 1.0},
		{strings.Repeat("ab", 150), strings.Repeat("ab", 150), 1.0},
		{" abcd", "abcd abcd", 0.7142857142857143},
		{"qabxcd", "abycdf", 0.6666666666666666},
		{"Müller", "Mueller", 0.7692307692307693},
		{"Иван Петров", "Иван Петрович", 0.9166666666666666},
		{"😀a👩‍👩‍👧", "👩‍👩‍👧a😀", 0.7142857142857143},
		{"private Thread currentThread;", "private volatile Thread currentThread;", 0.8656716417910447},
		{"a\xed\xa0\x80b", "a\xed\xa0\x81b", 0.6666666666666666},
		{"a\xed\xa0\x80b", "a\xed\xa0\x80b", 1.0},
		{"\xff", "\xfe", 0.0},
	} {
		if got := Ratio(c.a, c.b); math.Float64bits(got) != math.Float64bits(c.want) {
			t.Errorf("Ratio(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func genText(t *rapid.T, label string) string {
	alpha := rapid.SampledFrom([]string{"ab", "abc ", "xyzw", "aé😀Я"}).Draw(t, label+"_alpha")
	runes := []rune(alpha)
	n := rapid.IntRange(0, 400).Draw(t, label+"_len")
	idx := rapid.SliceOfN(rapid.IntRange(0, len(runes)-1), n, n).Draw(t, label+"_idx")
	out := make([]rune, n)
	for i, k := range idx {
		out[i] = runes[k]
	}
	return string(out)
}

func TestPropRatioRange(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a, b := genText(t, "a"), genText(t, "b")
		if r := Ratio(a, b); r < 0 || r > 1 || math.IsNaN(r) {
			t.Fatalf("Ratio(%q, %q) = %v", a, b, r)
		}
	})
}

func TestPropRatioSelf(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := genText(t, "a")
		if r := Ratio(a, a); r != 1 {
			t.Fatalf("Ratio(%q, itself) = %v", a, r)
		}
	})
}

func TestPropRatioEmpty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := genText(t, "a")
		want := 0.0
		if a == "" {
			want = 1
		}
		if r := Ratio(a, ""); r != want {
			t.Fatalf("Ratio(%q, \"\") = %v, want %v", a, r, want)
		}
	})
}

func BenchmarkRatioNames(b *testing.B) {
	for b.Loop() {
		Ratio("Dr. Katharina Müller-Schmidt", "Katharina Mueller Schmidt")
	}
}
