package handlers

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// knowledgeTools answers the MCP knowledge tools with the bodies of the HTTP routes.
type knowledgeTools struct{ *knowledge.Service }

func (s *Server) knowledgeTools() tools.KnowledgeBanks {
	if s.knowledge == nil || !s.d.Config.Static.EnableKB {
		return nil
	}
	return knowledgeTools{s.knowledge}
}

func dumped(v apiresp.Appender) (*pyjson.OrderedMap, error) {
	raw, err := v.AppendJSON(nil)
	if err != nil {
		return nil, err
	}
	x, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	m, _ := x.(*pyjson.OrderedMap)
	return m, nil
}

func dumpedBank(info *knowledge.BankInfo, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return dumped(knowledgeBank(info))
}

func (k knowledgeTools) ListBanks(ctx context.Context, rc *engine.RequestContext, query *string, limit, offset int) (any, error) {
	page, err := k.Service.ListBanks(ctx, rc, limit, offset, query)
	if err != nil {
		return nil, err
	}
	return dumped(knowledgeBankList(page, limit, offset))
}

func (k knowledgeTools) CreateBank(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error) {
	return dumpedBank(k.Service.CreateBank(ctx, rc, bankID))
}

func (k knowledgeTools) GetBank(ctx context.Context, rc *engine.RequestContext, bankID string) (any, error) {
	return dumpedBank(k.Service.GetBank(ctx, rc, bankID))
}

func (k knowledgeTools) Search(ctx context.Context, rc *engine.RequestContext, bankID string, req knowledge.SearchRequest) (any, error) {
	items, err := k.Service.Search(ctx, rc, bankID, req, nil)
	if err != nil {
		return nil, err
	}
	results := make([]any, len(items))
	for i, item := range items {
		if results[i], err = dumped(searchResult(bankID, item)); err != nil {
			return nil, err
		}
	}
	out := pyjson.NewOrderedMap()
	out.Set("results", results)
	return out, nil
}

func (k knowledgeTools) Ingest(ctx context.Context, rc *engine.RequestContext, bankID string, item *knowledge.Item) (any, error) {
	res, err := k.Service.Ingest(ctx, rc, bankID, []*knowledge.Item{item}, true)
	if err != nil {
		return nil, err
	}
	all, err := dumped(ingestResponse(res))
	if err != nil {
		return nil, err
	}
	out := pyjson.NewOrderedMap()
	for _, key := range []string{"document_ids", "unchanged_document_ids"} {
		v, _ := all.Get(key)
		out.Set(key, v)
	}
	return out, nil
}

func (k knowledgeTools) ListDocuments(ctx context.Context, rc *engine.RequestContext, bankID string, f kb.DocumentFilter) (any, error) {
	page, err := k.Service.ListDocuments(ctx, rc, bankID, f)
	if err != nil {
		return nil, err
	}
	return dumped(knowledgeDocumentList(bankID, &page))
}

func (k knowledgeTools) GetDocument(ctx context.Context, rc *engine.RequestContext, bankID, documentID string) (any, error) {
	d, passages, err := k.Service.GetDocument(ctx, rc, bankID, documentID)
	if err != nil {
		return nil, err
	}
	return dumped(knowledgeDocumentDetail(bankID, &d, passages))
}

func (k knowledgeTools) ListTags(ctx context.Context, rc *engine.RequestContext, bankID string, pattern *string, limit, offset int) (any, error) {
	page, err := k.Service.ListTags(ctx, rc, bankID, pattern, limit, offset)
	if err != nil {
		return nil, err
	}
	return dumped(knowledgeTagList(&page, limit, offset))
}
