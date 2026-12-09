//go:build oracle

package difflib

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var alphabets = [][]rune{
	[]rune("ab"),
	[]rune("abc"),
	[]rune("ab "),
	[]rune("abcdefghijklmnopqrstuvwxyz -.'"),
	[]rune("АБВабвгдеёжзий "),
	[]rune("äöüßÄÖÜẞİıσςΣ"),
	[]rune("e\u0301\u0308\u200d\u00a0\u2028\u0085\x1c"),
	[]rune("中文日本語한국어"),
	[]rune("😀👩👧\U0001F3FB\U0010FFFF￾"),
}

var names = []string{
	"John Smith", "Jon Smyth", "Dr. Katharina Müller-Schmidt", "Katharina Mueller", "Иван Петров",
	"Ivan Petrov", "Alice", "alice", "Bob's Burgers", "MindfulRead", "Mindful Read", "Hermes 1.2.4",
	"Hermes 1.2.5", "東京タワー", "Tokyo Tower", "Café Olé", "cafe ole", "Ünal Aydın", "Unal Aydin",
}

type gcase struct {
	label string
	a, b  string
	args  map[string]any
}

func randFrom(r *rand.Rand, alpha []rune, n int) string {
	out := make([]rune, n)
	for i := range out {
		out[i] = alpha[r.IntN(len(alpha))]
	}
	return string(out)
}

func mutate(r *rand.Rand, s string, alpha []rune) string {
	rs := []rune(s)
	for range r.IntN(4) {
		switch k := r.IntN(3); {
		case k == 0 && len(rs) > 0:
			i := r.IntN(len(rs))
			rs = append(rs[:i:i], rs[i+1:]...)
		case k == 1:
			i := r.IntN(len(rs) + 1)
			rs = append(rs[:i:i], append([]rune{alpha[r.IntN(len(alpha))]}, rs[i:]...)...)
		case len(rs) > 0:
			rs[r.IntN(len(rs))] = alpha[r.IntN(len(alpha))]
		}
	}
	return string(rs)
}

// popularB builds b near the autojunk threshold (len 195..305) with one element repeated around
// len/100+1 times, so the "count > ntest" boundary is crossed both ways.
func popularB(r *rand.Rand, alpha []rune) string {
	n := 195 + r.IntN(111)
	ntest := n/100 + 1
	hot := alpha[r.IntN(len(alpha))]
	count := ntest - 1 + r.IntN(3)
	rs := []rune(randFrom(r, []rune("abcdefghijklmnopqrstuvwxyz0123456789АБВГДЕЖЗИЙКЛМНОП中文日本語"), n))
	for range count {
		rs[r.IntN(n)] = hot
	}
	return string(rs)
}

func gen(r *rand.Rand) gcase {
	alpha := alphabets[r.IntN(len(alphabets))]
	switch k := r.IntN(10); k {
	case 0, 1:
		return gcase{label: "short", a: randFrom(r, alpha, r.IntN(12)), b: randFrom(r, alpha, r.IntN(12))}
	case 2:
		a := names[r.IntN(len(names))]
		b := names[r.IntN(len(names))]
		if r.IntN(2) == 0 {
			b = mutate(r, a, alpha)
		}
		return gcase{label: "names", a: a, b: b}
	case 3:
		a := randFrom(r, alpha, r.IntN(60))
		return gcase{label: "edit", a: a, b: mutate(r, a, alpha)}
	case 4:
		b := popularB(r, alpha)
		a := mutate(r, b, alpha)
		if r.IntN(2) == 0 {
			a = randFrom(r, []rune(b), r.IntN(300))
		}
		return gcase{label: "autojunk", a: a, b: b}
	case 5:
		return gcase{label: "long-small-alpha", a: randFrom(r, alpha[:min(2, len(alpha))], r.IntN(600)), b: randFrom(r, alpha[:min(3, len(alpha))], r.IntN(600))}
	case 6:
		n := 198 + r.IntN(5)
		b := randFrom(r, alpha, n)
		return gcase{label: "len200", a: mutate(r, b, alpha), b: b}
	case 7:
		a := randFrom(r, alpha, r.IntN(500))
		return gcase{label: "long-edit", a: a, b: mutate(r, a, alpha)}
	case 8:
		return gcase{label: "repeat", a: strings.Repeat(randFrom(r, alpha, 1+r.IntN(4)), r.IntN(120)), b: strings.Repeat(randFrom(r, alpha, 1+r.IntN(4)), r.IntN(120))}
	default:
		return surrogateCase(r)
	}
}

// surrogateCase builds text with lone surrogates in surrogatepass form (DV-12) through pyjson and
// sends it hex encoded.
func surrogateCase(r *rand.Rand) gcase {
	pieces := []string{`a`, `b`, `\ud800`, `\udbff`, `\udc00`, `😀`, `\ud83d`, `\ude00`, `x`}
	build := func() string {
		var sb strings.Builder
		sb.WriteByte('"')
		for range r.IntN(10) {
			sb.WriteString(pieces[r.IntN(len(pieces))])
		}
		sb.WriteByte('"')
		return sb.String()
	}
	ja, jb := build(), build()
	return gcase{
		label: "surrogates",
		a:     mustLoad(ja),
		b:     mustLoad(jb),
		args:  map[string]any{"a_hex": hex.EncodeToString([]byte(mustLoad(ja))), "b_hex": hex.EncodeToString([]byte(mustLoad(jb)))},
	}
}

func mustLoad(text string) string {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		panic(err)
	}
	return v.(string)
}

func pythonFloat(res oracle.Result) (float64, string) {
	if res.Err != nil {
		return 0, fmt.Sprintf("python raised %s: %s", res.Err.Class, res.Err.Msg)
	}
	f, err := strconv.ParseFloat(string(res.Raw), 64)
	if err != nil {
		return 0, fmt.Sprintf("bad oracle result %s: %v", res.Raw, err)
	}
	return f, ""
}

func TestOracleRatio(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	const chunk = 200_000
	mismatches, labels := 0, map[string]int{}
	for lo := 0; lo < n; lo += chunk {
		m := min(chunk, n-lo)
		cases := make([]gcase, m)
		calls := make([]oracle.BatchCall, m)
		for i := range m {
			c := gen(r)
			if c.args == nil {
				c.args = map[string]any{"a": c.a, "b": c.b}
			}
			cases[i] = c
			calls[i] = oracle.BatchCall{Fn: "difflib.ratio", Args: c.args}
		}
		res, err := pool.CallMany(context.Background(), calls, 500)
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		for i, want := range res {
			c := cases[i]
			labels[c.label]++
			w, msg := pythonFloat(want)
			got := Ratio(c.a, c.b)
			if msg == "" && math.Float64bits(w) != math.Float64bits(got) {
				msg = fmt.Sprintf("python %v, go %v", w, got)
			}
			if msg != "" {
				mismatches++
				if mismatches <= 20 {
					a, _ := json.Marshal(c.args)
					t.Errorf("case %d %s(%.400s): %s", lo+i, c.label, a, msg)
				}
			}
		}
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, labels[k])
	}
	t.Logf("target Ratio: %d cases, %d mismatches; %s", n, mismatches, strings.Join(parts, " "))
}

// FuzzDiffRatio compares Ratio with the oracle on fuzzer-built pairs.
func FuzzDiffRatio(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	f.Add("John Smith", "Jane Smith")
	f.Add("", "")
	f.Add(strings.Repeat("x", 250)+"y", "y"+strings.Repeat("x", 240))
	f.Add(" abcd", "abcd abcd")
	f.Fuzz(func(t *testing.T, a, b string) {
		if !utf8.ValidString(a) || !utf8.ValidString(b) {
			return
		}
		res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{{Fn: "difflib.ratio", Args: map[string]any{"a": a, "b": b}}})
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		w, msg := pythonFloat(res[0])
		if got := Ratio(a, b); msg == "" && math.Float64bits(w) != math.Float64bits(got) {
			msg = fmt.Sprintf("python %v, go %v", w, got)
		}
		if msg != "" {
			t.Errorf("Ratio(%q, %q): %s", a, b, msg)
		}
	})
}
