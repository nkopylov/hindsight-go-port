package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pages"
	"github.com/nkopylov/hindsight-go-port/internal/pages/markdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() { registrars = append(registrars, (*Server).registerPages) }

type pageRoutes struct {
	s     *Server
	pages *pages.Service
}

func (s *Server) registerPages() error {
	if s.banks == nil {
		return nil
	}
	embed := func(ctx context.Context, texts []string) ([][]float64, error) {
		emb, err := s.embeddings()
		if err != nil {
			return nil, err
		}
		return emb.Embed(ctx, texts, embeddings.Document)
	}
	embedQuery := func(ctx context.Context, text string) ([]float64, error) {
		emb, err := s.embeddings()
		if err != nil {
			return nil, err
		}
		vecs, err := emb.Embed(ctx, []string{text}, embeddings.Query)
		if err != nil || len(vecs) == 0 {
			return nil, err
		}
		return vecs[0], nil
	}
	mm := mentalmodels.New(s.d.Engine, s.banks, embed)
	p := pageRoutes{s: s, pages: pages.New(s.d.Engine, s.banks, mm, embedQuery)}
	for _, prefix := range []string{"/v1/default/banks/{bank_id}/pages", "/v1/default/banks/{bank_id}/knowledge-base"} {
		pagesPath := prefix
		if prefix != "/v1/default/banks/{bank_id}/pages" {
			pagesPath = prefix + "/pages"
		}
		for _, r := range []struct {
			method, path string
			h            func(http.ResponseWriter, *http.Request, *binding.Bound)
		}{
			{http.MethodGet, prefix + "/tree", p.tree},
			{http.MethodPost, prefix + "/folders", p.createFolder},
			{http.MethodPost, pagesPath, p.createPage},
			{http.MethodGet, prefix + "/export", p.export},
			{http.MethodGet, prefix + "/search", p.search},
			{http.MethodGet, pagesPath + "/{page_id}", p.get},
			{http.MethodPatch, prefix + "/nodes/{node_id}", p.update},
			{http.MethodDelete, prefix + "/nodes/{node_id}", p.delete},
		} {
			if err := s.handleWith(r.method, r.path, RefuseBadPageQuery, r.h); err != nil {
				return err
			}
		}
	}
	return s.handleWith(http.MethodGet, "/v1/default/banks/{bank_id}/mental-models/search", RefuseBadPageQuery, p.searchMentalModels)
}

func writeRawStatus(w http.ResponseWriter, status int, v any) {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.WriteBody(w, status, "application/json", []byte(s))
}

// writePageError is WriteError with a Postgres error printed with its DETAIL and HINT lines.
func writePageError(w http.ResponseWriter, err error, where string) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		err = &asyncpgError{pg: pg}
	}
	WriteError(w, err, where)
}

// writeCaughtError is writePageError for a route that catches no ValueError: it answers 500.
func writeCaughtError(w http.ResponseWriter, err error, where string) {
	var ve *engine.ErrValue
	if errors.As(err, &ve) {
		errmap.Write(w, errmap.Internal(err, where))
		return
	}
	writePageError(w, err, where)
}

func pageISO(t *time.Time) any {
	if t == nil {
		return nil
	}
	return pyfmt.Isoformat(t.UTC())
}

func strPtrAny(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := pyfmt.Isoformat(t.UTC())
	return &s
}

func pageTags(r *pages.Row) []any {
	out := make([]any, len(r.MMTags))
	for i, t := range r.MMTags {
		out[i] = t
	}
	return out
}

// pageNodeTrigger is the stored trigger as a node carries it: nil when absent or empty.
func pageNodeTrigger(r *pages.Row) (any, error) {
	if r.MMTrigger == nil {
		return nil, nil
	}
	v, err := pyjson.LoadsString(*r.MMTrigger)
	if err != nil {
		return nil, nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok || m.Len() == 0 {
		return nil, nil
	}
	return triggerResponse(m)
}

// pageNode is a node as PageNode serializes it, children set by the caller.
func pageNode(r *pages.Row, stale map[string]bool) (*pyjson.OrderedMap, error) {
	isPage := r.Kind == "page" && r.Joined
	out := pyjson.NewOrderedMap()
	out.Set("id", r.ID)
	out.Set("kind", r.Kind)
	out.Set("name", strPtrAny(r.Name))
	out.Set("parent_id", strPtrAny(r.ParentID))
	out.Set("mental_model_id", strPtrAny(r.MentalModelID))
	out.Set("managed", r.Managed != nil && *r.Managed)
	if isPage {
		out.Set("description", strPtrAny(r.MMSourceQuery))
		out.Set("tags", pageTags(r))
		out.Set("timestamp", pageISO(r.MMLastRefreshedAt))
		if v, ok := stale[r.ID]; ok {
			out.Set("is_stale", v)
		} else {
			out.Set("is_stale", nil)
		}
		out.Set("last_refresh_failed_at", pageISO(r.MMLastRefreshFailedAt))
		trig, err := pageNodeTrigger(r)
		if err != nil {
			return nil, err
		}
		out.Set("trigger", trig)
	} else {
		out.Set("description", nil)
		out.Set("tags", []any{})
		if r.Kind == "page" {
			out.Set("timestamp", nil)
		} else {
			out.Set("timestamp", pageISO(r.UpdatedAt))
		}
		out.Set("is_stale", nil)
		out.Set("last_refresh_failed_at", nil)
		out.Set("trigger", nil)
	}
	out.Set("children", []any{})
	return out, nil
}

const (
	pageTagFilter = "hindsight_api.api.http._page_tag_filter"
	pageMinScores = "hindsight_api.api.http._page_min_scores"
)

// RefuseBadPageQuery answers an invalid tag_groups or min_scores before the route's own parameters
// are checked.
func RefuseBadPageQuery(call string, values map[string]any) error {
	switch call {
	case pageTagFilter:
		_, err := TagGroupsQuery(values["tag_groups"], nil)
		return err
	case pageMinScores:
		_, err := pageMinScoresQuery(values["min_scores"])
		return err
	}
	return nil
}

// pageMinScoresQuery is MinScores.model_validate_json of the min_scores query parameter; absent or
// blank is no floor.
func pageMinScoresQuery(raw any) (*pages.MinScores, error) {
	s, ok := raw.(string)
	if !ok || pyfmt.Strip(s) == "" {
		return nil, nil
	}
	if msg := pyjson.JiterError(s); msg != "" {
		c := pyjson.NewOrderedMap()
		c.Set("error", msg)
		return nil, errmap.New(http.StatusBadRequest, "Invalid min_scores: "+jsonErrorsRepr([]binding.ErrorDetail{
			{Type: "json_invalid", Loc: []any{}, Msg: "Invalid JSON: " + msg, Input: s, Ctx: c}}))
	}
	v, err := pyjson.LoadsString(s)
	if err != nil {
		return nil, err
	}
	out, err := binding.BodyField("/v1/default/banks/{bank_id}/memories/recall", "min_scores", v)
	var ve *binding.ValidationError
	if errors.As(err, &ve) {
		return nil, errmap.New(http.StatusBadRequest, "Invalid min_scores: "+jsonErrorsRepr(ve.Errors))
	}
	if err != nil {
		return nil, err
	}
	m, ok := out.(*binding.Model)
	if !ok {
		return nil, fmt.Errorf("min_scores: validated to %T", out)
	}
	return &pages.MinScores{Semantic: modelFloat(m, "semantic"), Keyword: modelFloat(m, "keyword"),
		Reranker: modelFloat(m, "reranker"), Final: modelFloat(m, "final")}, nil
}

func modelFloat(m *binding.Model, k string) *float64 {
	v, _ := m.Fields.Get(k)
	switch x := v.(type) {
	case float64:
		return &x
	case int64:
		f := float64(x)
		return &f
	}
	return nil
}

// jsonErrorsRepr is repr(ValidationError.errors(include_url=False)) of a model_validate_json.
func jsonErrorsRepr(errs []binding.ErrorDetail) string {
	parts := make([]string, len(errs))
	for i, e := range errs {
		loc := make([]string, len(e.Loc))
		for j, l := range e.Loc {
			loc[j] = pyval.Repr(l)
		}
		tuple := "(" + strings.Join(loc, ", ") + ")"
		if len(loc) == 1 {
			tuple = "(" + loc[0] + ",)"
		}
		msg := e.Msg
		if e.Type == "model_type" {
			msg = "Input should be an object"
		}
		d := "{'type': " + pyval.Repr(e.Type) + ", 'loc': " + tuple + ", 'msg': " + pyval.Repr(msg) +
			", 'input': " + pyval.Repr(e.Input)
		if e.Ctx != nil {
			d += ", 'ctx': " + pyval.Repr(e.Ctx)
		}
		parts[i] = d + "}"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// pageFilter is the tag filter of the page tree and search; tags and tag_groups may be combined.
func pageFilter(b *binding.Bound) (pages.TagFilter, error) {
	v := b.Deps[pageTagFilter]
	f := pages.TagFilter{Tags: stringList(v["tags"]), Match: tags.Any}
	if m, ok := v["tags_match"].(string); ok {
		f.Match = tags.Match(m)
	}
	var err error
	f.Groups, err = TagGroupsQuery(v["tag_groups"], nil)
	return f, err
}

func (p pageRoutes) tree(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/pages/tree"
	f, err := pageFilter(b)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	rows, stale, err := p.pages.List(r.Context(), RequestContext(r), bankID, b.Values["detail"] != "basic", f)
	if err != nil {
		writeCaughtError(w, err, where)
		return
	}
	models := make(map[string]*pyjson.OrderedMap, len(rows))
	children := make(map[string][]string, len(rows))
	for _, row := range rows {
		m, err := pageNode(row, stale)
		if err != nil {
			writeCaughtError(w, err, where)
			return
		}
		models[row.ID] = m
	}
	var roots []string
	for _, row := range rows {
		if row.ParentID != nil && *row.ParentID != "" && models[*row.ParentID] != nil {
			children[*row.ParentID] = append(children[*row.ParentID], row.ID)
		} else {
			roots = append(roots, row.ID)
		}
	}
	var build func(id string) *pyjson.OrderedMap
	build = func(id string) *pyjson.OrderedMap {
		m := models[id]
		kids := []any{}
		for _, c := range children[id] {
			kids = append(kids, build(c))
		}
		m.Set("children", kids)
		return m
	}
	list := []any{}
	for _, id := range roots {
		list = append(list, build(id))
	}
	out := pyjson.NewOrderedMap()
	out.Set("roots", list)
	writeRaw(w, out)
}

func (p pageRoutes) createFolder(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "POST /v1/default/banks/" + bankID + "/pages/folders"
	body, _ := b.Model("body")
	var parent *string
	if v, _ := mmField(body, "parent_id"); v != nil {
		s, _ := v.(string)
		parent = &s
	}
	row, err := p.pages.CreateFolder(r.Context(), RequestContext(r), bankID, fieldString(body, "name"), parent)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	node, err := pageNode(row, nil)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	writeRawStatus(w, http.StatusCreated, node)
}

func (p pageRoutes) createPage(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "POST /v1/default/banks/" + bankID + "/pages"
	body, _ := b.Model("body")
	in := pages.CreatePageInput{Name: fieldString(body, "name"), SourceQuery: fieldString(body, "source_query")}
	if v, _ := mmField(body, "parent_id"); v != nil {
		s, _ := v.(string)
		in.ParentID = &s
	}
	if v, _ := mmField(body, "tags"); v != nil {
		if l := stringList(v); len(l) > 0 {
			in.Tags = l
		}
	}
	if v, _ := mmField(body, "max_tokens"); v != nil {
		n := intArg(v, 0).Int64()
		in.MaxTokens = &n
	}
	if v, _ := mmField(body, "trigger"); v != nil {
		if tm, ok := v.(*binding.Model); ok {
			in.Trigger = tm.SetFields()
		}
	}
	ctx, rc := r.Context(), RequestContext(r)
	row, err := p.pages.CreatePage(ctx, rc, bankID, in)
	if err == nil && row == nil {
		err = errmap.New(http.StatusConflict, fmt.Sprintf("A page named '%s' already exists in this folder", in.Name))
	}
	if err != nil {
		writePageError(w, err, where)
		return
	}
	mmID := ""
	if row.MentalModelID != nil {
		mmID = *row.MentalModelID
	}
	res, err := submit.RefreshMentalModel(ctx, p.s.d.Engine, rc, bankID, mmID, submit.RefreshOptions{})
	if err != nil {
		writePageError(w, err, where)
		return
	}
	out := pyjson.NewOrderedMap()
	out.Set("page_id", row.ID)
	out.Set("mental_model_id", mmID)
	out.Set("operation_id", res.OperationID)
	writeRawStatus(w, http.StatusCreated, out)
}

// pageMarkdown is the page node as the markdown renderers read it.
func pageMarkdown(r *pages.Row) markdown.MentalModel {
	tagList := r.MMTags
	if tagList == nil {
		tagList = []string{}
	}
	id := r.ID
	return markdown.MentalModel{ID: &id, Name: r.Name, SourceQuery: r.MMSourceQuery, Tags: tagList, Content: r.MMContent,
		LastRefreshedAt: isoPtr(r.MMLastRefreshedAt), CreatedAt: isoPtr(r.CreatedAt)}
}

func (p pageRoutes) export(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/pages/export"
	nodes, exported, err := p.pages.Export(r.Context(), RequestContext(r), bankID)
	if err != nil {
		writeCaughtError(w, err, where)
		return
	}
	index := make([]markdown.Node, len(nodes))
	for i, n := range nodes {
		node := markdown.Node{ID: n.ID, Kind: n.Kind, ParentID: n.ParentID, SourceQuery: n.MMSourceQuery}
		if n.Name != nil {
			node.Name = *n.Name
		}
		if n.SortOrder != nil {
			so := int64(*n.SortOrder)
			node.SortOrder = &so
		}
		index[i] = node
	}
	file := func(path, content string) *pyjson.OrderedMap {
		f := pyjson.NewOrderedMap()
		f.Set("path", path)
		f.Set("content", content)
		return f
	}
	files := []any{file(markdown.IndexFilename, markdown.RenderIndex(index))}
	for _, ep := range exported {
		mm := pageMarkdown(ep.Page)
		files = append(files, file(markdown.PageFilename(ep.Page.ID), markdown.RenderDocument(mm, false)))
		if len(ep.History) > 0 {
			history := make([]markdown.HistoryEntry, len(ep.History))
			for i, h := range ep.History {
				var e markdown.HistoryEntry
				if v, _ := h.Get("previous_content"); v != nil {
					if s, ok := v.(string); ok {
						e.PreviousContent = &s
					}
				}
				if v, _ := h.Get("changed_at"); v != nil {
					if s, ok := v.(string); ok {
						e.ChangedAt = &s
					}
				}
				history[i] = e
			}
			files = append(files, file(markdown.LogFilename(ep.Page.ID), markdown.RenderLog(mm, history)))
		}
	}
	out := pyjson.NewOrderedMap()
	out.Set("files", files)
	writeRaw(w, out)
}

func (p pageRoutes) search(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/pages/search"
	f, err := pageFilter(b)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	q, _ := b.Values["q"].(string)
	limit := intArg(b.Values["limit"], 10)
	if !limit.IsInt64() {
		limit.SetInt64(50)
	}
	ms, err := pageMinScoresQuery(b.Deps[pageMinScores]["min_scores"])
	if err != nil {
		writePageError(w, err, where)
		return
	}
	hits, err := p.pages.Search(r.Context(), RequestContext(r), bankID, q, limit.Int64(), f, ms)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("[SEARCH_PAGES CANCELLED] bank=" + bankID + " reason=client disconnected")
			errmap.Write(w, errmap.New(499, "client disconnected"))
			return
		}
		writeCaughtError(w, err, where)
		return
	}
	results := make([]any, len(hits))
	for i, h := range hits {
		m := pyjson.NewOrderedMap()
		m.Set("id", h.ID)
		m.Set("name", h.Name)
		m.Set("mental_model_id", strPtrAny(h.MentalModelID))
		m.Set("source_query", strPtrAny(h.SourceQuery))
		m.Set("snippet", h.Snippet)
		m.Set("scores", h.Scores.Dump())
		m.Set("updated_at", pageISO(h.UpdatedAt))
		results[i] = m
	}
	out := pyjson.NewOrderedMap()
	out.Set("results", results)
	out.Set("total", int64(len(results)))
	writeRaw(w, out)
}

func (p pageRoutes) searchMentalModels(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/mental-models/search"
	f, err := pageFilter(b)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	q, _ := b.Values["q"].(string)
	limit := intArg(b.Values["limit"], 10)
	if !limit.IsInt64() {
		limit.SetInt64(50)
	}
	ms, err := pageMinScoresQuery(b.Deps[pageMinScores]["min_scores"])
	if err != nil {
		writePageError(w, err, where)
		return
	}
	hits, err := p.pages.SearchMentalModels(r.Context(), RequestContext(r), bankID, q, limit.Int64(), f, ms)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("[SEARCH_MENTAL_MODELS CANCELLED] bank=" + bankID + " reason=client disconnected")
			errmap.Write(w, errmap.New(499, "client disconnected"))
			return
		}
		writeCaughtError(w, err, where)
		return
	}
	results := make([]any, len(hits))
	for i, h := range hits {
		m := pyjson.NewOrderedMap()
		m.Set("id", h.ID)
		m.Set("name", h.Name)
		m.Set("source_query", strPtrAny(h.SourceQuery))
		m.Set("snippet", h.Snippet)
		m.Set("scores", h.Scores.Dump())
		m.Set("updated_at", pageISO(h.UpdatedAt))
		results[i] = m
	}
	out := pyjson.NewOrderedMap()
	out.Set("results", results)
	out.Set("total", int64(len(results)))
	writeRaw(w, out)
}

func (p pageRoutes) get(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	pageID, _ := b.Values["page_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/pages/" + pageID
	row, err := p.pages.Get(r.Context(), RequestContext(r), bankID, pageID)
	if err == nil && row == nil {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Page '%s' not found", pageID))
	}
	if err != nil {
		writeCaughtError(w, err, where)
		return
	}
	mm := pageMarkdown(row)
	pt := markdown.Type(mm.Tags)
	display := make([]any, len(pt.DisplayTags))
	for i, t := range pt.DisplayTags {
		display[i] = t
	}
	ts := strPtrAny(mm.LastRefreshedAt)
	if mm.LastRefreshedAt == nil || *mm.LastRefreshedAt == "" {
		ts = strPtrAny(mm.CreatedAt)
	}
	out := pyjson.NewOrderedMap()
	out.Set("id", row.ID)
	out.Set("name", strPtrAny(row.Name))
	out.Set("type", pt.Type)
	out.Set("description", strPtrAny(row.MMSourceQuery))
	out.Set("tags", display)
	out.Set("timestamp", ts)
	out.Set("body", strPtrAny(row.MMContent))
	out.Set("markdown", markdown.RenderDocument(mm, true))
	writeRaw(w, out)
}

func (p pageRoutes) update(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	nodeID, _ := b.Values["node_id"].(string)
	where := "PATCH /v1/default/banks/" + bankID + "/pages/nodes/" + nodeID
	body, _ := b.Model("body")
	var in pages.UpdateInput
	if v, _ := mmField(body, "name"); v != nil {
		s, _ := v.(string)
		in.Name = &s
	}
	if body != nil && slices.Contains(body.Set, "parent_id") {
		in.Move = true
		if v, _ := mmField(body, "parent_id"); v != nil {
			s, _ := v.(string)
			in.ParentID = &s
		}
	}
	if v, _ := mmField(body, "source_query"); v != nil {
		s, _ := v.(string)
		in.SourceQuery = &s
	}
	if v, _ := mmField(body, "tags"); v != nil {
		l := stringList(v)
		in.Tags = &l
	}
	if v, _ := mmField(body, "max_tokens"); v != nil {
		n := intArg(v, 0).Int64()
		in.MaxTokens = &n
	}
	if v, _ := mmField(body, "trigger"); v != nil {
		if tm, ok := v.(*binding.Model); ok {
			in.Trigger = tm.SetFields()
		}
	}
	ctx, rc := r.Context(), RequestContext(r)
	row, err := p.pages.Update(ctx, rc, bankID, nodeID, in)
	if err == nil && row == nil {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Page node '%s' not found", nodeID))
	}
	if err == nil && in.SourceQuery != nil && row.MentalModelID != nil && *row.MentalModelID != "" {
		_, err = submit.RefreshMentalModel(ctx, p.s.d.Engine, rc, bankID, *row.MentalModelID, submit.RefreshOptions{})
	}
	if err != nil {
		writePageError(w, err, where)
		return
	}
	node, err := pageNode(row, nil)
	if err != nil {
		writePageError(w, err, where)
		return
	}
	writeRaw(w, node)
}

func (p pageRoutes) delete(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	nodeID, _ := b.Values["node_id"].(string)
	where := "DELETE /v1/default/banks/" + bankID + "/pages/nodes/" + nodeID
	ok, err := p.pages.Delete(r.Context(), RequestContext(r), bankID, nodeID)
	if err == nil && !ok {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Page node '%s' not found", nodeID))
	}
	if err != nil {
		writeCaughtError(w, err, where)
		return
	}
	out := pyjson.NewOrderedMap()
	out.Set("status", "deleted")
	writeRaw(w, out)
}
