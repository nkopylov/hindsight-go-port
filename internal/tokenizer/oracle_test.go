//go:build oracle

package tokenizer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type oracleCase struct {
	call  oracle.BatchCall
	label string
	local func() any
}

type truncOut struct {
	Text           string `json:"text"`
	OriginalTokens int    `json:"original_tokens"`
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	type target struct {
		name string
		gen  func(r *rand.Rand) oracleCase
	}
	var targets []target
	for _, name := range append(slices.Clone(supported), Jev) {
		e := mustGet(t, name)
		targets = append(targets,
			target{"Count/" + name, func(r *rand.Rand) oracleCase { return genCount(r, e) }},
			target{"Truncate/" + name, func(r *rand.Rand) oracleCase { return genTruncate(r, e) }},
			target{"TruncateMany/" + name, func(r *rand.Rand) oracleCase { return genTruncateMany(r, e) }},
			target{"Surrogates/" + name, func(r *rand.Rand) oracleCase { return genSurrogates(r, e) }},
		)
	}
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			cases := make([]oracleCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range n {
				cases[i] = tg.gen(r)
				calls[i] = cases[i].call
			}
			res, err := pool.CallMany(context.Background(), calls, 200)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches, labels := 0, map[string]int{}
			for i, want := range res {
				labels[cases[i].label]++
				if msg := compare(want, cases[i].local()); msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(calls[i].Args)
						t.Errorf("case %d %s(%.400s): %s", i, calls[i].Fn, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; %s", tg.name, n, mismatches, summary(labels))
		})
	}
}

func TestOracleUnknownEncoding(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 1})
	for _, name := range []string{"nope", "p50k_base", "O200K_BASE"} {
		_, err := pool.Call(context.Background(), "tokenizer.count", map[string]any{"text": "x", "encoding": name})
		oe, ok := err.(*oracle.Error)
		if !ok || oe.Class != "ValueError" {
			t.Errorf("python count with %q: %v, want ValueError", name, err)
		}
		if _, err := GetModel(name); err == nil || err.Error() != oe.Msg {
			t.Errorf("GetModel(%q): %v, python: %s", name, err, oe.Msg)
		}
	}
}

// TestOracleCodePoints puts every code point into letter, digit, case and space contexts.
func TestOracleCodePoints(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, name := range []string{"o200k_base", "cl100k_base", "qwen3.5", "hs-decide-1-flash", Jev} {
		e := mustGet(t, name)
		t.Run(name, func(t *testing.T) {
			var calls []oracle.BatchCall
			var texts []string
			for c := rune(0); c <= utf8.MaxRune; c++ {
				if c >= 0xD800 && c <= 0xDFFF {
					continue
				}
				x := string(c)
				s := "a" + x + "a 1" + x + "1 A" + x + "'s " + x + "\n" + x + x + "b"
				texts = append(texts, s)
				calls = append(calls, oracle.BatchCall{Fn: "tokenizer.count", Args: map[string]any{"text": s, "encoding": name}})
			}
			res, err := pool.CallMany(context.Background(), calls, 2000)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches := 0
			for i, want := range res {
				if msg := compare(want, e.Count(texts[i])); msg != "" {
					mismatches++
					if mismatches <= 20 {
						t.Errorf("%+q: %s", texts[i], msg)
					}
				}
			}
			t.Logf("target CodePoints/%s: %d cases, %d mismatches", name, len(calls), mismatches)
		})
	}
}

// TestOracleTokens reads every token of the Qwen vocabulary, also those no merge makes, as a text.
func TestOracleTokens(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	e := mustGet(t, "qwen3.5")
	var calls []oracle.BatchCall
	var texts []string
	for r := range e.ranks.len() {
		if s := e.ranks.token(r); utf8.ValidString(s) {
			texts = append(texts, s)
			calls = append(calls, oracle.BatchCall{Fn: "tokenizer.count", Args: map[string]any{"text": s, "encoding": e.Name()}})
		}
	}
	res, err := pool.CallMany(context.Background(), calls, 2000)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	for i, want := range res {
		if msg := compare(want, e.Count(texts[i])); msg != "" {
			t.Errorf("%+q: %s", texts[i], msg)
		}
	}
	t.Logf("%d tokens", len(calls))
}

func compare(want oracle.Result, got any) string {
	if want.Err != nil {
		return fmt.Sprintf("python raised %s: %s", want.Err.Class, want.Err.Msg)
	}
	var w any
	if err := json.Unmarshal(want.Raw, &w); err != nil {
		return fmt.Sprintf("bad oracle result: %v", err)
	}
	var g any
	raw, _ := json.Marshal(got)
	if err := json.Unmarshal(raw, &g); err != nil {
		return fmt.Sprintf("bad local result: %v", err)
	}
	wb, _ := json.Marshal(w)
	gb, _ := json.Marshal(g)
	if string(wb) != string(gb) {
		return fmt.Sprintf("\npython %.600s\n    go %.600s", wb, gb)
	}
	return ""
}

func summary(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, " ")
}

func genCount(r *rand.Rand, e *Encoding) oracleCase {
	s, label := randText(r, sizeFor(r, r.IntN(5)))
	return oracleCase{
		call:  oracle.BatchCall{Fn: "tokenizer.count", Args: map[string]any{"text": s, "encoding": e.Name()}},
		label: label,
		local: func() any { return e.Count(s) },
	}
}

func genTruncate(r *rand.Rand, e *Encoding) oracleCase {
	bi := r.IntN(len(budgets))
	n := budgets[bi]
	s, label := e.randText(r, sizeFor(r, bi))
	return oracleCase{
		call:  oracle.BatchCall{Fn: "tokenizer.truncate", Args: map[string]any{"text": s, "max_tokens": n, "encoding": e.Name()}},
		label: fmt.Sprintf("budget%d/%s", n, label),
		local: func() any { tr := e.Truncate(s, n); return truncOut(tr) },
	}
}

func genTruncateMany(r *rand.Rand, e *Encoding) oracleCase {
	n := []int{-3, 0, 1, 5, 64}[r.IntN(5)]
	texts := make([]string, r.IntN(6))
	for i := range texts {
		texts[i], _ = e.randText(r, sizeFor(r, r.IntN(4)))
	}
	return oracleCase{
		call:  oracle.BatchCall{Fn: "tokenizer.truncate_many", Args: map[string]any{"texts": texts, "max_tokens": n, "encoding": e.Name()}},
		label: fmt.Sprintf("budget%d", n),
		local: func() any {
			out := []truncOut{}
			for _, tr := range e.TruncateMany(texts, n) {
				out = append(out, truncOut(tr))
			}
			return out
		},
	}
}

// genSurrogates sends text with lone surrogates in surrogatepass UTF-8 (DV-12), hex encoded.
func genSurrogates(r *rand.Rand, e *Encoding) oracleCase {
	s := e.withSurrogates(r)
	h := hex.EncodeToString([]byte(s))
	switch r.IntN(3) {
	case 0:
		return oracleCase{
			call:  oracle.BatchCall{Fn: "tokenizer.count", Args: map[string]any{"text_hex": h, "encoding": e.Name()}},
			label: "count",
			local: func() any { return e.Count(s) },
		}
	case 1:
		n := []int{0, 1, 2, 3, 5, 64}[r.IntN(6)]
		return oracleCase{
			call:  oracle.BatchCall{Fn: "tokenizer.truncate", Args: map[string]any{"text_hex": h, "max_tokens": n, "encoding": e.Name()}},
			label: "truncate",
			local: func() any {
				tr := e.Truncate(s, n)
				return truncOut{hex.EncodeToString([]byte(tr.Text)), tr.OriginalTokens}
			},
		}
	default:
		n := []int{0, 1, 2, 5, 64}[r.IntN(5)]
		texts := []string{s, e.withSurrogates(r)}
		hs := []string{h, hex.EncodeToString([]byte(texts[1]))}
		return oracleCase{
			call:  oracle.BatchCall{Fn: "tokenizer.truncate_many", Args: map[string]any{"texts_hex": hs, "max_tokens": n, "encoding": e.Name()}},
			label: "truncate_many",
			local: func() any {
				out := []truncOut{}
				for _, tr := range e.TruncateMany(texts, n) {
					out = append(out, truncOut{hex.EncodeToString([]byte(tr.Text)), tr.OriginalTokens})
				}
				return out
			},
		}
	}
}

func surrogatePass(c rune) string {
	return string([]byte{0xED, byte(0x80 | (c>>6)&0x3F), byte(0x80 | c&0x3F)})
}

func withSurrogates(r *rand.Rand) string {
	var b strings.Builder
	for range 1 + r.IntN(6) {
		s, _ := randText(r, r.IntN(12))
		b.WriteString(s)
		switch r.IntN(4) {
		case 0:
			b.WriteString(surrogatePass(rune(0xD800 + r.IntN(0x400))))
		case 1:
			b.WriteString(surrogatePass(rune(0xDC00 + r.IntN(0x400))))
		case 2:
			b.WriteString(surrogatePass(rune(0xD800+r.IntN(0x400))) + surrogatePass(rune(0xDC00+r.IntN(0x400))))
		default:
			b.WriteString(surrogatePass(rune(0xDC00+r.IntN(0x400))) + surrogatePass(rune(0xD800+r.IntN(0x400))))
		}
	}
	return b.String()
}

// sizeFor picks a length in code points by budget index: the larger budgets get texts long
// enough to be cut by them.
func sizeFor(r *rand.Rand, bi int) int {
	switch bi {
	case 0, 1:
		return r.IntN(40)
	case 2:
		return r.IntN(120)
	case 3:
		return r.IntN(600)
	default:
		if r.IntN(25) == 0 {
			return 30000 + r.IntN(40000)
		}
		return r.IntN(2000)
	}
}

var pools = []string{
	"abc XYZ ", "Hello, World! ", "Привет мир ", "Ёжик в тумане. ", "Größe ß ", "Übermorgen ", "東京 ", "中文 汉字，标点",
	"日本語のテキスト。", "مرحبا بالعالم ", "שלום ", "नमस\u094dत\u0947 ", "สว\u0e31สด\u0e35 ", "한국어 ", "🧠👍🏽 ", "👨\u200d👩\u200d👧\u200d👦",
	"\U0001f1e9\U0001f1ea", "  \n\t", "\r\n", "\n\n\n", "   ", "\t\t", "\u00a0", "\u2028\u2029", "\u3000", "\u0085", "\x0b\x0c",
	"0123456789", "١٢٣٤", "½²Ⅻ", ".,!?;:'\"()-", "{}[]<>/\\|@#$%^&*_+=~`", "<|endoftext|>", "<|fim_prefix|>",
	"<|endofprompt|>", "'s", "'t", "'re", "'ve", "'m", "'ll", "'d", "'S", "'LL", "'Re", "'\u017f", "'\u212a", "'\u0130", "don't I'll we've ", "\u0301", "e\u0301",
	"a\u0308o\u0308", "İı", "ﬁ", "ΣΊΣΥΦΟΣ σς", "\x00", "\x1c\x1d\x1e\x1f", "\ufeff", "\u200b", "\ufffd", "x",
	"https://example.com/a?b=c ", "func main() {\n\treturn nil\n}\n", "    indented\n", "CamelCaseWord ", "snake_case_word ",
	"ALLCAPS ", "MiXeD ", "3.14159 ", "1,000,000 ", "2026-12-05T10:00:00Z ",
}

var ranges = [][2]rune{
	{0x20, 0x7e}, {0x00, 0x1f}, {0x80, 0xff}, {0x100, 0x24f}, {0x300, 0x36f}, {0x370, 0x3ff}, {0x400, 0x4ff},
	{0x590, 0x6ff}, {0x900, 0x97f}, {0xe00, 0xe7f}, {0x1100, 0x11ff}, {0x2000, 0x206f}, {0x2070, 0x2bff},
	{0x3000, 0x30ff}, {0x4e00, 0x9fff}, {0xac00, 0xd7a3}, {0xe000, 0xf8ff}, {0xf900, 0xfffd}, {0x1f300, 0x1faff},
	{0x10000, 0x1ffff}, {0x20000, 0x3ffff}, {0xe0000, 0xe01ef}, {0x0, 0x10ffff},
}

// normalizes is false for a run of over 30 combining marks, which Go normalizes in another way (DV-DM1).
func (e *Encoding) normalizes(s string) bool {
	return !e.nfc || strings.Count(norm.NFC.String(s), "\u034f") == strings.Count(s, "\u034f")
}

func (e *Encoding) randText(r *rand.Rand, size int) (string, string) {
	for {
		if s, label := randText(r, size); e.normalizes(s) {
			return s, label
		}
	}
}

func (e *Encoding) withSurrogates(r *rand.Rand) string {
	for {
		if s := withSurrogates(r); e.normalizes(s) {
			return s
		}
	}
}

// randText returns a string of about size code points, built from pools of real text, single
// code points from many blocks, runs of one character, or a mix.
func randText(r *rand.Rand, size int) (string, string) {
	var b strings.Builder
	mode := r.IntN(10)
	label := []string{"pools", "pools", "pools", "pools", "codepoints", "codepoints", "runs", "mixed", "mixed", "mixed"}[mode]
	for n := 0; n < size; {
		var piece string
		switch {
		case label == "pools" || (label == "mixed" && r.IntN(2) == 0):
			p := pools[r.IntN(len(pools))]
			k := 1 + r.IntN(utf8.RuneCountInString(p))
			piece = string([]rune(p)[:k])
		case label == "runs":
			c := []rune(pools[r.IntN(len(pools))])
			piece = strings.Repeat(string(c[r.IntN(len(c))]), 1+r.IntN(30))
		default:
			piece = string(randRune(r))
		}
		b.WriteString(piece)
		n += utf8.RuneCountInString(piece)
	}
	return b.String(), label
}

func randRune(r *rand.Rand) rune {
	for {
		rg := ranges[r.IntN(len(ranges))]
		c := rg[0] + rune(r.IntN(int(rg[1]-rg[0]+1)))
		if c < 0xD800 || c > 0xDFFF {
			return c
		}
	}
}
