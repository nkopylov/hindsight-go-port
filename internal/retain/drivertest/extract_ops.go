package drivertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/mock"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

// OpExtractFactsFromContents runs fact extraction on given contents under the bank's resolved
// configuration (and an optional retain strategy) with the engine's retain LLM.
const OpExtractFactsFromContents = "extract_facts_from_contents"

func init() {
	Register(OpExtractFactsFromContents, extractFactsFromContents)
}

type retainLLM struct {
	provider *llm.Provider
	recorder *llmtrace.Recorder
}

var (
	retainLLMMu  sync.Mutex
	retainLLMFor = map[*Env]*retainLLM{}
)

// llmImpl builds the configured LLM implementation as the server does, with the retain
// timeout; rec traces its calls (nil: untraced).
func llmImpl(e *Env, rec llm.Recorder) (impl llm.Interface, name, model string, err error) {
	s := &e.Engine.Config.Static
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
		return nil, "", "", errors.New("drive: a separate retain LLM (HINDSIGHT_API_RETAIN_LLM_PROVIDER/MODEL/BASE_URL/API_KEY) is not wired")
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
	l.Clock = e.Clock
	return l, o.Provider, o.Model, nil
}

// verifyStartupLLM is the engine's startup probe of the LLM, unless SKIP_LLM_VERIFICATION: a
// failure is logged and the engine starts anyway.
func verifyStartupLLM(ctx context.Context, e *Env) error {
	if e.Engine.Config.Static.SkipLLMVerification {
		return nil
	}
	impl, _, _, err := llmImpl(e, nil)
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

// retainLLMOf is the driver process's retain LLM, built once: the retain call defaults, the
// permits and the llm_requests recorder around the configured implementation.
func retainLLMOf(e *Env) (*retainLLM, error) {
	retainLLMMu.Lock()
	defer retainLLMMu.Unlock()
	if r := retainLLMFor[e]; r != nil {
		return r, nil
	}
	s := &e.Engine.Config.Static
	rec := llmtrace.NewRecorder(s, func() *pool.Pool { return e.Engine.Pool }, e.Engine.Names, e.Clock)
	permits, err := llm.NewPermits(s)
	if err != nil {
		return nil, err
	}
	impl, name, model, err := llmImpl(e, rec)
	if err != nil {
		return nil, err
	}
	p := &llm.Provider{Name: name, Model: model, Impl: impl, Defaults: llm.ResolveOperationDefaults(s).Retain,
		StrictSchema: s.LLMStrictSchema, Permits: permits, Recorder: rec}
	r := &retainLLM{provider: p, recorder: rec}
	retainLLMFor[e] = r
	return r, nil
}

func extractFactsFromContents(ctx context.Context, e *Env, a map[string]any) (any, error) {
	bankID, err := String(a, "bank_id")
	if err != nil {
		return nil, err
	}
	rawContents, _ := a["contents"].([]any)
	contents := make([]extract.Content, len(rawContents))
	for i, rc := range rawContents {
		m, ok := rc.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("contents[%d]: want an object", i)
		}
		if contents[i], err = decodeContent(m); err != nil {
			return nil, fmt.Errorf("contents[%d]: %w", i, err)
		}
	}
	res, err := e.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	strategy, _ := a["strategy"].(string)
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		if res, err = e.Engine.Resolver.ApplyStrategy(res, strategy); err != nil {
			return nil, err
		}
	}
	settings, err := extract.SettingsFrom(res.Static, res.Get)
	if err != nil {
		return nil, err
	}
	rl, err := retainLLMOf(e)
	if err != nil {
		return nil, err
	}
	op := "retain"
	ctx = llm.WithTraceContext(ctx, llm.OperationTraceContext(ctx, &bankID, &op, nil))
	x := &extract.Extractor{LLM: rl.provider, Provider: rl.provider.Name, Model: rl.provider.Model, Settings: settings}
	out, err := x.FromContents(ctx, contents)
	rl.recorder.Flush()
	if err != nil {
		var pe *pyval.Exception
		if errors.As(err, &pe) {
			return nil, &extract.Error{Class: pe.Class, Msg: pe.Msg}
		}
		return nil, err
	}
	text, err := pyjson.Dumps(extractionResultJSON(out), pyjson.Options{})
	if err != nil {
		return nil, err
	}
	return json.RawMessage(text), nil
}

// pyJSON turns a decoded step value into the internal/pyjson value json.loads would give.
func pyJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return pyjson.Loads(b)
}

func decodeContent(m map[string]any) (extract.Content, error) {
	c := extract.Content{}
	c.Content, _ = m["content"].(string)
	c.Context, _ = m["context"].(string)
	switch d := m["event_date"].(type) {
	case nil:
	case time.Time:
		z := zonedOf(d)
		c.EventDate = &z
	default:
		return c, fmt.Errorf("event_date: want a $dt, got %T", d)
	}
	if md, ok := m["metadata"].(map[string]any); ok {
		if len(md) > 1 {
			return c, errors.New("metadata: more than one key loses its order in the driver protocol")
		}
		om := pyjson.NewOrderedMap()
		for k, v := range md {
			if v == nil {
				continue
			}
			pv, err := pyJSON(v)
			if err != nil {
				return c, err
			}
			om.Set(k, pv)
		}
		c.Metadata = om
	} else {
		c.Metadata = pyjson.NewOrderedMap()
	}
	if tags, ok := m["tags"].([]any); ok {
		c.Tags = make([]string, 0, len(tags))
		for _, t := range tags {
			s, _ := t.(string)
			c.Tags = append(c.Tags, s)
		}
	} else {
		c.Tags = []string{}
	}
	if sc, ok := m["observation_scopes"]; ok && sc != nil {
		pv, err := pyJSON(sc)
		if err != nil {
			return c, err
		}
		c.ObservationScopes = pv
	}
	return c, nil
}

// zonedOf is an aware datetime with a fixed UTC offset ($dt values carry an offset).
func zonedOf(t time.Time) pyiso.Zoned {
	_, off := t.Zone()
	return pyiso.Zoned{DateTime: pyiso.DateTime{
		Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(), Minute: t.Minute(), Second: t.Second(),
		Microsecond: t.Nanosecond() / 1000, Aware: true, OffsetUS: int64(off) * 1_000_000,
	}}
}

func isoOrNone(z *pyiso.Zoned) any {
	if z == nil {
		return nil
	}
	return z.Isoformat()
}

func strList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func orderedPairs(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// extractionResultJSON is the Python driver's encoding of an ExtractionResult dataclass.
func extractionResultJSON(r extract.Result) *pyjson.OrderedMap {
	facts := make([]any, len(r.Facts))
	for i, f := range r.Facts {
		rels := make([]any, len(f.CausalRelations))
		for j, c := range f.CausalRelations {
			rels[j] = orderedPairs("relation_type", c.RelationType, "target_fact_index", int64(c.TargetFactIndex))
		}
		var where any
		if f.Where != nil {
			where = *f.Where
		}
		var metadata any = pyjson.NewOrderedMap()
		if f.Metadata != nil {
			metadata = f.Metadata
		}
		facts[i] = orderedPairs(
			"fact_text", f.FactText, "fact_type", f.FactType, "entities", strList(f.Entities),
			"occurred_start", isoOrNone(f.OccurredStart), "occurred_end", isoOrNone(f.OccurredEnd), "where", where,
			"causal_relations", rels, "content_index", int64(f.ContentIndex), "chunk_index", int64(f.ChunkIndex),
			"context", f.Context, "mentioned_at", isoOrNone(f.MentionedAt), "metadata", metadata,
			"tags", strList(f.Tags), "attachment_ids", strList(f.AttachmentIDs), "observation_scopes", f.ObservationScopes,
		)
	}
	chunks := make([]any, len(r.Chunks))
	for i, c := range r.Chunks {
		chunks[i] = orderedPairs("chunk_text", c.ChunkText, "fact_count", int64(c.FactCount),
			"content_index", int64(c.ContentIndex), "chunk_index", int64(c.ChunkIndex))
	}
	u := r.Usage
	return orderedPairs("facts", facts, "chunks", chunks, "usage", orderedPairs(
		"input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
		"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens))
}
