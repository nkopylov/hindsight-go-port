package tools

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() {
	register("list_memories", listMemoriesTool)
	register("get_memory", getMemoryTool)
	register("update_memory", updateMemoryTool)
	register("invalidate_memory", invalidateMemoryTool)
	register("list_documents", listDocumentsTool)
	register("get_document", getDocumentTool)
	register("update_document", updateDocumentTool)
	register("delete_document", deleteDocumentTool)
	register("list_operations", listOperationsTool)
	register("get_operation", getOperationTool)
	register("cancel_operation", cancelOperationTool)
}

func listMemoriesTool(ctx context.Context, x *call, a *catalog.ListMemoriesArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing memories"}, func(bank string) (any, error) {
		return x.Engine.ListMemoryUnits(ctx, x.rc(), &MemoryListQuery{BankID: bank, FactType: a.Type, SearchQuery: a.Q,
			Limit: a.Limit, Offset: a.Offset, Tags: a.Tags, TagsMatch: tags.Match(a.TagsMatch)})
	})
}

func memoryOrNotFound(id string, v any, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, notFound("Memory '%s' not found", id)
	}
	return v, nil
}

func getMemoryTool(ctx context.Context, x *call, a *catalog.GetMemoryArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting memory"}, func(bank string) (any, error) {
		v, err := x.Engine.GetMemoryUnit(ctx, x.rc(), bank, a.MemoryID)
		return memoryOrNotFound(a.MemoryID, v, err)
	})
}

func updateMemoryTool(ctx context.Context, x *call, a *catalog.UpdateMemoryArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "updating memory", policy: expected}, func(bank string) (any, error) {
		v, err := x.Engine.UpdateMemoryUnit(ctx, x.rc(), bank, a.MemoryID, &MemoryUpdate{Text: a.Text, Context: a.Context,
			OccurredStart: a.OccurredStart, OccurredEnd: a.OccurredEnd, MentionedAt: a.MentionedAt,
			NewFactType: a.FactType, Entities: a.Entities, ResolveEntities: a.ResolveEntities})
		return memoryOrNotFound(a.MemoryID, v, err)
	})
}

func invalidateMemoryTool(ctx context.Context, x *call, a *catalog.InvalidateMemoryArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "invalidating memory", policy: expected}, func(bank string) (any, error) {
		state := "invalidated"
		if a.Restore {
			state = "valid"
		}
		v, err := x.Engine.UpdateMemoryUnit(ctx, x.rc(), bank, a.MemoryID, &MemoryUpdate{State: &state, Reason: a.Reason})
		return memoryOrNotFound(a.MemoryID, v, err)
	})
}

func listDocumentsTool(ctx context.Context, x *call, a *catalog.ListDocumentsArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing documents"}, func(bank string) (any, error) {
		return x.Engine.ListDocuments(ctx, x.rc(), bank, a.Q, a.Limit, a.Offset)
	})
}

func getDocumentTool(ctx context.Context, x *call, a *catalog.GetDocumentArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting document"}, func(bank string) (any, error) {
		d, err := x.Engine.GetDocument(ctx, x.rc(), a.DocumentID, bank)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, notFound("Document '%s' not found", a.DocumentID)
		}
		return without(d, "attachment_filenames"), nil
	})
}

func deleteDocumentTool(ctx context.Context, x *call, a *catalog.DeleteDocumentArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "deleting document"}, func(bank string) (any, error) {
		res, err := x.Engine.DeleteDocument(ctx, x.rc(), a.DocumentID, bank)
		if err != nil {
			return nil, err
		}
		return merge(om("status", "deleted", "document_id", a.DocumentID), res), nil
	})
}

func updateDocumentTool(ctx context.Context, x *call, a *catalog.UpdateDocumentArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "updating document"}, func(bank string) (any, error) {
		if a.Tags == nil && a.AddTags == nil && a.RemoveTags == nil && a.ObservationScopes == nil {
			return nil, &toolError{"At least one field (tags, add_tags, remove_tags, observation_scopes) must be provided"}
		}
		updated, err := x.Engine.UpdateDocument(ctx, x.rc(), a.DocumentID, bank, &DocumentUpdate{Tags: a.Tags,
			AddTags: a.AddTags, RemoveTags: a.RemoveTags, ObservationScopes: a.ObservationScopes})
		if err != nil {
			return nil, err
		}
		if !updated {
			return nil, notFound("Document '%s' not found in bank '%s'", a.DocumentID, bank)
		}
		return om("status", "updated", "document_id", a.DocumentID), nil
	})
}

func listOperationsTool(ctx context.Context, x *call, a *catalog.ListOperationsArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing operations"}, func(bank string) (any, error) {
		return x.Engine.ListOperations(ctx, x.rc(), bank, &OperationsQuery{Status: a.Status, TaskType: a.Type,
			Limit: a.Limit, Offset: a.Offset, ExcludeParents: a.ExcludeParents})
	})
}

func getOperationTool(ctx context.Context, x *call, a *catalog.GetOperationArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting operation"}, func(bank string) (any, error) {
		return x.Engine.GetOperationStatus(ctx, x.rc(), bank, a.OperationID)
	})
}

func cancelOperationTool(ctx context.Context, x *call, a *catalog.CancelOperationArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "cancelling operation"}, func(bank string) (any, error) {
		return x.Engine.CancelOperation(ctx, x.rc(), bank, a.OperationID)
	})
}
