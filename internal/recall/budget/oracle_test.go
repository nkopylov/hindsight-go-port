package budget

import (
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func enc(t testing.TB) *tokenizer.Encoding {
	e, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func truncateWith(e *tokenizer.Encoding) func(string, int) string {
	return func(s string, n int) string { return e.Truncate(s, n).Text }
}

var words = []string{"one", "two", "three", "Grüße", "日本語", "привет", " ", "  ", "\n", "a", "😀", "<|endoftext|>",
	"supercalifragilistic", ".", "1234567", "퟿"}

func genText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(12) {
		b.WriteString(words[r.IntN(len(words))])
		if r.IntN(2) == 0 {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func genIDs(r *rand.Rand, pool []string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = pool[r.IntN(len(pool))]
	}
	return out
}

var idPool = []string{"a", "b", "c", "d", "e", "f", "g", "h"}

func genTexts(r *rand.Rand) (map[string]string, []any) {
	m := map[string]string{}
	pairs := []any{}
	for _, id := range idPool {
		if r.IntN(4) > 0 {
			m[id] = genText(r)
			pairs = append(pairs, []any{id, m[id]})
		}
	}
	return m, pairs
}

func TestOracleFactBudgets(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	e := enc(t)
	var cases []oracletest.Case
	for range n {
		ids := genIDs(r, idPool, r.IntN(9))
		texts, pairs := genTexts(r)
		maxTokens := r.IntN(40) - 3
		cases = append(cases, oracletest.Case{Fn: "recall.select_facts_within_budget",
			Args: map[string]any{"ids": ids, "texts": pairs, "max_tokens": maxTokens}, Want: func() any {
				s := SelectFactsWithinBudget(ids, texts, maxTokens, e.Count)
				return map[string]any{"ids": s.IDs, "total_tokens": s.TotalTokens, "truncated": s.Truncated}
			}})

		srcIDs := genIDs(r, idPool, r.IntN(9))
		var byObs []ObservationSources
		obsPairs := []any{}
		for i := range r.IntN(5) {
			o := ObservationSources{ObservationID: "o" + strconv.Itoa(i), SourceIDs: genIDs(r, idPool, r.IntN(5))}
			byObs = append(byObs, o)
			obsPairs = append(obsPairs, []any{o.ObservationID, o.SourceIDs})
		}
		stexts, spairs := genTexts(r)
		maxTotal, perObs := r.IntN(40)-3, r.IntN(30)-5
		cases = append(cases, oracletest.Case{Fn: "recall.select_source_facts_within_budget",
			Args: map[string]any{"source_ids": srcIDs, "by_obs": obsPairs, "texts": spairs, "max_total_tokens": maxTotal,
				"max_tokens_per_observation": perObs},
			Want: func() any {
				s := SelectSourceFactsWithinBudget(srcIDs, byObs, stexts, maxTotal, perObs, e.Count)
				return map[string]any{"ids": s.IDs, "truncated": s.Truncated}
			}})
	}
	oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
}

func strp(s string) *string { return &s }

func TestOracleChunkBudget(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	e := enc(t)
	chunkPool := []string{"c1", "c2", "c3", "c4", "c5", "c6"}
	unitPool := []string{"u1", "u2", "u3", "o1", "o2", "o3"}
	cases := make([]oracletest.Case, n)
	for i := range cases {
		var top []*recall.ScoredResult
		topJS := []any{}
		for range r.IntN(8) {
			ret := &recall.RetrievalResult{ID: unitPool[r.IntN(len(unitPool))], FactType: []string{"world", "experience", "observation", "observation"}[r.IntN(4)]}
			js := map[string]any{"id": ret.ID, "fact_type": ret.FactType}
			switch r.IntN(4) {
			case 0:
			case 1:
				ret.ChunkID, js["chunk_id"] = strp(""), ""
			default:
				c := chunkPool[r.IntN(len(chunkPool))]
				ret.ChunkID, js["chunk_id"] = &c, c
			}
			if r.IntN(2) == 0 {
				ret.SourceMemoryIDs = genIDs(r, unitPool, r.IntN(3))
				js["source_memory_ids"] = ret.SourceMemoryIDs
			}
			top = append(top, recall.NewScoredResult(&recall.MergedCandidate{Retrieval: ret}))
			topJS = append(topJS, js)
		}
		var obsChunks []ObservationChunks
		obsJS := []any{}
		for _, o := range r.Perm(3)[:r.IntN(4)] {
			oc := ObservationChunks{ObservationID: unitPool[3+o], ChunkIDs: genIDs(r, chunkPool, r.IntN(4))}
			obsChunks = append(obsChunks, oc)
			obsJS = append(obsJS, []any{oc.ObservationID, oc.ChunkIDs})
		}
		rows := map[string]ChunkRow{}
		rowsJS := []any{}
		for j, c := range chunkPool {
			if r.IntN(5) > 0 {
				rows[c] = ChunkRow{Text: genText(r), Index: j}
				rowsJS = append(rowsJS, []any{c, rows[c].Text, j})
			}
		}
		maxTokens := r.IntN(30) - 2
		cases[i] = oracletest.Case{Fn: "recall.chunk_budget",
			Args: map[string]any{"top": topJS, "obs_chunks": obsJS, "chunks": rowsJS, "max_chunk_tokens": maxTokens},
			Want: func() any {
				plan := PlanChunks(top)
				ids := plan.ChunkIDs(obsChunks)
				carried := make([]any, len(plan.Carried))
				for j, c := range plan.Carried {
					var src any
					if c.SourceIDs != nil {
						src = c.SourceIDs
					}
					carried[j] = []any{c.ObservationID, src}
				}
				var chunks any
				total := 0
				if len(ids) > 0 {
					got, tot := SelectChunksWithinBudget(ids, rows, maxTokens, e.Count, truncateWith(e))
					out := make([]any, len(got))
					for j, c := range got {
						out[j] = []any{c.ID, c.Text, c.Index, c.Truncated}
					}
					chunks, total = out, tot
				}
				return map[string]any{"observation_ids": plan.ObservationIDs, "carried": carried, "chunk_ids": ids,
					"chunks": chunks, "total_tokens": total}
			}}
	}
	oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
}

func genConfigValue(r *rand.Rand, ratio bool) any {
	switch r.IntN(8) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return []float64{1.5, -2.7, 0, 299.9, 1e12}[r.IntN(5)]
	case 3:
		return new(big.Int).Lsh(big.NewInt(1), uint(60+r.IntN(3)))
	}
	if ratio {
		return []float64{0.025, 0.075, 0.25, 0.5, 1, 1e-9, 3.3, 0.1}[r.IntN(8)]
	}
	return int64(r.IntN(3000) - 100)
}

var budgetKeys = []struct {
	key   string
	ratio bool
}{{"recall_budget_fixed_low", false}, {"recall_budget_fixed_mid", false}, {"recall_budget_fixed_high", false},
	{"recall_budget_adaptive_low", true}, {"recall_budget_adaptive_mid", true}, {"recall_budget_adaptive_high", true},
	{"recall_budget_min", false}, {"recall_budget_max", false}}

func raised(err error) any {
	if e, ok := err.(*pyval.Exception); ok {
		return oracletest.Raised{Class: e.Class}
	}
	return err.Error()
}

func TestOracleThinkingBudget(t *testing.T) {
	n := oracletest.Cases(t)
	r := oracletest.Rand(t)
	var cases []oracletest.Case
	for range n {
		cfg := pyjson.NewOrderedMap()
		js := map[string]any{}
		if r.IntN(5) > 0 {
			f := []string{"fixed", "adaptive", "adaptive", "garbage"}[r.IntN(4)]
			cfg.Set("recall_budget_function", f)
			js["recall_budget_function"] = f
		}
		for _, k := range budgetKeys {
			if r.IntN(3) > 0 {
				continue
			}
			v := genConfigValue(r, k.ratio)
			cfg.Set(k.key, v)
			js[k.key] = v
		}
		var budget any
		lvl := ""
		if r.IntN(5) > 0 {
			lvl = []string{Low, Mid, High}[r.IntN(3)]
			budget = lvl
		}
		maxTokens := []int{0, 1, 100, 4096, 8192, 100000, 1 << 40, -50}[r.IntN(8)]
		if r.IntN(2) == 0 {
			maxTokens = r.IntN(50000)
		}
		cases = append(cases, oracletest.Case{Fn: "recall.resolve_thinking_budget",
			Args: map[string]any{"config": js, "budget": budget, "max_tokens": maxTokens}, Want: func() any {
				v, err := ResolveThinkingBudget(cfg, lvl, maxTokens)
				if err != nil {
					return raised(err)
				}
				return v
			}})

		sc := &config.StaticConfig{RerankerMaxCandidates: r.IntN(500), RerankerMaxCandidatesLow: r.IntN(5) - 2,
			RerankerMaxCandidatesMid: r.IntN(5) - 2, RerankerMaxCandidatesHigh: r.IntN(400) - 100}
		cases = append(cases, oracletest.Case{Fn: "recall.resolve_reranker_max_candidates",
			Args: map[string]any{"flat": sc.RerankerMaxCandidates, "low": sc.RerankerMaxCandidatesLow,
				"mid": sc.RerankerMaxCandidatesMid, "high": sc.RerankerMaxCandidatesHigh, "budget": budget},
			Want: func() any { return ResolveRerankerMaxCandidates(sc, lvl) }})
	}
	oracletest.Run(t, oracletest.Pool(t, oracle.Options{}), cases)
}
