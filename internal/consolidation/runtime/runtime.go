// Package runtime assembles the engine's consolidation: the consolidation LLM with its permits and
// llm_requests recorder, the recall pipeline its batches query, the dedup probe and the store.
package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/autorefresh"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
	"github.com/nkopylov/hindsight-go-port/internal/temporal/dateparse"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var defaultAnalyzerLanguages = []string{"en", "ru", "de"}

// LLM is the consolidation LLM: the consolidation call defaults and timeout, the permits and rec.
func LLM(e *engine.Engine, clk clock.Clock, rec *llmtrace.Recorder) (*llm.Provider, error) {
	s := &e.Config.Static
	if s.ConsolidationLLMProvider != nil || s.ConsolidationLLMModel != nil || s.ConsolidationLLMBaseURL != nil || s.ConsolidationLLMAPIKey != nil {
		return nil, errors.New("a separate consolidation LLM (HINDSIGHT_API_CONSOLIDATION_LLM_PROVIDER/MODEL/BASE_URL/API_KEY) is not wired")
	}
	permits, err := llm.SharedPermits(s)
	if err != nil {
		return nil, err
	}
	defaults := llm.ResolveOperationDefaults(s).Consolidation
	p := &llm.Provider{Defaults: defaults, StrictSchema: s.LLMStrictSchema, Permits: permits, Recorder: rec}
	if s.LLMProvider == "mock" {
		m := mock.New("mock", s.LLMModel)
		m.Recorder = rec
		p.Name, p.Model, p.Impl = "mock", s.LLMModel, m
		return p, nil
	}
	o, err := openaicompat.OptionsFromConfig(s)
	if err != nil {
		return nil, err
	}
	if defaults.Timeout != nil {
		o.Timeout = *defaults.Timeout
	}
	l, err := openaicompat.New(o)
	if err != nil {
		return nil, err
	}
	l.Recorder = rec
	l.Clock = clk
	p.Name, p.Model, p.Impl = o.Provider, o.Model, l
	return p, nil
}

// New is the engine's consolidation runner: emb embeds observations and recall queries, rec
// records its model calls, bs guards the bank.
func New(e *engine.Engine, emb *embeddings.Client, rec *llmtrace.Recorder, bs *banks.Service) (*consolidation.Runner, error) {
	if emb == nil {
		return nil, errors.New("consolidation: no embeddings client")
	}
	st := &e.Config.Static
	provider, err := LLM(e, e.Clock, rec)
	if err != nil {
		return nil, err
	}
	ce, err := rerank.FromConfig(st, e.Config.Bank.EnableReranking)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		ce.SetRecorder(rec)
	}
	langs := defaultAnalyzerLanguages
	if st.QueryAnalyzerLanguages != nil {
		langs = *st.QueryAnalyzerLanguages
	}
	an, err := temporal.NewAnalyzer(langs, dateparse.Searcher{})
	if err != nil {
		return nil, err
	}
	enc, err := tokenizer.Get(st.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	store := pg.New(e.Names)
	svc := pipeline.New(pipeline.Deps{
		Static: st, Clock: e.Clock, Authenticate: e.Authenticate, Banks: bs,
		BankConfig: func(ctx context.Context, bankID string) (*pyjson.OrderedMap, error) {
			return e.Resolver.BankConfig(ctx, bankID, true)
		},
		Pool: e.Pool, Memories: store, Graph: pg.NewLinkExpansion(store, st),
		EmbedQuery: func(ctx context.Context, q string) ([]float64, error) {
			v, err := emb.Embed(ctx, []string{q}, embeddings.Query)
			if err != nil {
				return nil, err
			}
			return v[0], nil
		},
		Analyzer: an, Reranker: ce, Encoding: enc, Enrich: store,
		ResolveTagGroups: entities.New(e, bs).ResolveFuzzyTagGroups,
	})
	probePool := recall.NewBudgetedPool(e.Pool, 2)
	acquire := func(ctx context.Context) (*tx.Conn, func(), error) {
		c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
		if err != nil {
			return nil, nil, err
		}
		return c.Conn, c.Release, nil
	}
	newPass := func(ctx context.Context, bankID string, rc *engine.RequestContext, cfg *consolidation.Config) (*consolidation.Pass, error) {
		return &consolidation.Pass{
			BankID: bankID, RC: rc, Config: cfg,
			LLM:      consolidation.WithConfig(ctx, provider, bankID, "consolidation"),
			DedupLLM: consolidation.WithConfig(ctx, provider, bankID, "consolidation_dedup"),
			Embed:    emb,
			Recall:   svc.Recall,
			Probe: func(ctx context.Context, q recall.UnifiedQuery) ([]*recall.RetrievalResult, error) {
				arms, err := store.RecallUnified(ctx, probePool, st, q, nil)
				if err != nil {
					return nil, err
				}
				if o := arms["observation"]; o != nil {
					return o.Semantic, nil
				}
				return nil, nil
			},
			Store: store, Acquire: acquire, Writes: store, Clock: e.Clock,
			AssertBankAlive: bs.AssertJobBankAlive,
		}, nil
	}
	return &consolidation.Runner{Engine: e, Store: store, NewPass: newPass, Recorder: rec,
		RefreshMentalModels: autorefresh.New(e).Run}, nil
}
