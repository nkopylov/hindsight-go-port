package drivertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// OpRetainBatchAsync runs the engine's retain entry. With "outbox": true the
// call gets the retain.completed outbox factory the HTTP sync path and the worker build; with
// "return_usage": true the result is [ids, usage].
const OpRetainBatchAsync = "retain_batch_async"

func init() {
	Register(OpRetainBatchAsync, retainBatchAsync)
	Register("engine._mark_operation_completed", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		operations.MarkCompleted(ctx, e.Engine, args(raw).str("operation_id"))
		return nil, nil
	})
	Register("engine._mark_operation_failed", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		a := args(raw)
		operations.MarkFailed(ctx, e.Engine, a.str("operation_id"), a.str("error_message"), a.str("error_traceback"))
		return nil, nil
	})
	Register("engine._write_retain_outcome_metadata", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		var ids [][]string
		l, _ := raw["unit_ids"].([]any)
		for _, g := range l {
			ids = append(ids, args(map[string]any{"g": g}).strs("g"))
		}
		operations.WriteRetainOutcomeMetadata(ctx, e.Engine, args(raw).str("operation_id"), ids)
		return nil, nil
	})
	Register("engine._check_op_alive", func(ctx context.Context, e *Env, raw map[string]any) (any, error) {
		return operations.CheckOpAlive(ctx, e.Engine, args(raw).str("operation_id")), nil
	})
	Register("engine._write_operation_progress", writeOperationProgress)
}

func writeOperationProgress(ctx context.Context, e *Env, raw map[string]any) (any, error) {
	a := args(raw)
	opID := a.str("operation_id")
	if opID == "" {
		return nil, nil
	}
	snap := pyjson.NewOrderedMap()
	snap.Set("stage", a.str("stage"))
	snap.Set("at", IsoFormat(e.Clock.Now().UTC()))
	for _, k := range []string{"processed", "total"} {
		if raw[k] != nil {
			snap.Set(k, int64(a.integer(k)))
		}
	}
	if d, ok := raw["detail"].(map[string]any); ok && len(d) > 0 {
		snap.Set("detail", itemValue(d))
	}
	c, err := e.Engine.Pool.Acquire(ctx)
	if err == nil {
		err = store.WriteOperationProgress(ctx, c.Conn, e.Engine.Names.Table(ctx, "async_operations"), opID, snap)
		c.Release()
	}
	if err != nil {
		slog.DebugContext(ctx, "Failed to write operation progress for "+opID, "error", err)
	}
	return nil, nil
}

var (
	entryMu  sync.Mutex
	entryFor = map[*Env]*entry.Service{}
)

func entryOf(e *Env) (*entry.Service, error) {
	entryMu.Lock()
	defer entryMu.Unlock()
	if s := entryFor[e]; s != nil {
		return s, nil
	}
	enc, err := tokenizer.Get(e.Engine.Config.Static.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	s := &entry.Service{Engine: e.Engine, Webhooks: outbox.NewManager(e.Engine), Tokens: enc,
		Internal: func(ctx context.Context, r entry.InternalRequest) (pipeline.Result, error) {
			return runInternal(ctx, e, r)
		}}
	entryFor[e] = s
	return s, nil
}

func docTagsArg(raw map[string]any) []string {
	l, ok := raw["document_tags"].([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, t := range l {
		s, _ := t.(string)
		out = append(out, s)
	}
	return out
}

func retainBatchAsync(ctx context.Context, e *Env, raw map[string]any) (any, error) {
	a := args(raw)
	bankID, err := String(raw, "bank_id")
	if err != nil {
		return nil, err
	}
	items, err := retainItems(raw["contents"])
	if err != nil {
		return nil, err
	}
	s, err := entryOf(e)
	if err != nil {
		return nil, err
	}
	req := entry.Request{BankID: bankID, Items: items, RC: e.RC, DocumentID: a.str("document_id"),
		FactTypeOverride: a.str("fact_type_override"), DocumentTags: docTagsArg(raw), OperationID: a.str("operation_id"),
		Strategy: a.str("strategy")}
	if a.boolean("outbox") {
		req.OutboxFactory = s.RetainOutboxFactory(bankID, req.OperationID)
	}
	res, err := s.RetainBatchAsync(ctx, req)
	if err != nil {
		var pe *pyval.Exception
		if errors.As(err, &pe) {
			return nil, &extract.Error{Class: pe.Class, Msg: pe.Msg}
		}
		return nil, err
	}
	ids := make([]any, len(res.MemoryIDs))
	for i, l := range res.MemoryIDs {
		ids[i] = strList(l)
	}
	var v any = ids
	if a.boolean("return_usage") {
		u := res.Usage
		v = []any{ids, orderedPairs("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
			"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens)}
	}
	text, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}

// runInternal is one internal retain pass: the bank's resolved configuration and strategy,
// the retain LLM and its trace, the append retry, the pipeline, the created units mapped onto
// the trace.
func runInternal(ctx context.Context, e *Env, r entry.InternalRequest) (pipeline.Result, error) {
	res, err := e.Engine.Resolver.Resolve(ctx, r.BankID, true)
	if err != nil {
		return pipeline.Result{}, err
	}
	if e.Engine.Config.Static.LLMProvider == "none" {
		return pipeline.Result{}, fmt.Errorf("%w: LLM provider none (forced chunks mode, P2.34)", ErrNotImplemented)
	}
	strategy := r.Strategy
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		if res, err = e.Engine.Resolver.ApplyStrategy(res, strategy); err != nil {
			return pipeline.Result{}, err
		}
	}
	xs, err := extract.SettingsFrom(res.Static, res.Get)
	if err != nil {
		return pipeline.Result{}, err
	}
	labels, err := entityLabelsOf(res.Get("entity_labels"))
	if err != nil {
		return pipeline.Result{}, err
	}
	batchSize, _ := res.Get("retain_chunk_batch_size").(int64)
	storeText, _ := res.Get("store_document_text").(bool)
	tz, _ := res.Get("default_timezone").(string)
	rl, err := retainLLMOf(e)
	if err != nil {
		return pipeline.Result{}, err
	}
	p, err := pipelineOf(e, rl.recorder)
	if err != nil {
		return pipeline.Result{}, err
	}
	set := &pipeline.Settings{
		Extractor:          &extract.Extractor{LLM: rl.provider, Provider: rl.provider.Name, Model: rl.provider.Model, Settings: xs},
		ChunkBatchSize:     int(batchSize),
		StoreDocumentText:  storeText,
		SemanticThreshold:  res.Static.SemanticLinkMinSimilarity,
		EntityLabels:       labels,
		ExtractConcurrency: retainLLMCap(res.Static),
		MemoryBudgetBytes:  int64(res.Static.RetainMemoryBudgetMb) * 1024 * 1024,
	}
	req := pipeline.Request{BankID: r.BankID, DocumentID: r.DocumentID, IsFirstBatch: r.IsFirstBatch, DocumentTags: r.DocumentTags,
		OperationID: r.OperationID, FullDocumentBody: r.FullDocumentBody, DefaultTimezone: tz, Settings: set,
		FactTypeOverride: r.FactTypeOverride, DocumentBodyHash: r.DocumentBodyHash, ChunkIndexOffset: r.ChunkIndexOffset,
		Outbox: r.Outbox, OutboxFactory: r.OutboxFactory}

	bankID := r.BankID
	op := "retain"
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	ctx = llm.WithTraceContext(ctx, tc)
	attempts := 1
	for _, it := range r.Items {
		if v, _ := it.Get("update_mode"); v == "append" {
			attempts = appendConflictAttempts
		}
	}
	var out pipeline.Result
	for attempt := 1; ; attempt++ {
		req.Items = cloneItems(r.Items)
		out, err = p.RetainBatch(ctx, req)
		var conflict *pipeline.ConcurrentAppendConflictError
		if err == nil || !errors.As(err, &conflict) || attempt >= attempts {
			break
		}
	}
	if err != nil {
		rl.recorder.Flush()
		return pipeline.Result{}, err
	}
	var created []string
	for _, l := range out.MemoryIDs {
		created = append(created, l...)
	}
	rl.recorder.AttachMemoryIDs(ctx, tc, created, nil)
	rl.recorder.Flush()
	return out, nil
}
