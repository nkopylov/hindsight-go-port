package tools

import (
	"context"
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pages/markdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// PageRootParent is the update_page_node parent_id that moves a node to the root.
const PageRootParent = "root"

func init() {
	register("get_page_tree", getPageTreeTool)
	register("search_pages", searchPagesTool)
	register("search_mental_models", searchMentalModelsTool)
	register("get_page", getPageTool)
	register("create_page_folder", createPageFolderTool)
	register("create_page", createPageTool)
	register("update_page_node", updatePageNodeTool)
	register("delete_page_node", deletePageNodeTool)
}

func field(m *pyjson.OrderedMap, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

// PageNodeJSON is the agent-facing projection of a page node: pages carry their model's
// metadata, folders an empty children list.
func PageNodeJSON(node *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	out := pyjson.NewOrderedMap()
	for _, k := range []string{"id", "kind", "name"} {
		v, err := item(node, k)
		if err != nil {
			return nil, err
		}
		out.Set(k, v)
	}
	out.Set("parent_id", field(node, "parent_id"))
	out.Set("managed", truthy(field(node, "managed")))
	if field(node, "kind") == "page" {
		out.Set("mental_model_id", field(node, "mental_model_id"))
		out.Set("description", field(node, "source_query"))
		out.Set("tags", listCopy(field(node, "tags")))
		out.Set("timestamp", field(node, "last_refreshed_at"))
		if t := field(node, "trigger"); t != nil {
			out.Set("trigger", t)
		}
		if s := field(node, "is_stale"); s != nil {
			out.Set("is_stale", s)
		}
	} else {
		out.Set("timestamp", field(node, "updated_at"))
		out.Set("children", []any{})
	}
	return out, nil
}

// listCopy is list(v or []).
func listCopy(v any) []any {
	switch x := v.(type) {
	case []any:
		return append([]any{}, x...)
	case []string:
		return strList(x)
	}
	return []any{}
}

// PageTreeJSON nests the flat nodes into roots in engine order; a node whose parent is not in
// the list becomes a root.
func PageTreeJSON(nodes []*pyjson.OrderedMap) ([]any, error) {
	projected := map[any]*pyjson.OrderedMap{}
	for _, n := range nodes {
		p, err := PageNodeJSON(n)
		if err != nil {
			return nil, err
		}
		id, _ := n.Get("id")
		projected[id] = p
	}
	roots := []any{}
	for _, n := range nodes {
		id, _ := n.Get("id")
		parent := field(n, "parent_id")
		if pp, ok := projected[parent]; truthy(parent) && ok {
			children, _ := pp.Get("children")
			list, _ := children.([]any)
			if children == nil {
				list = []any{}
			}
			pp.Set("children", append(list, projected[id]))
		} else {
			roots = append(roots, projected[id])
		}
	}
	return roots, nil
}

func getPageTreeTool(ctx context.Context, x *call, a *catalog.GetPageTreeArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting pages tree"}, func(bank string) (any, error) {
		nodes, err := x.Engine.ListPageNodes(ctx, x.rc(), bank)
		if err != nil {
			return nil, err
		}
		roots, err := PageTreeJSON(nodes)
		if err != nil {
			return nil, err
		}
		return om("roots", roots), nil
	})
}

func searchPagesTool(ctx context.Context, x *call, a *catalog.SearchPagesArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "searching pages"}, func(bank string) (any, error) {
		return searchResults(a.MinScores, func(ms *MinScores) ([]any, error) {
			return x.Engine.SearchPages(ctx, x.rc(), bank, a.Query, max(1, min(a.Limit, 50)), ms)
		})
	})
}

func searchMentalModelsTool(ctx context.Context, x *call, a *catalog.SearchMentalModelsArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "searching mental models"}, func(bank string) (any, error) {
		return searchResults(a.MinScores, func(ms *MinScores) ([]any, error) {
			return x.Engine.SearchMentalModels(ctx, x.rc(), bank, a.Query, max(1, min(a.Limit, 50)), ms)
		})
	})
}

// searchResults is {"results", "total"} of a page or mental-model search with its min_scores.
func searchResults(in *pyjson.OrderedMap, search func(*MinScores) ([]any, error)) (any, error) {
	ms, err := minScores(in)
	if err != nil {
		return nil, err
	}
	results, err := search(ms)
	if err != nil {
		return nil, err
	}
	if results == nil {
		results = []any{}
	}
	return om("results", results, "total", len(results)), nil
}

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func strSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func orValue(a, b any) any {
	if truthy(a) {
		return a
	}
	return b
}

func getPageTool(ctx context.Context, x *call, a *catalog.GetPageArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting page"}, func(bank string) (any, error) {
		node, err := x.Engine.GetPage(ctx, x.rc(), bank, a.PageID)
		if err != nil {
			return nil, err
		}
		if node == nil {
			return om("error", fmt.Sprintf("Page '%s' not found in bank '%s'", a.PageID, bank)), nil
		}
		tags := strSlice(field(node, "tags"))
		page := markdown.Type(tags)
		id, err := item(node, "id")
		if err != nil {
			return nil, err
		}
		name, err := item(node, "name")
		if err != nil {
			return nil, err
		}
		doc := markdown.RenderDocument(markdown.MentalModel{ID: strPtr(id), Name: strPtr(field(node, "name")),
			SourceQuery: strPtr(field(node, "source_query")), Tags: tags, Content: strPtr(field(node, "content")),
			LastRefreshedAt: strPtr(field(node, "last_refreshed_at")), CreatedAt: strPtr(field(node, "created_at"))}, true)
		return om("id", id, "name", name, "type", page.Type, "description", field(node, "source_query"),
			"tags", strList(page.DisplayTags), "timestamp", orValue(field(node, "last_refreshed_at"), field(node, "created_at")),
			"markdown", doc), nil
	})
}

func createPageFolderTool(ctx context.Context, x *call, a *catalog.CreatePageFolderArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, action: "creating knowledge folder", policy: expected}
	return x.run(ctx, s, func(bank string) (any, error) {
		node, err := x.Engine.CreatePageFolder(ctx, x.rc(), bank, a.Name, a.ParentID)
		if err != nil {
			return nil, err
		}
		return PageNodeJSON(node)
	})
}

func createPageTool(ctx context.Context, x *call, a *catalog.CreatePageArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "creating page", policy: expected}, func(bank string) (any, error) {
		var tags []string
		if len(a.Tags) > 0 {
			tags = a.Tags
		}
		trigger, err := TriggerPatch(a.Trigger, nil, a.RefreshAfterConsolidation)
		if err != nil {
			return nil, err
		}
		node, err := x.Engine.CreatePage(ctx, x.rc(), &PageCreate{BankID: bank, Name: a.Name, SourceQuery: a.SourceQuery,
			ParentID: a.ParentID, Tags: tags, MaxTokens: a.MaxTokens, Trigger: trigger})
		if err != nil {
			return nil, err
		}
		if node == nil {
			return om("error", fmt.Sprintf("A page named '%s' already exists in this folder", a.Name)), nil
		}
		mmID, err := item(node, "mental_model_id")
		if err != nil {
			return nil, err
		}
		res, err := x.Engine.SubmitAsyncRefreshMentalModel(ctx, x.rc(), bank, fmt.Sprint(mmID))
		if err != nil {
			return nil, err
		}
		pageID, err := item(node, "id")
		if err != nil {
			return nil, err
		}
		opID, err := item(res, "operation_id")
		if err != nil {
			return nil, err
		}
		return om("page_id", pageID, "mental_model_id", mmID, "operation_id", opID, "status", "created",
			"message", fmt.Sprintf("Page '%s' created. Content is being generated asynchronously.", a.Name)), nil
	})
}

func updatePageNodeTool(ctx context.Context, x *call, a *catalog.UpdatePageNodeArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, action: "updating page node", policy: expected}
	return x.run(ctx, s, func(bank string) (any, error) {
		trigger, err := TriggerPatch(a.Trigger, nil, a.RefreshAfterConsolidation)
		if err != nil {
			return nil, err
		}
		pageUpdate := a.SourceQuery != nil || a.Tags != nil || a.MaxTokens != nil || trigger != nil
		if a.Name == nil && a.ParentID == nil && !pageUpdate {
			return om("error", "Provide name, parent_id, source_query, tags, max_tokens, "+
				"trigger, and/or refresh_after_consolidation to update"), nil
		}
		u := &PageNodeUpdate{BankID: bank, NodeID: a.NodeID, Name: a.Name, SourceQuery: a.SourceQuery, Tags: a.Tags,
			MaxTokens: a.MaxTokens, Trigger: trigger}
		switch {
		case a.ParentID == nil:
			u.KeepParent = true
		case *a.ParentID != PageRootParent:
			u.ParentID = a.ParentID
		}
		updated, err := x.Engine.UpdatePageNode(ctx, x.rc(), u)
		if err != nil {
			return nil, err
		}
		if updated == nil {
			return om("error", fmt.Sprintf("Page node '%s' not found in bank '%s'", a.NodeID, bank)), nil
		}
		if mmID := field(updated, "mental_model_id"); a.SourceQuery != nil && truthy(mmID) {
			if _, err := x.Engine.SubmitAsyncRefreshMentalModel(ctx, x.rc(), bank, fmt.Sprint(mmID)); err != nil {
				return nil, err
			}
		}
		return PageNodeJSON(updated)
	})
}

func deletePageNodeTool(ctx context.Context, x *call, a *catalog.DeletePageNodeArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "deleting page node"}, func(bank string) (any, error) {
		deleted, err := x.Engine.DeletePageNode(ctx, x.rc(), bank, a.NodeID)
		if err != nil {
			return nil, err
		}
		if !deleted {
			return om("error", fmt.Sprintf("Page node '%s' not found in bank '%s'", a.NodeID, bank)), nil
		}
		return om("status", "deleted", "node_id", a.NodeID), nil
	})
}
