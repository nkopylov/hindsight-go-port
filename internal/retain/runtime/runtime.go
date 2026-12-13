// Package runtime assembles the engine's retain: the retain LLM with its permits and llm_requests
// recorder, the pipeline over the store, the entity resolver and the embeddings, and the internal
// retain pass the entry runs per document or sub-batch.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// AppendConflictAttempts is how often an append that lost its race is redone.
const AppendConflictAttempts = 3

var redoUniform = func(lo, hi float64) float64 { return lo + (hi-lo)*rand.Float64() }

// appendRedoPause spreads simultaneous losers of an append race so they do not collide again.
func appendRedoPause(attempt int) time.Duration {
	return time.Duration(redoUniform(0.05, 0.25) * float64(attempt) * float64(time.Second))
}

func appendRedoWait(ctx context.Context, attempt int) error {
	t := time.NewTimer(appendRedoPause(attempt))
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func appendDocLabel(items []pipeline.Item) string {
	for _, it := range items {
		if v, _ := it.Get("document_id"); v != nil {
			if s, ok := v.(string); !ok || s != "" {
				return fmt.Sprint(v)
			}
		}
	}
	return "None"
}

func appendRedoLog(ctx context.Context, docLabel string, attempt int) {
	if attempt >= AppendConflictAttempts {
		slog.WarnContext(ctx, fmt.Sprintf("Append to document %s lost its race %d times; failing so the operation is retried", docLabel, attempt))
		return
	}
	slog.InfoContext(ctx, fmt.Sprintf("Append to document %s lost its race (attempt %d) — redoing on the newer document", docLabel, attempt))
}

// ErrProviderNone marks provider "none" (forced chunks mode, P2.34).
var ErrProviderNone = errors.New("LLM provider none (forced chunks mode, P2.34)")

// Runtime is one process's retain.
type Runtime struct {
	Engine   *engine.Engine
	LLM      *llm.Provider
	Recorder *llmtrace.Recorder
	Pipeline *pipeline.Pipeline
}

// LLMImpl builds the configured LLM implementation with the retain timeout; rec traces its calls
// (nil: untraced).
func LLMImpl(e *engine.Engine, clk clock.Clock, rec llm.Recorder) (impl llm.Interface, name, model string, err error) {
	s := &e.Config.Static
	if s.LLMProvider == "mock" {
		m := mock.New("mock", s.LLMModel)
		if rec != nil {
			m.Recorder = rec
		}
		return m, "mock", s.LLMModel, nil
	}
	o, err := openaicompat.OptionsFromConfig(s)
	if err != nil {
		return nil, "", "", err
	}
	if s.RetainLLMProvider != nil || s.RetainLLMModel != nil || s.RetainLLMBaseURL != nil || s.RetainLLMAPIKey != nil {
		return nil, "", "", errors.New("a separate retain LLM (HINDSIGHT_API_RETAIN_LLM_PROVIDER/MODEL/BASE_URL/API_KEY) is not wired")
	}
	if t := llm.ResolveOperationDefaults(s).Retain.Timeout; t != nil {
		o.Timeout = *t
	}
	l, err := openaicompat.New(o)
	if err != nil {
		return nil, "", "", err
	}
	if rec != nil {
		l.Recorder = rec
	}
	l.Clock = clk
	return l, o.Provider, o.Model, nil
}

// RetainLLM is the retain LLM: the retain call defaults, the permits and the llm_requests
// recorder around the configured implementation; rec nil gets a recorder of its own.
func RetainLLM(e *engine.Engine, clk clock.Clock, rec *llmtrace.Recorder) (*llm.Provider, *llmtrace.Recorder, error) {
	s := &e.Config.Static
	if rec == nil {
		rec = llmtrace.NewRecorder(s, func() *pool.Pool { return e.Pool }, e.Names, clk)
	}
	permits, err := llm.SharedPermits(s)
	if err != nil {
		return nil, nil, err
	}
	impl, name, model, err := LLMImpl(e, clk, rec)
	if err != nil {
		return nil, nil, err
	}
	return &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: llm.ResolveOperationDefaults(s).Retain,
		StrictSchema: s.LLMStrictSchema, Permits: permits, Recorder: rec}, rec, nil
}

// NewPipeline is the retain pipeline over the engine's store; an untraced emb gets the recorder,
// the clock and the bank of the call's trace context.
func NewPipeline(e *engine.Engine, clk clock.Clock, emb *embeddings.Client, rec *llmtrace.Recorder, ents *entities.Resolver) (*pipeline.Pipeline, error) {
	if emb == nil {
		return nil, errors.New("retain: no embeddings client")
	}
	if emb.Recorder == nil {
		emb.Recorder = llmtrace.Embeddings{R: rec}
		emb.Clock = clk
		emb.BankID = func(ctx context.Context) string {
			if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
				return *tc.BankID
			}
			return ""
		}
	}
	enc, err := tokenizer.Get(e.Config.Static.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	return &pipeline.Pipeline{Store: store.New(e), Clock: clk, IDs: ids.Default, Engine: e,
		Entities: ents, Embedder: emb, Tokens: enc, Webhooks: outbox.NewManager(e)}, nil
}

// New is the retain of a server process; rec is its llm_requests recorder.
func New(e *engine.Engine, clk clock.Clock, emb *embeddings.Client, rec *llmtrace.Recorder) (*Runtime, error) {
	p, rec, err := RetainLLM(e, clk, rec)
	if err != nil {
		return nil, err
	}
	pl, err := NewPipeline(e, clk, emb, rec, entities.NewResolver(e))
	if err != nil {
		return nil, err
	}
	return &Runtime{Engine: e, LLM: p, Recorder: rec, Pipeline: pl}, nil
}

// Entry is the retain entry over this runtime.
func (r *Runtime) Entry() (*entry.Service, error) {
	enc, err := tokenizer.Get(r.Engine.Config.Static.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	return &entry.Service{Engine: r.Engine, Webhooks: outbox.NewManager(r.Engine), Tokens: enc, Internal: r.Run}, nil
}

// LLMCap is how many retain LLM calls may run at once: the global cap, or the retain cap when
// that is lower.
func LLMCap(s *config.StaticConfig) int {
	n := s.LLMMaxConcurrent
	if s.RetainLLMMaxConcurrent != nil && *s.RetainLLMMaxConcurrent < n {
		n = *s.RetainLLMMaxConcurrent
	}
	return max(n, 0)
}

// EntityLabels parses a stored entity_labels value; one that is not pyval.Truthy is none.
func EntityLabels(v any) (*entitylabels.Config, error) {
	if !pyval.Truthy(v) {
		return nil, nil
	}
	return entitylabels.Parse(v)
}

// CloneItems copies the items one level deep.
func CloneItems(items []pipeline.Item) []pipeline.Item {
	out := make([]pipeline.Item, len(items))
	for i, it := range items {
		c := pyjson.NewOrderedMap()
		for k, v := range it.All() {
			c.Set(k, v)
		}
		out[i] = c
	}
	return out
}

// Run is one internal retain pass: the bank's resolved configuration and strategy, one trace for
// the call, the append retry, the pipeline, the created units mapped onto the trace.
func (r *Runtime) Run(ctx context.Context, in entry.InternalRequest) (pipeline.Result, error) {
	e := r.Engine
	res, err := e.Resolver.Resolve(ctx, in.BankID, true)
	if err != nil {
		return pipeline.Result{}, err
	}
	if e.Config.Static.LLMProvider == "none" {
		return pipeline.Result{}, ErrProviderNone
	}
	strategy := in.Strategy
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		if res, err = e.Resolver.ApplyStrategy(res, strategy); err != nil {
			return pipeline.Result{}, err
		}
	}
	xs, err := extract.SettingsFrom(res.Static, res.Get)
	if err != nil {
		return pipeline.Result{}, err
	}
	labels, err := EntityLabels(res.Get("entity_labels"))
	if err != nil {
		return pipeline.Result{}, err
	}
	batchSize, _ := res.Get("retain_chunk_batch_size").(int64)
	storeText, _ := res.Get("store_document_text").(bool)
	tz, _ := res.Get("default_timezone").(string)
	set := &pipeline.Settings{
		Extractor:          &extract.Extractor{LLM: r.LLM, Provider: r.LLM.Name, Model: r.LLM.Model, Settings: xs},
		ChunkBatchSize:     int(batchSize),
		StoreDocumentText:  storeText,
		SemanticThreshold:  res.Static.SemanticLinkMinSimilarity,
		EntityLabels:       labels,
		MemoryDefense:      res.Get("memory_defense"),
		ExtractConcurrency: LLMCap(res.Static),
		MemoryBudgetBytes:  int64(res.Static.RetainMemoryBudgetMb) * 1024 * 1024,
	}
	req := pipeline.Request{BankID: in.BankID, DocumentID: in.DocumentID, IsFirstBatch: in.IsFirstBatch, DocumentTags: in.DocumentTags,
		OperationID: in.OperationID, FullDocumentBody: in.FullDocumentBody, DefaultTimezone: tz, Settings: set,
		FactTypeOverride: in.FactTypeOverride, DocumentBodyHash: in.DocumentBodyHash, ChunkIndexOffset: in.ChunkIndexOffset,
		Outbox: in.Outbox, OutboxFactory: in.OutboxFactory}

	bankID := in.BankID
	op := "retain"
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	ctx = llm.WithTraceContext(ctx, tc)
	attempts := 1
	for _, it := range in.Items {
		if v, _ := it.Get("update_mode"); v == "append" {
			attempts = AppendConflictAttempts
		}
	}
	var out pipeline.Result
	for attempt := 1; ; attempt++ {
		req.Items = CloneItems(in.Items)
		out, err = r.Pipeline.RetainBatch(ctx, req)
		var conflict *pipeline.ConcurrentAppendConflictError
		if err == nil || !errors.As(err, &conflict) || attempts == 1 {
			break
		}
		if attempt >= attempts {
			appendRedoLog(ctx, appendDocLabel(in.Items), attempt)
			break
		}
		if err = appendRedoWait(ctx, attempt); err != nil {
			break
		}
		appendRedoLog(ctx, appendDocLabel(in.Items), attempt)
	}
	if err != nil {
		r.Recorder.Flush()
		return pipeline.Result{}, err
	}
	var created []string
	for _, l := range out.MemoryIDs {
		created = append(created, l...)
	}
	r.Recorder.AttachMemoryIDs(ctx, tc, created, nil)
	r.Recorder.Flush()
	return out, nil
}

// VerifyStartupLLM is the engine's startup probe of the LLM, unless SKIP_LLM_VERIFICATION: a
// failure is logged and the engine starts anyway. rec traces the probe (nil: untraced).
func VerifyStartupLLM(ctx context.Context, e *engine.Engine, clk clock.Clock, rec llm.Recorder) error {
	if e.Config.Static.SkipLLMVerification {
		return nil
	}
	impl, _, _, err := LLMImpl(e, clk, rec)
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := impl.VerifyConnection(pctx); err != nil {
		reason := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "no answer within 10s"
		}
		slog.Warn(fmt.Sprintf("LLM connection verification failed for 'default' config: %s. Server will start but "+
			"LLM-dependent operations may fail until the provider is available.", reason))
	}
	return nil
}
