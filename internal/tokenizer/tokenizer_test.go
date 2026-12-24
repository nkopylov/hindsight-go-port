package tokenizer

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
)

var budgets = []int{0, 1, 5, 64, 8192}

type corpusRow struct {
	Text     string              `json:"text"`
	Count    map[string]int      `json:"count"`
	Truncate map[string][][2]int `json:"truncate"`
}

func mustGet(t testing.TB, name string) *Encoding {
	t.Helper()
	e, err := GetModel(name)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestCorpus(t *testing.T) {
	data, err := os.ReadFile("../../testdata/tokenizer/corpus.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	rows, bad := 0, 0
	for sc.Scan() {
		var r corpusRow
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		rows++
		for _, name := range []string{"o200k_base", "cl100k_base"} {
			e := mustGet(t, name)
			if got := e.Count(r.Text); got != r.Count[name] {
				bad++
				t.Errorf("%s Count(%.80q) = %d, want %d", name, r.Text, got, r.Count[name])
			}
			for i, n := range budgets {
				want := Truncation{Text: r.Text[:r.Truncate[name][i][0]], OriginalTokens: r.Truncate[name][i][1]}
				if got := e.Truncate(r.Text, n); got != want {
					bad++
					t.Errorf("%s Truncate(%.80q, %d) = %+v, want %+v", name, r.Text, n, got, want)
				}
			}
		}
		if bad > 20 {
			t.FailNow()
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if rows != 3011 {
		t.Fatalf("corpus has %d rows, want 3011", rows)
	}
}

func TestTruncateCharacterBoundary(t *testing.T) {
	e := mustGet(t, Default)
	cases := []struct {
		text string
		n    int
		want Truncation
	}{
		{"hello 🧠", 2, Truncation{"hello ", 4}},
		{"hello 🧠", 4, Truncation{"hello 🧠", 4}},
		{"hello 🧠", -1, Truncation{"", 4}},
		{"abc", 0, Truncation{"", 1}},
		{"", 5, Truncation{"", 0}},
		{"<|endoftext|> special", 100, Truncation{"<|endoftext|> special", 8}},
	}
	for _, c := range cases {
		if got := e.Truncate(c.text, c.n); got != c.want {
			t.Errorf("Truncate(%q, %d) = %+v, want %+v", c.text, c.n, got, c.want)
		}
	}
	many := e.TruncateMany([]string{"hello 🧠", "abc"}, -3)
	if len(many) != 2 || many[0] != (Truncation{"", 4}) || many[1] != (Truncation{"", 1}) {
		t.Errorf("TruncateMany negative budget = %+v", many)
	}
	if got := e.TruncateMany(nil, 3); len(got) != 0 {
		t.Errorf("TruncateMany(nil) = %+v", got)
	}
}

func TestLongPiece(t *testing.T) {
	s := strings.Repeat("x", 100000) + " " + strings.Repeat("ab", 30000)
	for name, want := range map[string]int{"o200k_base": 27501, "cl100k_base": 42500} {
		e := mustGet(t, name)
		if got := e.Truncate(s, 9999); got != (Truncation{s[:79992], want}) {
			t.Errorf("%s Truncate = %d bytes, %d tokens; want 79992, %d", name, len(got.Text), got.OriginalTokens, want)
		}
	}
}

func unhex(t *testing.T, s string) string {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Lone surrogates arrive in surrogatepass form (DV-12); expectations taken from toktok 0.5.0.
func TestLoneSurrogates(t *testing.T) {
	e := mustGet(t, Default)
	cases := []struct {
		in       string
		n        int
		count    int
		single   string
		manyText string
	}{
		{"eda0be", 1, 1, "eda0be", "efbfbd"},
		{"eda0be6162632064656620676869", 2, 4, "efbfbd616263", "efbfbd616263"},
		{"eda0be6162632064656620676869", 100, 4, "eda0be6162632064656620676869", "efbfbd6162632064656620676869"},
		{"616263eda0beedb080646566", 3, 4, "616263f09fa080", "616263f09fa080"},
		{"616263eda0beedb080646566", 4, 4, "616263eda0beedb080646566", "616263f09fa080646566"},
	}
	for _, c := range cases {
		in := unhex(t, c.in)
		if got := e.Count(in); got != c.count {
			t.Errorf("Count(%s) = %d, want %d", c.in, got, c.count)
		}
		if got := e.Truncate(in, c.n); got != (Truncation{unhex(t, c.single), c.count}) {
			t.Errorf("Truncate(%s, %d) = %x %d, want %s", c.in, c.n, got.Text, got.OriginalTokens, c.single)
		}
		if got := e.TruncateMany([]string{in}, c.n); got[0] != (Truncation{unhex(t, c.manyText), c.count}) {
			t.Errorf("TruncateMany(%s, %d) = %x %d, want %s", c.in, c.n, got[0].Text, got[0].OriginalTokens, c.manyText)
		}
	}
}

func TestGet(t *testing.T) {
	for _, name := range []string{"o200k_base", "cl100k_base"} {
		if e := mustGet(t, name); e.Name() != name {
			t.Errorf("Name() = %q, want %q", e.Name(), name)
		}
	}
	a, b := mustGet(t, Default), mustGet(t, "o200k_base")
	if a != b {
		t.Error("Get does not reuse the loaded encoding")
	}
	for _, name := range []string{"", "nope", "p50k_base", "r50k_base", "jev", "embeddinggemma-2", "O200K_BASE"} {
		_, err := Get(name)
		var u *UnknownEncodingError
		if !errors.As(err, &u) || u.Name != name {
			t.Errorf("Get(%q) error = %v, want *UnknownEncodingError", name, err)
		}
	}
	_, err := Get("it's")
	if want := `Unknown tokenizer encoding "it's". Available: o200k_base, cl100k_base, o200k_harmony, qwen3.5, hs-decide-1-flash.`; err == nil || err.Error() != want {
		t.Errorf("error text = %v, want %s", err, want)
	}
}

func TestEmbeddingEncoding(t *testing.T) {
	for model, want := range map[string]string{
		"text-embedding-3-small":        "cl100k_base",
		"text-embedding-3-large":        "cl100k_base",
		"text-embedding-ada-002":        "cl100k_base",
		"openai/text-embedding-3-small": "",
		"Text-Embedding-3-Small":        "",
		"text-embedding-3-small ":       "",
		"":                              "",
	} {
		if got := EmbeddingEncoding(model); got != want {
			t.Errorf("EmbeddingEncoding(%q) = %q, want %q", model, got, want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	e := mustGet(t, "cl100k_base")
	want := e.Count("Привет, мир! 🧠 naïve café")
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 200 {
				if got := e.Count("Привет, мир! 🧠 naïve café"); got != want {
					t.Errorf("concurrent Count = %d, want %d", got, want)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestSurelyFitsNeverPromisesTooMuch(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	pieces := []string{"a", "Zq", "qX", "\n", " ", "!", "7", "é", "漢", "😀", "\xff", "\xed\xa0\x80", "'s", "XZQJ", "xQzJ", "ß"}
	for _, name := range []string{"cl100k_base", "o200k_base", Jev} {
		e, err := GetModel(name)
		if err != nil {
			t.Fatal(err)
		}
		for range 5000 {
			var b strings.Builder
			for range rnd.IntN(12) {
				b.WriteString(pieces[rnd.IntN(len(pieces))])
			}
			text := b.String()
			limit := rnd.IntN(120)
			if n := e.Count(text); n > limit && e.SurelyFits(text, limit) {
				t.Fatalf("%s: %q has %d tokens, more than %d", name, text, n, limit)
			}
		}
	}
}
