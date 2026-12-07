//go:build oracle

package tags

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

const minFuzzyCases = 20000

var (
	fuzzyBases = []string{"typescript", "mongo", "mongoose", "kafka", "postgres", "react", "alice", "alicia",
		"Москва", "москвич", "straße", "strasse", "İstanbul", "istanbul", "日本語", "naïve", "café", "k8s", "k9s",
		"the", "ts", "a", "", "x_y", "foo-bar", "it's", "🐦 wren", "wren", "éclair", "ǅemal", "ΣΊΣΥΦΟΣ"}
	fuzzySpaces = []string{"", "user", "name", "scope", "User", "ns:sub"}
	fuzzyNoise  = []rune("aeiouxyzAEZ_-:' .9ßİıσςΣ😀́\u001c \t日й")
)

func mutate(r *rand.Rand, s string) string {
	rs := []rune(s)
	for range r.IntN(3) {
		switch op := r.IntN(5); {
		case op == 0 && len(rs) > 0:
			i := r.IntN(len(rs))
			rs = append(rs[:i], rs[i+1:]...)
		case op == 1:
			i := r.IntN(len(rs) + 1)
			rs = append(rs[:i], append([]rune{fuzzyNoise[r.IntN(len(fuzzyNoise))]}, rs[i:]...)...)
		case op == 2 && len(rs) > 0:
			rs[r.IntN(len(rs))] = fuzzyNoise[r.IntN(len(fuzzyNoise))]
		case op == 3:
			rs = []rune(strings.ToUpper(string(rs)))
		}
	}
	out := string(rs)
	if r.IntN(6) == 0 {
		out = []string{" ", "\t", " ", "\u001f"}[r.IntN(4)] + out + " "
	}
	return out
}

func genTag(r *rand.Rand) string {
	v := fuzzyBases[r.IntN(len(fuzzyBases))]
	if r.IntN(2) == 0 {
		v = mutate(r, v)
	}
	if r.IntN(3) == 0 {
		v = fuzzySpaces[r.IntN(len(fuzzySpaces))] + ":" + v
	}
	return v
}

func genVocabulary(r *rand.Rand) []string {
	out := make([]string, r.IntN(16))
	for i := range out {
		out[i] = genTag(r)
	}
	if r.IntN(3) == 0 {
		base := fuzzyBases[r.IntN(len(fuzzyBases))]
		for i := range 2 + r.IntN(8) {
			out = append(out, base+string(rune('0'+i)))
		}
	}
	return out
}

func genToken(r *rand.Rand, vocab []string) string {
	if len(vocab) > 0 && r.IntN(3) == 0 {
		return strings.TrimRight(vocab[len(vocab)-1-r.IntN(min(3, len(vocab)))], "0123456789")
	}
	if len(vocab) > 0 && r.IntN(2) == 0 {
		return mutate(r, vocab[r.IntN(len(vocab))])
	}
	return genTag(r)
}

func genFuzzyGroup(r *rand.Rand, vocab []string, depth int) map[string]any {
	if depth <= 1 || r.IntN(2) == 0 {
		tokens := make([]string, r.IntN(4))
		for i := range tokens {
			tokens[i] = genToken(r, vocab)
		}
		leaf := map[string]any{"tags": tokens, "match": string(Matches[r.IntN(len(Matches))])}
		if r.IntN(5) != 0 {
			leaf["resolve"] = "fuzzy"
		}
		return leaf
	}
	switch r.IntN(3) {
	case 0, 1:
		children := make([]any, 1+r.IntN(3))
		for i := range children {
			children[i] = genFuzzyGroup(r, vocab, depth-1)
		}
		return map[string]any{[]string{"and", "or"}[r.IntN(2)]: children}
	}
	return map[string]any{"not": genFuzzyGroup(r, vocab, depth-1)}
}

func genFuzzyGroups(r *rand.Rand, vocab []string) []any {
	out := make([]any, r.IntN(3))
	for i := range out {
		out[i] = genFuzzyGroup(r, vocab, 1+r.IntN(3))
	}
	return out
}

func fuzzyErrAnswer(err error) answer {
	var re *ResolutionError
	if errors.As(err, &re) {
		return answer{class: "TagResolutionError", msg: re.Msg}
	}
	return errAnswer(err)
}

var fuzzyTargets = []target{
	{"trigram_set", func(r *rand.Rand) testCase {
		s := genTag(r) + []string{"", " " + genTag(r), "_" + genTag(r)}[r.IntN(3)]
		return testCase{oracle.BatchCall{Fn: "tags.trigram_set", Args: map[string]any{"text": s}},
			func() answer { return answer{value: TrigramSet(s).Sorted()} }}
	}},
	{"trigram_similarity", func(r *rand.Rand) testCase {
		a := genTag(r)
		b := mutate(r, a)
		if r.IntN(3) == 0 {
			b = genTag(r)
		}
		return testCase{oracle.BatchCall{Fn: "tags.trigram_similarity", Args: map[string]any{"a": a, "b": b}},
			func() answer { return answer{value: TrigramSimilarity(a, b)} }}
	}},
	{"expand_token", func(r *rand.Rand) testCase {
		vocab := genVocabulary(r)
		tok := genToken(r, vocab)
		return testCase{oracle.BatchCall{Fn: "tags.expand_token", Args: map[string]any{"token": tok, "vocabulary": vocab}},
			func() answer { return answer{value: ExpandToken(tok, vocab)} }}
	}},
	{"needs_resolution", func(r *rand.Rand) testCase {
		raw, _ := json.Marshal(genFuzzyGroups(r, nil))
		return testCase{oracle.BatchCall{Fn: "tags.needs_resolution", Args: map[string]any{"groups": json.RawMessage(raw)}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				return answer{value: NeedsResolution(g)}
			}}
	}},
	{"resolve_groups", func(r *rand.Rand) testCase {
		vocab := genVocabulary(r)
		raw, _ := json.Marshal(genFuzzyGroups(r, vocab))
		return testCase{oracle.BatchCall{Fn: "tags.resolve_groups", Args: map[string]any{"groups": json.RawMessage(raw), "vocabulary": vocab}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				out, err := ResolveGroups(g, vocab)
				if err != nil {
					return fuzzyErrAnswer(err)
				}
				return answer{value: out}
			}}
	}},
}

func TestOracleFuzzy(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range fuzzyTargets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), max(oracletest.N(), minFuzzyCases)
			cases := make([]testCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range cases {
				cases[i] = tg.gen(r)
				calls[i] = cases[i].call
			}
			res, err := pool.CallMany(context.Background(), calls, 500)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches, outcomes := 0, map[string]int{}
			for i, want := range res {
				if want.Err != nil {
					outcomes[want.Err.Class]++
				} else {
					outcomes["ok"]++
				}
				if msg := compare(want, cases[i].local()); msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(cases[i].call.Args)
						t.Errorf("case %d args %s: %s", i, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; python outcomes %v", tg.name, n, mismatches, outcomes)
		})
	}
}
