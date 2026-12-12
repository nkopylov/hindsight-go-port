package tools

import (
	"context"
	"errors"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// echoEngine is the capture's EchoEngine: each method answers {"engine", "args", "kwargs"} with the
// values the tool passed, in the reference's positional/keyword split and order (datetimes as
// "<datetime iso>", budgets as "<Budget.NAME>"). A "boom" leaf raises a database error, "value-error"
// a ValueError, "missing" returns nothing. results overrides a method's answer (a value or an error).
type echoEngine struct {
	calls   []echoCall
	results map[string]any
}

type echoCall struct {
	name   string
	args   []any
	kwargs *pyjson.OrderedMap
}

func (c echoCall) kw(k string) any {
	v, _ := c.kwargs.Get(k)
	return v
}

func (e *echoEngine) last(name string) (echoCall, bool) {
	for i := len(e.calls) - 1; i >= 0; i-- {
		if e.calls[i].name == name {
			return e.calls[i], true
		}
	}
	return echoCall{}, false
}

func leaves(v any, out *[]any) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			leaves(e, out)
		}
	case *pyjson.OrderedMap:
		if x != nil {
			for _, e := range x.All() {
				leaves(e, out)
			}
		}
	default:
		*out = append(*out, v)
	}
}

func (e *echoEngine) do(name string, args []any, kv ...any) (any, error) {
	if args == nil {
		args = []any{}
	}
	c := echoCall{name: name, args: args, kwargs: om(kv...)}
	e.calls = append(e.calls, c)
	if r, ok := e.results[name]; ok {
		if err, ok := r.(error); ok {
			return nil, err
		}
		return r, nil
	}
	var flat []any
	leaves([]any{args, c.kwargs}, &flat)
	switch {
	case slices.Contains(flat, any("boom")):
		return nil, errors.New(`relation "memory_units" does not exist`)
	case slices.Contains(flat, any("value-error")):
		return nil, errors.New("engine rejected the value")
	case slices.Contains(flat, any("missing")):
		return nil, nil
	}
	return om("engine", name, "args", args, "kwargs", c.kwargs), nil
}

func optS(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optB(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func optF(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// optL is a list keyword: None for a nil list.
func optL(l []string) any {
	if l == nil {
		return nil
	}
	return strList(l)
}

func groupDump(g tags.Group) *pyjson.OrderedMap {
	switch g.Kind {
	case tags.And, tags.Or:
		l := make([]any, len(g.Filters))
		for i, f := range g.Filters {
			l[i] = groupDump(f)
		}
		return om("filters", l)
	case tags.Not:
		return om("filter", groupDump(*g.Filter))
	}
	return om("tags", strList(g.Tags), "match", string(g.Match), "resolve", string(g.Resolve))
}

func normGroup(g tags.Group) *pyjson.OrderedMap {
	name := map[tags.GroupKind]string{tags.Leaf: "<TagGroupLeaf>", tags.And: "<TagGroupAnd>", tags.Or: "<TagGroupOr>", tags.Not: "<TagGroupNot>"}[g.Kind]
	return om(name, groupDump(g))
}

func normDate(d pyiso.DateTime) string { return "<datetime " + d.Isoformat() + ">" }

func normBudget(b Budget) string {
	return map[Budget]string{BudgetLow: "<Budget.LOW>", BudgetMid: "<Budget.MID>", BudgetHigh: "<Budget.HIGH>"}[b]
}

func contentNorm(items []args.ContentDict) []any {
	out := make([]any, len(items))
	for i, d := range items {
		m := om("content", d.Content, "context", d.Context)
		if d.EventDate != nil {
			m.Set("event_date", normDate(*d.EventDate))
		}
		if d.Tags != nil {
			m.Set("tags", strList(d.Tags))
		}
		if d.Metadata != nil {
			m.Set("metadata", d.Metadata)
		}
		if d.DocumentID != nil {
			m.Set("document_id", *d.DocumentID)
		}
		if d.Strategy != nil {
			m.Set("strategy", *d.Strategy)
		}
		if d.UpdateMode != nil {
			m.Set("update_mode", *d.UpdateMode)
		}
		out[i] = m
	}
	return out
}

func asMap(v any) *pyjson.OrderedMap {
	m, _ := v.(*pyjson.OrderedMap)
	return m
}

func (e *echoEngine) ResolveBankAlias(_ context.Context, _ *engine.RequestContext, bankID string) (string, error) {
	if bankID == "alias-b" {
		return "real-b", nil
	}
	return bankID, nil
}

func (e *echoEngine) RefuseKnowledgeBank(context.Context, *engine.RequestContext, string) error {
	if err, ok := e.results["refuse_knowledge_bank"].(error); ok {
		return err
	}
	return nil
}

func (e *echoEngine) SubmitAsyncRetain(_ context.Context, _ *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) (*pyjson.OrderedMap, error) {
	v, err := e.do("submit_async_retain", nil, "bank_id", bankID, "contents", contentNorm(contents), "strategy", optS(strategy))
	if err != nil || v == nil {
		return nil, err
	}
	if _, over := e.results["submit_async_retain"]; over {
		return asMap(v), nil
	}
	return om("operation_id", v), nil
}

func (e *echoEngine) RetainBatch(_ context.Context, _ *engine.RequestContext, bankID string, contents []args.ContentDict, strategy *string) ([][]string, error) {
	v, err := e.do("retain_batch_async", nil, "bank_id", bankID, "contents", contentNorm(contents), "strategy", optS(strategy))
	if err != nil || v == nil {
		return nil, err
	}
	if l, ok := v.([][]string); ok {
		return l, nil
	}
	text, _ := pyjson.Dumps(v, pyjson.Options{})
	return [][]string{{text}}, nil
}

func echoRecallResult(text string) *pyjson.OrderedMap {
	fact := om("id", "echo", "text", text, "fact_type", "world", "entities", nil, "context", nil, "occurred_start", nil,
		"occurred_end", nil, "mentioned_at", nil, "document_id", nil, "metadata", nil, "chunk_id", nil, "tags", nil,
		"source_fact_ids", nil, "scores", nil)
	return om("results", []any{fact}, "trace", nil, "entities", nil, "chunks", nil, "source_facts", nil,
		"source_facts_truncated", nil, "documents", nil)
}

func (e *echoEngine) Recall(_ context.Context, _ *engine.RequestContext, p *RecallParams) (any, error) {
	kv := []any{"bank_id", p.BankID, "query", p.Query, "fact_type", strList(p.FactTypes),
		"prefer_observations", optB(p.PreferObservations), "budget", normBudget(p.Budget), "max_tokens", p.MaxTokens,
		"include_chunks", p.IncludeChunks, "max_chunk_tokens", p.MaxChunkTokens, "include_entities", p.IncludeEntities,
		"max_entity_tokens", p.MaxEntityTokens, "include_source_facts", p.IncludeSourceFacts,
		"max_source_facts_tokens", p.MaxSourceFacts}
	if p.Tags != nil {
		kv = append(kv, "tags", strList(p.Tags), "tags_match", string(*p.TagsMatch))
	}
	if p.TagGroups != nil {
		l := make([]any, len(p.TagGroups))
		for i, g := range p.TagGroups {
			l[i] = normGroup(g)
		}
		kv = append(kv, "tag_groups", l)
	}
	if p.QuestionDate != nil {
		kv = append(kv, "question_date", normDate(*p.QuestionDate))
	}
	if p.MinScores != nil {
		kv = append(kv, "min_scores", om("<MinScores>", om("semantic", optF(p.MinScores.Semantic),
			"keyword", optF(p.MinScores.Keyword), "reranker", optF(p.MinScores.Reranker), "final", optF(p.MinScores.Final))))
	}
	if p.TemporalWindow != nil {
		kv = append(kv, "temporal_window", []any{p.TemporalWindow.Start, p.TemporalWindow.End})
	}
	if p.Rerank {
		kv = append(kv, "prune", optB(p.Prune), "dedup", optB(p.Dedup))
	}
	v, err := e.do("recall_async", nil, kv...)
	if err != nil || v == nil {
		return v, err
	}
	if _, over := e.results["recall_async"]; over {
		return v, nil
	}
	text, _ := pyjson.Dumps(v, pyjson.Options{})
	return echoRecallResult(text), nil
}

func (e *echoEngine) Reflect(_ context.Context, _ *engine.RequestContext, p *ReflectParams) (*ReflectResult, error) {
	kv := []any{"bank_id", p.BankID, "query", p.Query, "budget", normBudget(p.Budget), "context", optS(p.Context),
		"max_tokens", p.MaxTokens, "apply_all_directives", p.ApplyAllDirectives}
	if p.ResponseSchema != nil {
		kv = append(kv, "response_schema", p.ResponseSchema)
	}
	if p.Tags != nil {
		kv = append(kv, "tags", strList(p.Tags), "tags_match", string(*p.TagsMatch))
	}
	v, err := e.do("reflect_async", nil, kv...)
	if err != nil {
		return nil, err
	}
	if r, ok := v.(*ReflectResult); ok {
		return r, nil
	}
	text, _ := pyjson.Dumps(v, pyjson.Options{})
	return &ReflectResult{Dump: om("text", text, "based_on", om(), "structured_output", nil, "structured_output_error", nil,
		"usage", nil, "tool_trace", []any{}, "llm_trace", []any{}, "directives_applied", []any{})}, nil
}

func (e *echoEngine) ListBanks(_ context.Context, _ *engine.RequestContext, query *string, limit, offset int) (any, error) {
	return e.do("list_banks", nil, "search_query", optS(query), "limit", limit, "offset", offset)
}

func (e *echoEngine) UpdateBank(_ context.Context, _ *engine.RequestContext, bankID string, u *BankUpdate) (*pyjson.OrderedMap, error) {
	var v any
	var err error
	if u.Create {
		v, err = e.do("update_bank", []any{bankID}, "name", optS(u.Name), "mission", optS(u.Mission))
	} else {
		var cu any
		if u.ConfigUpdates != nil {
			cu = u.ConfigUpdates
		}
		v, err = e.do("update_bank", []any{bankID}, "name", optS(u.Name), "config_updates", cu)
	}
	return asMap(v), err
}

func (e *echoEngine) EnsureBankProfile(_ context.Context, _ *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error) {
	v, err := e.do("ensure_bank_profile", []any{bankID})
	return asMap(v), err
}

func (e *echoEngine) GetBankProfile(_ context.Context, _ *engine.RequestContext, bankID string) (*pyjson.OrderedMap, error) {
	v, err := e.do("get_bank_profile", []any{bankID})
	return asMap(v), err
}

func (e *echoEngine) GetBankStats(_ context.Context, _ *engine.RequestContext, bankID string) (any, error) {
	return e.do("get_bank_stats", []any{bankID})
}

func (e *echoEngine) DeleteBank(_ context.Context, _ *engine.RequestContext, bankID string, factType *string, deleteProfile bool) (*pyjson.OrderedMap, error) {
	var v any
	var err error
	if deleteProfile && factType == nil {
		v, err = e.do("delete_bank", []any{bankID})
	} else {
		v, err = e.do("delete_bank", []any{bankID}, "fact_type", optS(factType), "delete_bank_profile", deleteProfile)
	}
	return asMap(v), err
}

func (e *echoEngine) ListTags(_ context.Context, _ *engine.RequestContext, bankID string, pattern *string, limit, offset int) (any, error) {
	return e.do("list_tags", []any{bankID}, "pattern", optS(pattern), "limit", limit, "offset", offset)
}

func (e *echoEngine) ListMemoryUnits(_ context.Context, _ *engine.RequestContext, q *MemoryListQuery) (any, error) {
	return e.do("list_memory_units", []any{q.BankID}, "fact_type", optS(q.FactType), "search_query", optS(q.SearchQuery),
		"limit", q.Limit, "offset", q.Offset, "tags", optL(q.Tags), "tags_match", string(q.TagsMatch))
}

func (e *echoEngine) GetMemoryUnit(_ context.Context, _ *engine.RequestContext, bankID, memoryID string) (any, error) {
	return e.do("get_memory_unit", []any{bankID, memoryID})
}

func (e *echoEngine) UpdateMemoryUnit(_ context.Context, _ *engine.RequestContext, bankID, memoryID string, u *MemoryUpdate) (any, error) {
	if u.State != nil {
		return e.do("update_memory_unit", []any{bankID, memoryID}, "state", *u.State, "reason", optS(u.Reason))
	}
	return e.do("update_memory_unit", []any{bankID, memoryID}, "text", optS(u.Text), "context", optS(u.Context),
		"occurred_start", optS(u.OccurredStart), "occurred_end", optS(u.OccurredEnd), "mentioned_at", optS(u.MentionedAt),
		"new_fact_type", optS(u.NewFactType), "entities", optL(u.Entities), "resolve_entities", u.ResolveEntities)
}

func (e *echoEngine) ListDocuments(_ context.Context, _ *engine.RequestContext, bankID string, q *string, limit, offset int) (any, error) {
	return e.do("list_documents", []any{bankID}, "search_query", optS(q), "limit", limit, "offset", offset)
}

func (e *echoEngine) GetDocument(_ context.Context, _ *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error) {
	v, err := e.do("get_document", []any{documentID, bankID})
	return asMap(v), err
}

func (e *echoEngine) DeleteDocument(_ context.Context, _ *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error) {
	v, err := e.do("delete_document", []any{documentID, bankID})
	return asMap(v), err
}

func (e *echoEngine) ListOperations(_ context.Context, _ *engine.RequestContext, bankID string, q *OperationsQuery) (any, error) {
	return e.do("list_operations", []any{bankID}, "status", optS(q.Status), "task_type", optS(q.TaskType),
		"limit", q.Limit, "offset", q.Offset, "exclude_parents", q.ExcludeParents)
}

func (e *echoEngine) GetOperationStatus(_ context.Context, _ *engine.RequestContext, bankID, operationID string) (any, error) {
	return e.do("get_operation_status", []any{bankID, operationID})
}

func (e *echoEngine) CancelOperation(_ context.Context, _ *engine.RequestContext, bankID, operationID string) (any, error) {
	return e.do("cancel_operation", []any{bankID, operationID})
}
