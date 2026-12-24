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

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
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

// Runtime is one process's retain.
type Runtime struct {
	Engine *engine.Engine
	LLM    *llm.Provider
	// Vision answers the calls that carry attachments; LLM itself unless one is configured.
	Vision   *llm.Provider
	Recorder *llmtrace.Recorder
	Pipeline *pipeline.Pipeline
}

// RetainLLM is the retain LLM and its llm_requests recorder; rec nil gets a recorder of its own.
func RetainLLM(e *engine.Engine, clk clock.Clock, rec *llmtrace.Recorder) (*llm.Provider, *llmtrace.Recorder, error) {
	s := &e.Config.Static
	if rec == nil {
		rec = llmtrace.NewRecorder(s, func() *pool.Pool { return e.Pool }, e.Names, clk)
	}
	p, err := providers.LLM(e.Config, providers.Retain, clk, rec)
	return p, rec, err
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
		Entities: ents, Embedder: emb, Tokens: enc, Webhooks: outbox.NewManager(e),
		WriteSlots: make(chan struct{}, e.Config.Static.RetainMaxConcurrent)}, nil
}

// New is the retain of a server process; rec is its llm_requests recorder.
func New(e *engine.Engine, clk clock.Clock, emb *embeddings.Client, rec *llmtrace.Recorder) (*Runtime, error) {
	p, rec, err := RetainLLM(e, clk, rec)
	if err != nil {
		return nil, err
	}
	vision, err := providers.Vision(e.Config, p, clk, rec)
	if err != nil {
		return nil, err
	}
	pl, err := NewPipeline(e, clk, emb, rec, entities.NewResolver(e))
	if err != nil {
		return nil, err
	}
	return &Runtime{Engine: e, LLM: p, Vision: vision, Recorder: rec, Pipeline: pl}, nil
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

func attachmentFilenames(items []pipeline.Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		v, _ := it.Get("attachment_filenames")
		names, ok := v.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		for id, name := range names.All() {
			out[id], _ = name.(string)
		}
	}
	return out
}

// VisionNotSupportedError is content with attachments the configured models cannot read.
type VisionNotSupportedError struct{ Msg string }

func (e *VisionNotSupportedError) Error() string   { return e.Msg }
func (e *VisionNotSupportedError) PyClass() string { return "VisionNotSupportedError" }

// RequireVision fails unless attachments may be sent to the model that would read them.
func (r *Runtime) RequireVision() error {
	s := &r.Engine.Config.Static
	if s.RetainBatchEnabled {
		return &VisionNotSupportedError{Msg: "Inline image content is not supported while the batch API is enabled " +
			"(HINDSIGHT_API_RETAIN_BATCH_ENABLED=true). Disable batch mode to retain images, or send the content as text only."}
	}
	sees := s.VLMVision
	if sees == nil {
		sees = r.Vision.SupportsVision()
	}
	model := r.Vision.Name + "/" + r.Vision.Model
	switch {
	case sees == nil:
		return &VisionNotSupportedError{Msg: "Hindsight cannot tell whether the model configured to read attachments (" + model +
			") can read images, and this retain carries inline image content. If that model is vision-capable, set " +
			"HINDSIGHT_API_VLM_VISION=true; otherwise point HINDSIGHT_API_VLM_MODEL at one that is, or send the content as text only."}
	case !*sees:
		return &VisionNotSupportedError{Msg: "The model configured to read attachments (" + model + ") cannot read images, but this " +
			"retain carries inline image content. Point HINDSIGHT_API_VLM_MODEL at a vision-capable model — attachment-bearing " +
			"chunks alone use it, so the retain LLM can stay text-only — or send the content as text only."}
	}
	return nil
}

// Run is one internal retain pass: the bank's resolved configuration and strategy, one trace for
// the call, the append retry, the pipeline, the created units mapped onto the trace.
func (r *Runtime) Run(ctx context.Context, in entry.InternalRequest) (_ pipeline.Result, err error) {
	e := r.Engine
	res, err := e.Resolver.Resolve(ctx, in.BankID, true)
	if err != nil {
		return pipeline.Result{}, err
	}
	if e.Config.Static.LLMProvider == "none" {
		res = res.With("retain_extraction_mode", "chunks")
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
	concurrency := LLMCap(res.Static)
	if xs.BatchEnabled {
		concurrency = 0 // a chunk waits for its batch and calls no model
	}
	set := &pipeline.Settings{
		Extractor: &extract.Extractor{LLM: r.LLM, Provider: r.LLM.Name, Model: r.LLM.Model, Settings: xs,
			Attachments: attachments.New(e, banks.New(e)).Loader(in.BankID, attachmentFilenames(in.Items)), Vision: r.Vision},
		ChunkBatchSize:     int(batchSize),
		StoreDocumentText:  storeText,
		SemanticThreshold:  res.Static.SemanticLinkMinSimilarity,
		EntityLabels:       labels,
		MemoryDefense:      res.Get("memory_defense"),
		ExtractConcurrency: concurrency,
		MemoryBudgetBytes:  int64(res.Static.RetainMemoryBudgetMb) * 1024 * 1024,
	}
	if in.OperationID != "" {
		set.Extractor.Operation = store.Operation{Store: r.Pipeline.Store, ID: in.OperationID}
	}
	req := pipeline.Request{BankID: in.BankID, RC: in.RC, DocumentID: in.DocumentID, IsFirstBatch: in.IsFirstBatch, DocumentTags: in.DocumentTags,
		OperationID: in.OperationID, FullDocumentBody: in.FullDocumentBody, DefaultTimezone: tz, Settings: set,
		FactTypeOverride: in.FactTypeOverride, DocumentBodyHash: in.DocumentBodyHash, ChunkIndexOffset: in.ChunkIndexOffset,
		Outbox: in.Outbox, OutboxFactory: in.OutboxFactory}

	ctx, span := tracing.StartOperation(ctx, "retain", in.BankID)
	defer func() { span.Finish(err) }()
	bankID := in.BankID
	op := "retain"
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	ctx = llm.WithSafetySettings(llm.WithTraceContext(ctx, tc), res.Get(llm.SafetySettingsField))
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
		return pipeline.Result{}, err
	}
	var created []string
	for _, l := range out.MemoryIDs {
		created = append(created, l...)
	}
	r.Recorder.AttachMemoryIDs(ctx, tc, created, nil)
	return out, nil
}
