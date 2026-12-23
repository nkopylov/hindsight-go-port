package tools

import (
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// KnowledgeBanks is what the knowledge-bank tools call; the answers are those of the HTTP routes.
type KnowledgeBanks interface {
	ListBanks(ctx context.Context, rc *engine.RequestContext, query *string, limit, offset int) (any, error)
	CreateBank(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error)
	GetBank(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error)
	DeleteBank(ctx context.Context, rc *engine.RequestContext, bankID string) error
	Search(ctx context.Context, rc *engine.RequestContext, bankID string, req knowledge.SearchRequest) (any, error)
	Ingest(ctx context.Context, rc *engine.RequestContext, bankID string, item *knowledge.Item) (any, error)
	ListDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, f kb.DocumentFilter) (any, error)
	GetDocument(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (any, error)
	DeleteDocument(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) error
	ListTags(ctx context.Context, rc *engine.RequestContext, bankID string, pattern *string, limit, offset int) (any, error)
}

func init() {
	register("list_knowledge_banks", func(ctx context.Context, x *call, a *catalog.ListKnowledgeBanksArgs) (*server.Result, error) {
		v, err := x.knowledge(func(k KnowledgeBanks) (any, error) { return k.ListBanks(ctx, x.rc(), a.Query, a.Limit, a.Offset) })
		return x.knowledgeResult(v, err, "listing knowledge banks", "banks", []any{})
	})
	register("create_knowledge_bank", func(ctx context.Context, x *call, a *catalog.CreateKnowledgeBankArgs) (*server.Result, error) {
		v, err := x.knowledge(func(k KnowledgeBanks) (any, error) { return k.CreateBank(ctx, x.rc(), a.BankID) })
		return x.knowledgeResult(v, err, "creating knowledge bank")
	})
	register("get_knowledge_bank", func(ctx context.Context, x *call, a *catalog.GetKnowledgeBankArgs) (*server.Result, error) {
		return x.onKnowledgeBank(ctx, spec{bankID: a.BankID, action: "getting knowledge bank"}, func(k KnowledgeBanks, bank string) (any, error) {
			return k.GetBank(ctx, x.rc(), bank)
		})
	})
	register("delete_knowledge_bank", func(ctx context.Context, x *call, a *catalog.DeleteKnowledgeBankArgs) (*server.Result, error) {
		return x.onKnowledgeBank(ctx, spec{bankID: a.BankID, action: "deleting knowledge bank"}, func(k KnowledgeBanks, bank string) (any, error) {
			return om("deleted", true), k.DeleteBank(ctx, x.rc(), bank)
		})
	})
	register("search_knowledge_bank", searchKnowledgeBankTool)
	register("ingest_knowledge_text", func(ctx context.Context, x *call, a *catalog.IngestKnowledgeTextArgs) (*server.Result, error) {
		return x.onKnowledgeBank(ctx, spec{bankID: a.BankID, action: "ingesting knowledge text"}, func(k KnowledgeBanks, bank string) (any, error) {
			if a.Text == "" {
				return nil, &toolError{"text must not be empty"}
			}
			return k.Ingest(ctx, x.rc(), bank, &knowledge.Item{Data: []byte(a.Text), Filename: a.Filename, ContentType: "text/markdown",
				DocumentID: a.DocumentID, Tags: append([]string{}, a.Tags...), Strategy: a.Strategy})
		})
	})
	register("list_knowledge_documents", func(ctx context.Context, x *call, a *catalog.ListKnowledgeDocumentsArgs) (*server.Result, error) {
		s := spec{bankID: a.BankID, action: "listing knowledge documents", extra: []any{"documents", []any{}}}
		return x.onKnowledgeBank(ctx, s, func(k KnowledgeBanks, bank string) (any, error) {
			return k.ListDocuments(ctx, x.rc(), bank, kb.DocumentFilter{Limit: a.Limit, Offset: a.Offset, Query: a.Q, Status: a.Status,
				MediaType: a.MediaType, Tags: a.Tags})
		})
	})
	register("get_knowledge_document", func(ctx context.Context, x *call, a *catalog.GetKnowledgeDocumentArgs) (*server.Result, error) {
		return x.onKnowledgeBank(ctx, spec{bankID: a.BankID, action: "getting knowledge document"}, func(k KnowledgeBanks, bank string) (any, error) {
			return k.GetDocument(ctx, x.rc(), bank, a.DocumentID)
		})
	})
	register("delete_knowledge_document", func(ctx context.Context, x *call, a *catalog.DeleteKnowledgeDocumentArgs) (*server.Result, error) {
		return x.onKnowledgeBank(ctx, spec{bankID: a.BankID, action: "deleting knowledge document"}, func(k KnowledgeBanks, bank string) (any, error) {
			return om("deleted", true), k.DeleteDocument(ctx, x.rc(), bank, a.DocumentID)
		})
	})
	register("list_knowledge_tags", func(ctx context.Context, x *call, a *catalog.ListKnowledgeTagsArgs) (*server.Result, error) {
		s := spec{bankID: a.BankID, action: "listing knowledge tags", extra: []any{"items", []any{}}}
		return x.onKnowledgeBank(ctx, s, func(k KnowledgeBanks, bank string) (any, error) {
			return k.ListTags(ctx, x.rc(), bank, a.Q, a.Limit, a.Offset)
		})
	})
}

func searchKnowledgeBankTool(ctx context.Context, x *call, a *catalog.SearchKnowledgeBankArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, action: "searching knowledge bank", extra: []any{"results", []any{}}}
	return x.onKnowledgeBank(ctx, s, func(k KnowledgeBanks, bank string) (any, error) {
		req := knowledge.SearchRequest{Query: &a.Query, MaxTokens: a.MaxTokens, Budget: a.Budget, EnableReranking: a.EnableReranking,
			Filters: kb.Filters{Tags: a.Tags, TagsMatch: tags.Match(a.TagsMatch), DocumentIDs: a.DocumentIDs, MediaTypes: a.MediaTypes}}
		if len(req.Filters.MediaTypes) == 0 {
			req.Filters.MediaTypes = nil
		}
		if a.TagGroups != nil {
			raw := make([]any, len(a.TagGroups))
			for i, g := range a.TagGroups {
				raw[i] = g
			}
			var err error
			if req.Filters.TagGroups, err = tags.ParseGroups(raw); err != nil {
				return nil, &ValidationError{Msg: err.Error()}
			}
		}
		v, err := k.Search(ctx, x.rc(), bank, req)
		if err != nil && knowledge.IsValueError(err) {
			return nil, &ValidationError{Msg: pyerrors.Str(err)}
		}
		return v, err
	})
}

// onKnowledgeBank is run for a knowledge-bank tool.
func (x *call) onKnowledgeBank(ctx context.Context, s spec, body func(k KnowledgeBanks, bank string) (any, error)) (*server.Result, error) {
	return x.run(ctx, s, func(bank string) (any, error) {
		return x.knowledge(func(k KnowledgeBanks) (any, error) { return body(k, bank) })
	})
}

// knowledge makes a knowledge-bank refusal a normal negative answer.
func (x *call) knowledge(work func(k KnowledgeBanks) (any, error)) (any, error) {
	if x.Knowledge == nil {
		return nil, &toolError{"Knowledge banks are disabled on this server"}
	}
	v, err := work(x.Knowledge)
	var refused *knowledge.Error
	var invalid *engine.ErrValidation
	var rejected *ValidationError
	switch {
	case err == nil:
		return v, nil
	case errors.As(err, &rejected):
		return nil, err
	case errors.As(err, &refused):
		return nil, &toolError{refused.Msg}
	case errors.As(err, &invalid):
		return nil, &ValidationError{Msg: err.Error()}
	}
	return nil, errors.New(pyerrors.Str(err))
}

func (x *call) knowledgeResult(v any, err error, action string, extra ...any) (*server.Result, error) {
	if err == nil {
		var text string
		if text, err = TextJSON(v, true); err == nil {
			return x.text(text)
		}
	}
	x.logFailure(spec{action: action}, err)
	return x.fail(err.Error(), extra...)
}
