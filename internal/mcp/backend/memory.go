package backend

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	recallpipe "github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/temporal"
)

func retainItems(contents []args.ContentDict) []pipeline.Item {
	out := make([]pipeline.Item, len(contents))
	for i, d := range contents {
		m := om("content", d.Content, "context", d.Context)
		if d.EventDate != nil {
			m.Set("event_date", pyiso.Zoned{DateTime: *d.EventDate})
		}
		if d.Tags != nil {
			m.Set("tags", list(d.Tags))
		}
		if d.Metadata != nil {
			m.Set("metadata", d.Metadata)
		}
		for _, f := range []struct {
			key string
			v   *string
		}{{"document_id", d.DocumentID}, {"strategy", d.Strategy}, {"update_mode", d.UpdateMode}} {
			if f.v != nil {
				m.Set(f.key, *f.v)
			}
		}
		switch sc := d.ObservationScopes.(type) {
		case string:
			m.Set("observation_scopes", sc)
		case [][]string:
			l := make([]any, len(sc))
			for i, s := range sc {
				l[i] = list(s)
			}
			m.Set("observation_scopes", l)
		}
		out[i] = m
	}
	return out
}

func (b *Engine) SubmitAsyncRetain(ctx context.Context, rc *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) (*pyjson.OrderedMap, error) {
	res, err := b.Retain.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: bankID, Items: retainItems(contents), RC: rc, Strategy: strategy})
	if err != nil {
		return nil, opErr(err)
	}
	return om("operation_id", res.OperationID, "items_count", res.ItemsCount), nil
}

func (b *Engine) RetainBatch(ctx context.Context, rc *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) ([][]string, error) {
	res, err := b.Retain.RetainBatchAsync(ctx, entry.Request{BankID: bankID, Items: retainItems(contents), RC: rc, Strategy: str(strategy)})
	if err == nil && res.Cancelled {
		err = context.Canceled
	}
	if err != nil {
		return nil, opErr(err)
	}
	return res.MemoryIDs, nil
}

func (b *Engine) BankTimezone(ctx context.Context, _ *engine.RequestContext, bankID string) (string, error) {
	res, err := b.E.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return "", opErr(err)
	}
	name, _ := res.Get("default_timezone").(string)
	return name, nil
}

func metadata(m *pyjson.OrderedMap) any {
	if m == nil {
		return nil
	}
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		switch x := v.(type) {
		case nil:
		case string:
			out.Set(k, x)
		default:
			out.Set(k, pyval.Repr(x))
		}
	}
	return out
}

// memoryFact is a recalled fact's MemoryFact dump; scores is nil for a source fact.
func memoryFact(f *recallpipe.Fact, scores any) *pyjson.OrderedMap {
	r := f.RetrievalResult
	return om("id", r.ID, "text", r.Text, "fact_type", r.FactType, "entities", optList(f.Entities), "context", opt(r.Context),
		"occurred_start", iso(r.OccurredStart), "occurred_end", iso(r.OccurredEnd), "mentioned_at", iso(r.MentionedAt),
		"document_id", opt(r.DocumentID), "metadata", metadata(r.Metadata), "chunk_id", opt(r.ChunkID), "tags", optList(r.Tags),
		"source_fact_ids", optList(f.SourceFactIDs), "proof_count", opt(r.ObservationProofCount()), "scores", scores)
}

func (b *Engine) Recall(ctx context.Context, rc *engine.RequestContext, p *tools.RecallParams) (any, error) {
	req := recallpipe.Request{RC: rc, BankID: p.BankID, Query: p.Query, Budget: string(p.Budget), MaxTokens: p.MaxTokens,
		FactTypes: p.FactTypes, PreferObservations: p.PreferObservations, Tags: p.Tags, TagsMatch: tags.Any, TagGroups: p.TagGroups,
		IncludeEntities: p.IncludeEntities, MaxEntityTokens: p.MaxEntityTokens, IncludeChunks: p.IncludeChunks,
		MaxChunkTokens: p.MaxChunkTokens, IncludeSourceFacts: p.IncludeSourceFacts, MaxSourceFactsTokens: p.MaxSourceFacts,
		MaxSourceFactsTokensPerObservation: -1, Prune: p.Prune, Dedup: p.Dedup}
	if p.TagsMatch != nil {
		req.TagsMatch = *p.TagsMatch
	}
	if p.QuestionDate != nil {
		t := p.QuestionDate.Time()
		req.QuestionDate = &t
	}
	if s := p.MinScores; s != nil {
		req.MinScores = &recallpipe.MinScores{Semantic: s.Semantic, Keyword: s.Keyword, Reranker: s.Reranker, Final: s.Final}
	}
	if w := p.TemporalWindow; w != nil {
		req.TemporalWindow = &temporal.Window{Start: w.Start, End: w.End}
	}
	res, err := b.Recaller.Recall(ctx, req)
	if err != nil {
		return nil, opErr(err)
	}
	results := make([]any, len(res.Facts))
	for i := range res.Facts {
		s := res.Facts[i].Scores
		results[i] = memoryFact(&res.Facts[i], om("final", s.Final, "reranker", opt(s.Reranker), "semantic", opt(s.Semantic),
			"keyword", opt(s.Keyword)))
	}
	out := om("results", results, "trace", nil, "entities", nil, "chunks", nil, "source_facts", nil,
		"source_facts_truncated", nil, "documents", nil)
	if res.NoTypes {
		out.Set("entities", om())
		out.Set("chunks", om())
		return out, nil
	}
	if res.Entities != nil {
		m := om()
		for _, e := range res.Entities {
			m.Set(e.CanonicalName, om("entity_id", e.EntityID, "canonical_name", e.CanonicalName, "observations", []any{}))
		}
		out.Set("entities", m)
	}
	if res.Chunks != nil {
		m := om()
		for _, c := range res.Chunks {
			m.Set(c.ID, om("chunk_text", c.Text, "chunk_index", c.Index, "truncated", c.Truncated))
		}
		out.Set("chunks", m)
	}
	if res.SourceFacts != nil {
		m := om()
		for _, f := range res.SourceFacts {
			m.Set(f.ID, memoryFact(&recallpipe.Fact{RetrievalResult: f.RetrievalResult}, nil))
		}
		out.Set("source_facts", m)
	}
	if p.IncludeSourceFacts {
		out.Set("source_facts_truncated", res.SourceFactsTruncated)
	}
	return out, nil
}

func reflectFacts(l []reflect.Fact) []any {
	out := make([]any, len(l))
	for i, f := range l {
		out[i] = om("id", f.ID, "text", f.Text, "fact_type", f.FactType, "entities", nil, "context", opt(f.Context),
			"occurred_start", opt(f.OccurredStart), "occurred_end", opt(f.OccurredEnd), "mentioned_at", opt(f.MentionedAt),
			"document_id", opt(f.DocumentID), "metadata", object(f.Metadata), "chunk_id", opt(f.ChunkID), "tags", optList(f.Tags),
			"source_fact_ids", nil, "proof_count", nil, "scores", nil)
	}
	return out
}

func directiveRefs(l []reflect.DirectiveInfo) []any {
	out := make([]any, len(l))
	for i, d := range l {
		out[i] = om("id", d.ID, "name", d.Name, "content", d.Content)
	}
	return out
}

func (b *Engine) Reflect(ctx context.Context, rc *engine.RequestContext, p *tools.ReflectParams) (*tools.ReflectResult, error) {
	req := reflect.Request{RC: rc, BankID: p.BankID, Query: p.Query, Context: p.Context, Budget: string(p.Budget), MaxTokens: p.MaxTokens,
		ResponseSchema: p.ResponseSchema, Tags: p.Tags, TagsMatch: tags.Any, ApplyAllDirectives: p.ApplyAllDirectives}
	if p.TagsMatch != nil {
		req.TagsMatch = *p.TagsMatch
	}
	res, err := b.Reflector.Reflect(ctx, req)
	if err != nil {
		return nil, opErr(err)
	}
	toolTrace := make([]any, len(res.ToolTrace))
	for i, c := range res.ToolTrace {
		toolTrace[i] = om("tool", c.Tool, "reason", opt(c.Reason), "input", c.Input, "output", c.Output,
			"duration_ms", c.DurationMS, "iteration", c.Iteration, "started_at_ms", c.StartedAtMS)
	}
	llmTrace := make([]any, len(res.LLMTrace))
	for i, c := range res.LLMTrace {
		llmTrace[i] = om("scope", c.Scope, "duration_ms", c.DurationMS, "started_at_ms", c.StartedAtMS,
			"input_tokens", c.InputTokens, "output_tokens", c.OutputTokens)
	}
	u := res.Usage
	dump := om("text", res.Text, "abstained", res.Abstained,
		"based_on", om("world", reflectFacts(res.BasedOn.World), "experience", reflectFacts(res.BasedOn.Experience),
			"opinion", reflectFacts(res.BasedOn.Opinion), "observation", reflectFacts(res.BasedOn.Observation),
			"mental-models", reflectFacts(res.BasedOn.MentalModels), "directives", directiveRefs(res.BasedOn.Directives)),
		"structured_output", object(res.StructuredOutput), "structured_output_error", opt(res.StructuredOutputError),
		"usage", om("input_tokens", u.InputTokens, "output_tokens", u.OutputTokens, "total_tokens", u.TotalTokens,
			"cached_tokens", u.CachedTokens, "thoughts_tokens", u.ThoughtsTokens),
		"tool_trace", toolTrace, "llm_trace", llmTrace, "directives_applied", directiveRefs(res.DirectivesApplied))
	return &tools.ReflectResult{Dump: dump, StructuredOutput: object(res.StructuredOutput)}, nil
}
