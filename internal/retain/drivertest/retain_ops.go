package drivertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// OpRetainBatch runs retain_batch the way the engine's internal sync entry does: the bank's
// resolved configuration and strategy, the retain LLM, one trace for the call, the append retry,
// and the created units mapped onto the trace.
const OpRetainBatch = "retain_batch"

// appendConflictAttempts is how often an append that lost its race is redone.
const appendConflictAttempts = 3

func init() {
	Register(OpRetainBatch, retainBatch)
}

var (
	pipelineMu  sync.Mutex
	pipelineFor = map[*Env]*pipeline.Pipeline{}
)

func pipelineOf(e *Env, rec *llmtrace.Recorder) (*pipeline.Pipeline, error) {
	pipelineMu.Lock()
	defer pipelineMu.Unlock()
	if p := pipelineFor[e]; p != nil {
		return p, nil
	}
	s := &e.Engine.Config.Static
	emb := e.Embeddings
	if emb == nil {
		return nil, errors.New("drive: no embeddings client")
	}
	emb.Recorder = llmtrace.Embeddings{R: rec}
	emb.Clock = e.Clock
	emb.BankID = func(ctx context.Context) string {
		if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
			return *tc.BankID
		}
		return ""
	}
	enc, err := tokenizer.Get(s.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	p := &pipeline.Pipeline{Store: store.New(e.Engine), Clock: e.Clock, IDs: ids.Default, Engine: e.Engine,
		Entities: entityStateOf(e).r, Embedder: emb, Tokens: enc}
	pipelineFor[e] = p
	return p, nil
}

// itemValue is a decoded step value as a retain item holds it: datetimes as aware datetimes,
// objects as OrderedMaps with sorted keys.
func itemValue(v any) any {
	if t, ok := v.(time.Time); ok {
		return *zoned(t)
	}
	if m, ok := v.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := pyjson.NewOrderedMap()
		for _, k := range keys {
			out.Set(k, itemValue(m[k]))
		}
		return out
	}
	if l, ok := v.([]any); ok {
		out := make([]any, len(l))
		for i, x := range l {
			out[i] = itemValue(x)
		}
		return out
	}
	return pyValue(v)
}

func retainItems(v any) ([]pipeline.Item, error) {
	l, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("contents: want a list, got %T", v)
	}
	out := make([]pipeline.Item, len(l))
	for i, x := range l {
		m, isMap := itemValue(x).(*pyjson.OrderedMap)
		if !isMap {
			return nil, fmt.Errorf("contents[%d]: want an object", i)
		}
		out[i] = m
	}
	return out, nil
}

func optString(a map[string]any, key string) *string {
	if s, ok := a[key].(string); ok {
		return &s
	}
	return nil
}

func entityLabelsOf(v any) (*entitylabels.Config, error) {
	if !pyval.Truthy(v) {
		return nil, nil
	}
	return entitylabels.Parse(v)
}

func retainBatch(ctx context.Context, e *Env, raw map[string]any) (any, error) {
	a := args(raw)
	bankID, err := String(raw, "bank_id")
	if err != nil {
		return nil, err
	}
	items, err := retainItems(raw["contents"])
	if err != nil {
		return nil, err
	}
	res, err := e.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	if e.Engine.Config.Static.LLMProvider == "none" {
		return nil, fmt.Errorf("%w: LLM provider none (forced chunks mode, P2.34)", ErrNotImplemented)
	}
	strategy := a.str("strategy")
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		if res, err = e.Engine.Resolver.ApplyStrategy(res, strategy); err != nil {
			return nil, err
		}
	}
	xs, err := extract.SettingsFrom(res.Static, res.Get)
	if err != nil {
		return nil, err
	}
	labels, err := entityLabelsOf(res.Get("entity_labels"))
	if err != nil {
		return nil, err
	}
	batchSize, _ := res.Get("retain_chunk_batch_size").(int64)
	storeText, _ := res.Get("store_document_text").(bool)
	tz, _ := res.Get("default_timezone").(string)
	rl, err := retainLLMOf(e)
	if err != nil {
		return nil, err
	}
	p, err := pipelineOf(e, rl.recorder)
	if err != nil {
		return nil, err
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
	isFirst := true
	if b, ok := raw["is_first_batch"].(bool); ok {
		isFirst = b
	}
	offset := 0
	if n, ok := pyValue(raw["chunk_index_offset"]).(int64); ok {
		offset = int(n)
	}
	var docTags []string
	if l, ok := raw["document_tags"].([]any); ok {
		docTags = []string{}
		for _, t := range l {
			s, _ := t.(string)
			docTags = append(docTags, s)
		}
	}
	req := pipeline.Request{BankID: bankID, DocumentID: a.str("document_id"), IsFirstBatch: isFirst, DocumentTags: docTags,
		OperationID: a.str("operation_id"), FullDocumentBody: optString(raw, "full_document_body"), DefaultTimezone: tz,
		Settings: set, FactTypeOverride: a.str("fact_type_override"), DocumentBodyHash: optString(raw, "document_body_hash"),
		ChunkIndexOffset: offset}

	op := "retain"
	tc := llm.OperationTraceContext(ctx, &bankID, &op, nil)
	ctx = llm.WithTraceContext(ctx, tc)
	isAppend := false
	for _, it := range items {
		if v, _ := it.Get("update_mode"); v == "append" {
			isAppend = true
		}
	}
	attempts := 1
	if isAppend {
		attempts = appendConflictAttempts
	}
	var out pipeline.Result
	for attempt := 1; ; attempt++ {
		req.Items = cloneItems(items)
		out, err = p.RetainBatch(ctx, req)
		var conflict *pipeline.ConcurrentAppendConflictError
		if err == nil || !errors.As(err, &conflict) || attempt >= attempts {
			break
		}
	}
	if errors.Is(err, pipeline.ErrDeltaNotPorted) {
		rl.recorder.Flush()
		return nil, fmt.Errorf("%w: %v", ErrNotImplemented, err)
	}
	if err != nil {
		rl.recorder.Flush()
		return nil, err
	}
	var created []string
	for _, l := range out.MemoryIDs {
		created = append(created, l...)
	}
	rl.recorder.AttachMemoryIDs(ctx, tc, created, nil)
	rl.recorder.Flush()
	return retainResultJSON(out)
}

// retainLLMCap is how many retain LLM calls may run at once: the global cap, or the retain cap
// when that is lower.
func retainLLMCap(s *config.StaticConfig) int {
	n := s.LLMMaxConcurrent
	if s.RetainLLMMaxConcurrent != nil && *s.RetainLLMMaxConcurrent < n {
		n = *s.RetainLLMMaxConcurrent
	}
	return max(n, 0)
}

func cloneItems(items []pipeline.Item) []pipeline.Item {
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

// retainResultJSON is the Python driver's encoding of a RetainBatchResult.
func retainResultJSON(r pipeline.Result) (any, error) {
	ids := make([]any, len(r.MemoryIDs))
	for i, l := range r.MemoryIDs {
		ids[i] = strList(l)
	}
	var tokens any
	if r.ProcessedContentTokens != nil {
		tokens = int64(*r.ProcessedContentTokens)
	}
	u := r.Usage
	m := orderedPairs("memory_ids", ids, "usage", orderedPairs(
		"input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
		"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens), "processed_content_tokens", tokens)
	text, err := pyjson.Dumps(m, pyjson.Options{})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}
