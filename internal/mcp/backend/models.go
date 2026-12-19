package backend

import (
	"context"
	"math/big"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/tools"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pages"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func iso(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(t.UTC())
}

func (b *Engine) ListMentalModels(ctx context.Context, rc *engine.RequestContext, bankID string, tagList []string, limit, offset int) (*tools.ItemPage, error) {
	n := int64(limit)
	page, err := b.MentalModels.List(ctx, rc, bankID, mentalmodels.ListOptions{Tags: tagList, TagsMatch: string(tags.Any),
		Detail: mentalmodels.DetailMetadata, Limit: &n, Offset: big.NewInt(int64(offset)), WithStaleness: true})
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(page.Items))
	for i := range page.Items {
		items[i] = modelDict(&page.Items[i])
	}
	return &tools.ItemPage{Items: items, Total: int(page.Total)}, nil
}

func modelDict(m *mentalmodels.Model) *pyjson.OrderedMap {
	if m.IsStale != nil {
		m.Dict.Set("is_stale", *m.IsStale)
	}
	return m.Dict
}

func (b *Engine) GetMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID, detail string) (any, error) {
	m, err := b.MentalModels.Get(ctx, rc, bankID, mentalModelID, detail)
	if err != nil || m == nil {
		return nil, opErr(err)
	}
	return modelDict(m), nil
}

func (b *Engine) CreateMentalModel(ctx context.Context, rc *engine.RequestContext, p *tools.MentalModelCreate) (*pyjson.OrderedMap, error) {
	maxTokens := int64(p.MaxTokens)
	row, err := b.MentalModels.Create(ctx, rc, p.BankID, mentalmodels.Create{ID: p.MentalModelID, Name: p.Name,
		SourceQuery: p.SourceQuery, Content: p.Content, Tags: p.Tags, MaxTokens: &maxTokens, Trigger: trigger(p.Trigger)})
	if err != nil {
		return nil, opErr(err)
	}
	return row.Dict(mentalmodels.DetailFull), nil
}

func (b *Engine) UpdateMentalModel(ctx context.Context, rc *engine.RequestContext, p *tools.MentalModelUpdate) (any, error) {
	u := mentalmodels.Update{Name: p.Name, SourceQuery: p.SourceQuery, MaxTokens: int64Ptr(p.MaxTokens), Trigger: trigger(p.Trigger)}
	if p.Tags != nil {
		u.Tags = &p.Tags
	}
	row, err := b.MentalModels.Update(ctx, rc, p.BankID, p.MentalModelID, u)
	if err != nil || row == nil {
		return nil, opErr(err)
	}
	return row.Dict(mentalmodels.DetailFull), nil
}

func (b *Engine) DeleteMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (bool, error) {
	ok, err := b.MentalModels.Delete(ctx, rc, bankID, mentalModelID)
	return ok, opErr(err)
}

func (b *Engine) SubmitAsyncRefreshMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (*pyjson.OrderedMap, error) {
	res, err := submit.RefreshMentalModel(ctx, b.E, rc, bankID, mentalModelID, submit.RefreshOptions{})
	if err != nil {
		return nil, opErr(err)
	}
	return om("operation_id", res.OperationID), nil
}

func (b *Engine) ClearMentalModel(ctx context.Context, rc *engine.RequestContext, bankID, mentalModelID string) (*pyjson.OrderedMap, error) {
	row, err := b.MentalModels.Clear(ctx, rc, bankID, mentalModelID)
	if err != nil || row == nil {
		return nil, opErr(err)
	}
	return row.Dict(mentalmodels.DetailFull), nil
}

func directive(d *directives.Directive) *pyjson.OrderedMap {
	return om("id", d.ID, "bank_id", d.BankID, "name", d.Name, "content", d.Content, "priority", d.Priority,
		"is_active", d.IsActive, "tags", list(d.Tags), "created_at", iso(d.CreatedAt), "updated_at", iso(d.UpdatedAt))
}

func (b *Engine) ListDirectives(ctx context.Context, rc *engine.RequestContext, bankID string, tagList []string, activeOnly bool, limit, offset int) (*tools.ItemPage, error) {
	n := int64(limit)
	page, err := b.Directives.List(ctx, rc, bankID, directives.ListOptions{Tags: tagList, Match: tags.Any, ActiveOnly: activeOnly,
		Limit: &n, Offset: big.NewInt(int64(offset))})
	if err != nil {
		return nil, opErr(err)
	}
	items := make([]any, len(page.Items))
	for i := range page.Items {
		items[i] = directive(&page.Items[i])
	}
	return &tools.ItemPage{Items: items, Total: int(page.Total)}, nil
}

func (b *Engine) CreateDirective(ctx context.Context, rc *engine.RequestContext, p *tools.DirectiveCreate) (any, error) {
	d, err := b.Directives.Create(ctx, rc, p.BankID, directives.Create{Name: p.Name, Content: p.Content,
		Priority: int64(p.Priority), IsActive: p.IsActive, Tags: p.Tags})
	if err != nil {
		return nil, opErr(err)
	}
	return directive(d), nil
}

func (b *Engine) DeleteDirective(ctx context.Context, rc *engine.RequestContext, bankID, directiveID string) (bool, error) {
	ok, err := b.Directives.Delete(ctx, rc, bankID, directiveID)
	return ok, opErr(err)
}

// pageNode is a node as the engine reads it: a joined row also carries its model's fields, null
// or empty on a folder.
func pageNode(r *pages.Row) *pyjson.OrderedMap {
	out := om("id", r.ID, "bank_id", r.BankID, "parent_id", opt(r.ParentID), "kind", r.Kind, "name", opt(r.Name),
		"mental_model_id", opt(r.MentalModelID), "sort_order", opt(r.SortOrder), "managed", opt(r.Managed),
		"created_at", iso(r.CreatedAt), "updated_at", iso(r.UpdatedAt))
	if !r.Joined {
		return out
	}
	out.Set("tags", list(r.MMTags))
	out.Set("source_query", opt(r.MMSourceQuery))
	out.Set("last_refreshed_at", iso(r.MMLastRefreshedAt))
	out.Set("last_refresh_failed_at", iso(r.MMLastRefreshFailedAt))
	out.Set("trigger", nil)
	if r.MMTrigger != nil {
		if v, err := pyjson.LoadsString(*r.MMTrigger); err == nil {
			if m, ok := v.(*pyjson.OrderedMap); ok && m.Len() > 0 {
				out.Set("trigger", m)
			}
		}
	}
	return out
}

func (b *Engine) ListPageNodes(ctx context.Context, rc *engine.RequestContext, bankID string) ([]*pyjson.OrderedMap, error) {
	rows, stale, err := b.Pages.List(ctx, rc, bankID, true, pages.TagFilter{Match: tags.Any})
	if err != nil {
		return nil, opErr(err)
	}
	out := make([]*pyjson.OrderedMap, len(rows))
	for i, r := range rows {
		out[i] = pageNode(r)
		if v, ok := stale[r.ID]; ok {
			out[i].Set("is_stale", v)
		}
	}
	return out, nil
}

// SearchPages is search_pages with the tool's min_scores floors.
func (b *Engine) SearchPages(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int, ms *tools.MinScores) ([]any, error) {
	return searchHits(b.Pages.Search(ctx, rc, bankID, query, int64(limit), pages.TagFilter{Match: tags.Any}, pageFloors(ms)))
}

// SearchMentalModels is SearchPages over every mental model of the bank.
func (b *Engine) SearchMentalModels(ctx context.Context, rc *engine.RequestContext, bankID, query string, limit int, ms *tools.MinScores) ([]any, error) {
	return searchHits(b.Pages.SearchMentalModels(ctx, rc, bankID, query, int64(limit), pages.TagFilter{Match: tags.Any}, pageFloors(ms)))
}

func pageFloors(ms *tools.MinScores) *pages.MinScores {
	if ms == nil {
		return nil
	}
	return &pages.MinScores{Semantic: ms.Semantic, Keyword: ms.Keyword, Reranker: ms.Reranker, Final: ms.Final}
}

func searchHits(hits []pages.Hit, err error) ([]any, error) {
	if err != nil {
		return nil, opErr(err)
	}
	out := make([]any, len(hits))
	for i, h := range hits {
		out[i] = om("id", h.ID, "name", h.Name, "mental_model_id", opt(h.MentalModelID), "source_query", opt(h.SourceQuery),
			"snippet", h.Snippet, "scores", h.Scores.Dump(), "updated_at", iso(h.UpdatedAt))
	}
	return out, nil
}

func (b *Engine) GetPage(ctx context.Context, rc *engine.RequestContext, bankID, pageID string) (*pyjson.OrderedMap, error) {
	r, err := b.Pages.Get(ctx, rc, bankID, pageID)
	if err != nil || r == nil {
		return nil, opErr(err)
	}
	node := pageNode(r)
	node.Set("content", opt(r.MMContent))
	return node, nil
}

func pageRow(r *pages.Row, err error) (*pyjson.OrderedMap, error) {
	if err != nil || r == nil {
		return nil, opErr(err)
	}
	return pageNode(r), nil
}

func (b *Engine) CreatePageFolder(ctx context.Context, rc *engine.RequestContext, bankID, name string, parentID *string) (*pyjson.OrderedMap, error) {
	return pageRow(b.Pages.CreateFolder(ctx, rc, bankID, name, parentID))
}

func (b *Engine) CreatePage(ctx context.Context, rc *engine.RequestContext, p *tools.PageCreate) (*pyjson.OrderedMap, error) {
	return pageRow(b.Pages.CreatePage(ctx, rc, p.BankID, pages.CreatePageInput{Name: p.Name, SourceQuery: p.SourceQuery,
		Content: p.Content, ParentID: p.ParentID, Tags: p.Tags, MaxTokens: int64Ptr(p.MaxTokens), Trigger: trigger(p.Trigger)}))
}

func (b *Engine) UpdatePageNode(ctx context.Context, rc *engine.RequestContext, p *tools.PageNodeUpdate) (*pyjson.OrderedMap, error) {
	in := pages.UpdateInput{Name: p.Name, Move: !p.KeepParent, ParentID: p.ParentID, SourceQuery: p.SourceQuery,
		MaxTokens: int64Ptr(p.MaxTokens), Trigger: trigger(p.Trigger)}
	if p.Tags != nil {
		in.Tags = &p.Tags
	}
	return pageRow(b.Pages.Update(ctx, rc, p.BankID, p.NodeID, in))
}

func (b *Engine) DeletePageNode(ctx context.Context, rc *engine.RequestContext, bankID, nodeID string) (bool, error) {
	ok, err := b.Pages.Delete(ctx, rc, bankID, nodeID)
	return ok, opErr(err)
}
