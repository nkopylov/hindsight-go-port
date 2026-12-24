package rerank

import (
	"context"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func oracleCases(t *testing.T) int {
	n := oracletest.Cases(t)
	if os.Getenv("HS_ORACLE_CASES") == "" {
		n = 10_000
	}
	return n
}

// minYear is 1000 against an oracle whose strftime zero-pads %Y (macOS, H-21), else 1.
func minYear(t *testing.T, pool *oracle.Pool) int {
	var info struct {
		PadsYear bool `json:"strftime_pads_year"`
	}
	if err := pool.CallInto(context.Background(), "_ctl.info", nil, &info); err != nil {
		t.Fatal(err)
	}
	if info.PadsYear {
		return 1000
	}
	return 1
}

var words = []string{"Alice", "went", "to", "the", "LGBTQ", "support", "group", "yesterday", "café", "naïve", "🧠",
	"日本語", "中文", "Привет", "über", "straße", ":", "—", "\t", "\n", "  ", "é", "👨‍👩‍👧", "1999", "12:30",
	"<|endoftext|>", "don't", "U.S.A.", "x"}

func genText(r *rand.Rand) string {
	n := []int{0, 1, 3, 12, 40, 400}[r.IntN(6)]
	var b strings.Builder
	for i := range n {
		if i > 0 && r.IntN(4) > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[r.IntN(len(words))])
	}
	return b.String()
}

func genTime(r *rand.Rand, minYear int) *time.Time {
	if r.IntN(3) == 0 {
		return nil
	}
	y := 2020 + r.IntN(6)
	if r.IntN(4) == 0 {
		y = minYear + r.IntN(10000-minYear)
	}
	loc := time.UTC
	if r.IntN(4) == 0 {
		loc = pyfmt.Naive
	}
	t := time.Date(y, time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1e6)*1000, loc)
	return &t
}

type capture struct{ pairs [][2]string }

func (*capture) ProviderName() string { return "rrf" }

func (c *capture) Predict(_ context.Context, pairs [][2]string) ([]float64, error) {
	c.pairs = pairs
	return RRF{}.Predict(context.Background(), pairs)
}

func TestOracleRerankDocText(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	my := minYear(t, pool)
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	cases := make([]oracletest.Case, n)
	for i := range cases {
		query := genText(r)
		size := r.IntN(6)
		cands := make([]*recall.MergedCandidate, size)
		args := make([]any, size)
		for j := range size {
			rr := &recall.RetrievalResult{ID: strconv.Itoa(j), Text: genText(r), FactType: "world"}
			a := map[string]any{"id": rr.ID, "text": rr.Text, "context": nil, "occurred_start": nil, "mentioned_at": nil}
			if r.IntN(2) == 0 {
				c := []string{"", "chat", "Conversation with Bob: 2023", genText(r)}[r.IntN(4)]
				rr.Context, a["context"] = &c, c
			}
			if rr.OccurredStart = genTime(r, my); rr.OccurredStart != nil {
				a["occurred_start"] = oracletest.DateTime(*rr.OccurredStart)
			}
			if rr.MentionedAt = genTime(r, my); rr.MentionedAt != nil {
				a["mentioned_at"] = oracletest.DateTime(*rr.MentionedAt)
			}
			cands[j] = &recall.MergedCandidate{Retrieval: rr, RRFScore: 1 / float64(j+1)}
			args[j] = a
		}
		var maxTokens *int
		var maxArg any
		if r.IntN(3) > 0 {
			m := []int{-1, 0, 1, 2, 5, 16, 64, 512}[r.IntN(8)]
			maxTokens, maxArg = &m, m
		}
		cases[i] = oracletest.Case{Fn: "recall.rerank_doc_text",
			Args: map[string]any{"query": query, "candidates": args, "max_tokens": maxArg}, Want: func() any {
				m := &capture{}
				res, err := (&CrossEncoder{Model: &Member{Model: m, MaxTokensPerCandidate: maxTokens, Encoding: enc}}).Rerank(context.Background(), query, cands, Options{})
				if err != nil {
					return oracletest.Raised{Class: err.Error()}
				}
				var pairs any
				if m.pairs != nil {
					ps := make([]any, len(m.pairs))
					for k, p := range m.pairs {
						ps[k] = []any{p[0], p[1]}
					}
					pairs = ps
				}
				ids := []any{}
				for _, sr := range res.Results {
					ids = append(ids, sr.ID())
				}
				return map[string]any{"pairs": pairs, "provider": res.Provider, "ids": ids}
			}}
	}
	oracletest.Run(t, pool, cases)
}

func TestOracleRerankDecision(t *testing.T) {
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	my := minYear(t, pool)
	cases := make([]oracletest.Case, oracleCases(t))
	for i := range cases {
		cands := make([]*recall.MergedCandidate, 1+r.IntN(6))
		args := make([]any, len(cands))
		shared := genText(r)
		for j := range cands {
			rr := &recall.RetrievalResult{ID: strconv.Itoa(j), Text: genText(r), FactType: []string{"world", "observation"}[r.IntN(2)]}
			a := map[string]any{"id": rr.ID, "text": rr.Text, "fact_type": rr.FactType, "context": nil, "occurred_start": nil, "mentioned_at": nil}
			if r.IntN(3) > 0 {
				c := []string{"", shared, shared, shared, genText(r)}[r.IntN(5)]
				rr.Context, a["context"] = &c, c
			}
			if rr.OccurredStart = genTime(r, my); rr.OccurredStart != nil {
				a["occurred_start"] = oracletest.DateTime(*rr.OccurredStart)
			}
			if rr.MentionedAt = genTime(r, my); rr.MentionedAt != nil {
				a["mentioned_at"] = oracletest.DateTime(*rr.MentionedAt)
			}
			cands[j] = &recall.MergedCandidate{Retrieval: rr, RRFScore: 1 / float64(j+1)}
			args[j] = a
		}
		o := Options{Now: time.Date(2026, 5, 1+r.IntN(28), r.IntN(24), 0, 0, 0, time.UTC), Prune: r.IntN(2) == 0, Dedup: r.IntN(2) == 0}
		cases[i] = oracletest.Case{Fn: "recall.rerank_decision",
			Args: map[string]any{"query": "q", "candidates": args, "now": oracletest.DateTime(o.Now), "prune": o.Prune, "dedup": o.Dedup}, Want: func() any {
				docs, ro := decisionInput(cands, o)
				scores := make([]*float64, len(cands))
				for i := range scores {
					scores[i] = new(float64(i%3) / 2)
				}
				ids := []any{}
				for _, sr := range scored(cands, scores, o.Prune || o.Dedup) {
					ids = append(ids, sr.ID())
				}
				return map[string]any{"shared": ro.SharedContext, "docs": docs, "kinds": ro.Kinds, "provider": DecisionProvider, "ids": ids}
			}}
	}
	oracletest.Run(t, pool, cases)
}

type stub struct {
	name    string
	scores  []*float64
	timeout bool
	served  *string
	prunes  bool
}

func (s stub) ProviderName() string   { return s.name }
func (s stub) PrunesCandidates() bool { return s.prunes }

func (s stub) Predict(ctx context.Context, _ [][2]string) ([]float64, error) {
	if s.served != nil {
		SetServedProvider(ctx, *s.served)
	}
	if s.timeout {
		return nil, &TimeoutError{Scores: s.scores}
	}
	out := make([]float64, len(s.scores))
	for i, p := range s.scores {
		out[i] = *p
	}
	return out, nil
}

var specials = []float64{0, math.Copysign(0, -1), math.NaN(), math.Inf(1), math.Inf(-1), 5e-324, 1, 0.5, 1e-300,
	math.Nextafter(1, 2), math.Nextafter(0, -1), -1, 700, -745, 37}

func genScore(r *rand.Rand, unit bool) float64 {
	switch {
	case r.IntN(5) == 0:
		return specials[r.IntN(len(specials))]
	case unit && r.IntN(3) == 0:
		return float64(r.IntN(5)) / 4
	case unit:
		return r.Float64()
	case r.IntN(4) == 0:
		return math.Float64frombits(r.Uint64())
	}
	return (r.Float64() - 0.5) * 40
}

func TestOracleRerankNormalize(t *testing.T) {
	n := oracleCases(t)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	providers := []string{"rrf", "cohere", "siliconflow", "stub"}
	cases := make([]oracletest.Case, n)
	for i := range cases {
		size := r.IntN(8)
		count := size
		if r.IntN(8) == 0 {
			count = max(0, size+r.IntN(3)-1)
		}
		s := stub{name: providers[r.IntN(len(providers))], timeout: r.IntN(4) == 0, prunes: r.IntN(5) == 0}
		args := map[string]any{"n": size, "provider": s.name, "timeout": s.timeout, "prunes": s.prunes, "served": nil}
		if r.IntN(3) == 0 {
			v := providers[r.IntN(len(providers))]
			s.served, args["served"] = &v, v
		}
		unit := r.IntN(2) == 0
		s.scores = make([]*float64, count)
		sa := make([]any, count)
		for j := range count {
			if s.timeout && r.IntN(2) == 0 {
				continue
			}
			x := genScore(r, unit)
			s.scores[j], sa[j] = &x, oracletest.Bits(x)
		}
		args["scores"] = sa
		cands := make([]*recall.MergedCandidate, size)
		for j := range cands {
			cands[j] = &recall.MergedCandidate{Retrieval: &recall.RetrievalResult{ID: strconv.Itoa(j), Text: "t", FactType: "world"},
				RRFScore: 1 / float64(j+1)}
		}
		cases[i] = oracletest.Case{Fn: "recall.rerank_wrapper", Args: args, Approx: true, Want: func() any {
			res, err := (&CrossEncoder{Model: s}).Rerank(context.Background(), "q", cands, Options{})
			if err != nil {
				return oracletest.Raised{Class: err.Error()}
			}
			out := []any{}
			for _, sr := range res.Results {
				out = append(out, map[string]any{"id": sr.ID(), "raw": oracletest.Bits(sr.CrossEncoderScore),
					"norm": oracletest.Bits(sr.CrossEncoderScoreNormalized), "weight": oracletest.Bits(sr.Weight)})
			}
			return map[string]any{"provider": res.Provider, "results": out}
		}}
	}
	if rep := oracletest.Run(t, pool, cases); rep.Approx > 0 {
		t.Logf("ULP counter: %d float(s) differ within 1e-12 relative (P3-D11)", rep.Approx)
	}
}
