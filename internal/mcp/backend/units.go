package backend

import (
	"context"
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/memories/curation"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func (b *Engine) ListMemoryUnits(ctx context.Context, rc *engine.RequestContext, q *tools.MemoryListQuery) (any, error) {
	page, err := b.Memories.List(ctx, rc, pg.MemoryListQuery{BankID: q.BankID, FactType: str(q.FactType),
		SearchQuery: str(q.SearchQuery), Tags: q.Tags, TagsMatch: q.TagsMatch, Limit: int64(q.Limit),
		Offset: big.NewInt(int64(q.Offset))})
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(page.Items))
	for i, it := range page.Items {
		items[i] = om("id", it.ID, "text", it.Text, "context", it.Context, "date", it.Date, "fact_type", it.FactType,
			"document_id", opt(it.DocumentID), "mentioned_at", opt(it.MentionedAt), "occurred_start", opt(it.OccurredStart),
			"occurred_end", opt(it.OccurredEnd), "entities", it.Entities, "chunk_id", opt(it.ChunkID),
			"proof_count", it.ProofCount, "tags", list(it.Tags), "metadata", it.Metadata,
			"consolidated_at", opt(it.ConsolidatedAt), "consolidation_failed_at", opt(it.ConsolidationFailedAt),
			"state", it.State, "invalidation_reason", opt(it.InvalidationReason), "invalidated_at", opt(it.InvalidatedAt),
			"edited_at", opt(it.EditedAt), "updated_at", opt(it.UpdatedAt), "source_memory_ids", list(it.SourceMemoryIDs))
	}
	return om("items", items, "total", page.Total, "limit", q.Limit, "offset", q.Offset), nil
}

func (b *Engine) GetMemoryUnit(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string) (any, error) {
	m, err := b.Memories.Get(ctx, rc, bankID, memoryID)
	if err != nil || m == nil {
		return nil, opErr(err)
	}
	return m, nil
}

func (b *Engine) UpdateMemoryUnit(ctx context.Context, rc *engine.RequestContext, bankID, memoryID string, u *tools.MemoryUpdate) (any, error) {
	m, err := b.Curation.Update(ctx, rc, bankID, memoryID, curation.Update{Text: u.Text, Context: u.Context,
		OccurredStart: u.OccurredStart, OccurredEnd: u.OccurredEnd, MentionedAt: u.MentionedAt, FactType: u.NewFactType,
		Entities: u.Entities, ExactEntities: !u.ResolveEntities, State: u.State, Reason: u.Reason})
	if err != nil || m == nil {
		return nil, opErr(err)
	}
	return m, nil
}

func (b *Engine) ListDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, searchQuery *string, limit, offset int) (any, error) {
	l, err := b.Documents.List(ctx, rc, documents.ListQuery{BankID: bankID, SearchQuery: searchQuery,
		TagsMatch: tags.AnyStrict, Limit: int64(limit), Offset: big.NewInt(int64(offset))})
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(l.Items))
	for i, d := range l.Items {
		items[i] = om("id", d.ID, "bank_id", d.BankID, "content_hash", opt(d.ContentHash), "created_at", d.CreatedAt,
			"updated_at", d.UpdatedAt, "text_length", d.TextLength, "memory_unit_count", d.MemoryUnitCount,
			"retain_params", object(d.RetainParams), "document_metadata", object(d.DocumentMetadata),
			"tags", list(d.Tags), "matched_fields", list(d.MatchedFields))
	}
	return om("items", items, "total", l.Total, "limit", limit, "offset", offset, "total_is_estimate", l.TotalIsEstimate, "next_cursor", opt(l.NextCursor)), nil
}

func (b *Engine) GetDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error) {
	d, err := b.Documents.Get(ctx, rc, bankID, documentID)
	if err != nil || d == nil {
		return nil, opErr(err)
	}
	return om("id", d.ID, "bank_id", d.BankID, "original_text", opt(d.OriginalText), "content_hash", opt(d.ContentHash),
		"memory_unit_count", d.MemoryUnitCount,
		"nodes_by_fact_type", om("world", d.World, "experience", d.Experience, "observation", d.Observation),
		"created_at", d.CreatedAt, "updated_at", d.UpdatedAt, "tags", list(d.Tags),
		"document_metadata", object(d.DocumentMetadata), "retain_params", object(d.RetainParams),
		"observation_scopes", d.ObservationScopes), nil
}

func (b *Engine) DeleteDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string) (*pyjson.OrderedMap, error) {
	res, err := b.Documents.Delete(ctx, rc, bankID, documentID)
	if err != nil {
		return nil, opErr(err)
	}
	deleted := 0
	if res.DocumentDeleted {
		deleted = 1
	}
	return om("document_deleted", deleted, "memory_units_deleted", res.MemoryUnitsDeleted), nil
}

func (b *Engine) UpdateDocument(ctx context.Context, rc *engine.RequestContext, documentID, bankID string, u *tools.DocumentUpdate) (bool, error) {
	ok, err := b.Documents.Update(ctx, rc, bankID, documentID, documents.Update{Tags: u.Tags, AddTags: u.AddTags,
		RemoveTags: u.RemoveTags, ObservationScopes: u.ObservationScopes})
	return ok, opErr(err)
}

// progress is the stored snapshot, its keys in jsonb order.
func progress(p *operations.Progress) any {
	if p == nil {
		return nil
	}
	m := om("at", p.At, "stage", p.Stage)
	if p.Total != nil {
		m.Set("total", *p.Total)
	}
	if p.Detail != nil {
		m.Set("detail", p.Detail)
	}
	if p.Processed != nil {
		m.Set("processed", *p.Processed)
	}
	return m
}

func details(d *operations.Details) any {
	if d == nil {
		return nil
	}
	return om("operation_type", "refresh_mental_model", "outcome", d.Outcome, "failure_reason", opt(d.FailureReason))
}

func (b *Engine) ListOperations(ctx context.Context, rc *engine.RequestContext, bankID string, q *tools.OperationsQuery) (any, error) {
	total, ops, err := b.Operations.List(ctx, rc, bankID, operations.ListOptions{Status: str(q.Status), Type: str(q.TaskType),
		Limit: int64(q.Limit), Offset: big.NewInt(int64(q.Offset)), ExcludeParents: q.ExcludeParents})
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(ops))
	for i, x := range ops {
		items[i] = om("id", x.ID, "task_type", x.Type, "operation_id", x.ID, "operation_type", x.Type,
			"items_count", x.ItemsCount, "document_id", opt(x.DocumentID), "filename", opt(x.Filename),
			"mental_model_id", opt(x.MentalModelID), "details", details(x.Details), "created_at", x.CreatedAt,
			"updated_at", opt(x.UpdatedAt), "started_at", opt(x.StartedAt), "completed_at", opt(x.CompletedAt), "status", x.Status, "error_message", opt(x.ErrorMessage),
			"retry_count", x.RetryCount, "next_retry_at", opt(x.NextRetryAt), "progress", progress(x.Progress))
	}
	return om("total", total, "operations", items), nil
}

func (b *Engine) GetOperationStatus(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (any, error) {
	st, err := b.Operations.Get(ctx, rc, bankID, operationID, false)
	if err != nil {
		return nil, opErr(err)
	}
	if st.Type == nil {
		return om("operation_id", operationID, "status", st.Status, "operation_type", nil, "id", operationID, "task_type", nil,
			"created_at", nil, "updated_at", nil, "completed_at", nil, "error_message", nil), nil
	}
	var retries int64
	if st.RetryCount != nil {
		retries = *st.RetryCount
	}
	out := om("operation_id", operationID, "status", st.Status, "operation_type", *st.Type, "id", operationID,
		"task_type", *st.Type, "mental_model_id", opt(st.MentalModelID), "created_at", opt(st.CreatedAt),
		"updated_at", opt(st.UpdatedAt), "started_at", opt(st.StartedAt), "completed_at", opt(st.CompletedAt), "error_message", opt(st.ErrorMessage),
		"retry_count", retries, "next_retry_at", opt(st.NextRetryAt), "progress", progress(st.Progress),
		"details", details(st.Details), "result_metadata", object(st.ResultMetadata))
	if st.IsParent {
		children := make([]any, len(st.Children))
		for i, c := range st.Children {
			children[i] = om("operation_id", c.OperationID, "status", c.Status, "sub_batch_index", opt(c.SubBatchIndex),
				"items_count", opt(c.ItemsCount), "error_message", opt(c.ErrorMessage))
		}
		out.Set("child_operations", children)
	}
	out.Set("task_payload", nil)
	return out, nil
}

func (b *Engine) CancelOperation(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (any, error) {
	msg, err := b.Operations.Cancel(ctx, rc, bankID, operationID)
	if err != nil {
		return nil, opErr(err)
	}
	return om("success", true, "message", msg, "operation_id", operationID, "bank_id", bankID), nil
}
