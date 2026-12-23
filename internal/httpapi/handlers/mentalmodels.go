package handlers

import (
	"context"
	"fmt"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func init() { registrars = append(registrars, (*Server).registerMentalModels) }

type mmRoutes struct {
	s  *Server
	mm *mentalmodels.Service
}

func (s *Server) registerMentalModels() error {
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
	m := mmRoutes{s: s, mm: mentalmodels.New(s.d.Engine, s.banks, embed)}
	const base = "/v1/default/banks/{bank_id}/mental-models"
	for _, r := range []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, base, m.list},
		{http.MethodGet, base + "/{mental_model_id}", m.get},
		{http.MethodGet, base + "/{mental_model_id}/history", m.history},
		{http.MethodPost, base, m.create},
		{http.MethodPost, base + "/{mental_model_id}/clear", m.clear},
		{http.MethodPatch, base + "/{mental_model_id}", m.update},
		{http.MethodDelete, base + "/{mental_model_id}", m.delete},
	} {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func mmNotFound(id string) error {
	return errmap.New(http.StatusNotFound, fmt.Sprintf("Mental model '%s' not found", id))
}

// triggerResponse is a stored trigger read back through the response model, which coerces and
// refuses what the request model does. A refusal is the server's fault, not a 422.
func triggerResponse(v any) (*pyjson.OrderedMap, error) {
	out, err := binding.BodyField("/v1/default/banks/{bank_id}/mental-models", "trigger", v)
	if err != nil {
		return nil, fmt.Errorf("stored trigger: %s", err)
	}
	return out.(*binding.Model).Dump(), nil
}

// attach replaces the attachment ids in a refresh's stored evidence with the attachments themselves.
func (m mmRoutes) attach(ctx context.Context, rc *engine.RequestContext, bankID string, rr any) error {
	get := func(v any, key string) any {
		if o, ok := v.(*pyjson.OrderedMap); ok {
			v, _ := o.Get(key)
			return v
		}
		return nil
	}
	groups := get(rr, "based_on")
	var all []*pyjson.OrderedMap
	for _, ft := range []string{"world", "experience", "observation"} {
		facts, _ := get(groups, ft).([]any)
		for i, f := range facts {
			if fm, ok := f.(*pyjson.OrderedMap); ok {
				fm = withoutKey(fm, "attachment_ids")
				facts[i] = fm
				all = append(all, fm)
			}
		}
	}
	return m.s.attachToMemories(ctx, rc, bankID, all)
}

func withoutKey(m *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if k != key {
			out.Set(k, v)
		}
	}
	return out
}

var mmResponseKeys = []string{"id", "bank_id", "name", "source_query", "content", "tags", "max_tokens", "trigger",
	"last_refreshed_at", "last_memory_seen_at", "last_refresh_failed_at", "last_full_refreshed_at", "created_at",
	"is_page", "is_knowledge_page", "reflect_response", "is_stale"}

// mmResponse is a model dict as the response model serializes it.
func mmResponse(m *mentalmodels.Model) (*pyjson.OrderedMap, error) {
	out := pyjson.NewOrderedMap()
	for _, k := range mmResponseKeys {
		var v any
		if k == "is_stale" {
			if m.IsStale != nil {
				v = *m.IsStale
			}
		} else {
			v, _ = m.Dict.Get(k)
		}
		if k == "trigger" && v != nil {
			t, err := triggerResponse(v)
			if err != nil {
				return nil, err
			}
			v = t
		}
		if k == "reflect_response" && v != nil {
			if _, ok := v.(*pyjson.OrderedMap); !ok {
				return nil, fmt.Errorf("reflect_response: input should be a valid dictionary")
			}
		}
		out.Set(k, v)
	}
	return out, nil
}

const detailBasic = "basic"

// basicAsMetadata is the detail level a read runs at: 'basic' is 'metadata' without is_stale.
func basicAsMetadata(detail string) string {
	if detail == detailBasic {
		return mentalmodels.DetailMetadata
	}
	return detail
}

func detailArg(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func (m mmRoutes) list(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models"
	limit := intArg(b.Values["limit"], 100).Int64()
	offset := intArg(b.Values["offset"], 0)
	detail := detailArg(b.Values["detail"], mentalmodels.DetailMetadata)
	o := mentalmodels.ListOptions{Tags: stringList(b.Values["tags_filter"]), TagsMatch: detailArg(b.Values["tags_match"], "any"),
		Detail: basicAsMetadata(detail), Limit: &limit, Offset: offset, WithStaleness: detail != detailBasic}
	ep, _ := b.Values["exclude_pages"].(bool)
	ekp, _ := b.Values["exclude_knowledge_pages"].(bool)
	o.ExcludePages = ep || ekp
	page, err := m.mm.List(r.Context(), RequestContext(r), bankID, o)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	items := make([]any, len(page.Items))
	for i := range page.Items {
		it, err := mmResponse(&page.Items[i])
		if err != nil {
			WriteError(w, err, where)
			return
		}
		items[i] = it
	}
	out := pyjson.NewOrderedMap()
	out.Set("items", items)
	out.Set("total", page.Total)
	out.Set("limit", limit)
	out.Set("offset", offset)
	writeRaw(w, out)
}

func (m mmRoutes) get(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id
	got, err := m.mm.Get(r.Context(), RequestContext(r), bankID, id, basicAsMetadata(detailArg(b.Values["detail"], mentalmodels.DetailFull)))
	if err == nil && got == nil {
		err = mmNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	if rr, ok := got.Dict.Get("reflect_response"); ok {
		if err := m.attach(r.Context(), RequestContext(r), bankID, rr); err != nil {
			WriteError(w, err, where)
			return
		}
	}
	m.write(w, got, where)
}

func (m mmRoutes) write(w http.ResponseWriter, got *mentalmodels.Model, where string) {
	out, err := mmResponse(got)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeRaw(w, out)
}

func (m mmRoutes) history(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id + "/history"
	entries, ok, err := m.mm.History(r.Context(), RequestContext(r), bankID, id)
	if err == nil && !ok {
		err = mmNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	list := make([]any, len(entries))
	for i, e := range entries {
		list[i] = e
	}
	writeRaw(w, list)
}

func mmField(mod *binding.Model, key string) (any, bool) {
	if mod == nil {
		return nil, false
	}
	return mod.Fields.Get(key)
}

func fieldString(mod *binding.Model, key string) string {
	v, _ := mmField(mod, key)
	s, _ := v.(string)
	return s
}

func (m mmRoutes) create(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models"
	body, _ := b.Model("body")
	in := mentalmodels.Create{}
	if v, _ := mmField(body, "id"); v != nil {
		if s, _ := v.(string); s != "" {
			in.ID = &s
		}
	}
	in.Name = fieldString(body, "name")
	in.SourceQuery = fieldString(body, "source_query")
	if v, _ := mmField(body, "tags"); v != nil {
		if l := stringList(v); len(l) > 0 {
			in.Tags = l
		}
	}
	mtv, _ := mmField(body, "max_tokens")
	mt := intArg(mtv, 2048).Int64()
	in.MaxTokens = &mt
	if v, _ := mmField(body, "trigger"); v != nil {
		if tm, ok := v.(*binding.Model); ok {
			in.Trigger = tm.Dump()
		}
	}
	ctx, rc := r.Context(), RequestContext(r)
	row, err := m.mm.Create(ctx, rc, bankID, in)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	res, err := submit.RefreshMentalModel(ctx, m.s.d.Engine, rc, bankID, row.ID, submit.RefreshOptions{})
	if err != nil {
		WriteError(w, err, where)
		return
	}
	out := pyjson.NewOrderedMap()
	out.Set("mental_model_id", row.ID)
	out.Set("operation_id", res.OperationID)
	writeRaw(w, out)
}

func (m mmRoutes) clear(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id + "/clear"
	row, err := m.mm.Clear(r.Context(), RequestContext(r), bankID, id)
	if err == nil && row == nil {
		err = mmNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	m.write(w, &mentalmodels.Model{Row: row, Dict: row.Dict(mentalmodels.DetailFull)}, where)
}

func (m mmRoutes) update(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id
	body, _ := b.Model("body")
	var u mentalmodels.Update
	if v, _ := mmField(body, "name"); v != nil {
		s, _ := v.(string)
		u.Name = &s
	}
	if v, _ := mmField(body, "source_query"); v != nil {
		s, _ := v.(string)
		u.SourceQuery = &s
	}
	if v, _ := mmField(body, "max_tokens"); v != nil {
		n := intArg(v, 0).Int64()
		u.MaxTokens = &n
	}
	if v, _ := mmField(body, "tags"); v != nil {
		l := stringList(v)
		u.Tags = &l
	}
	if v, _ := mmField(body, "trigger"); v != nil {
		if tm, ok := v.(*binding.Model); ok {
			u.Trigger = tm.SetFields()
		}
	}
	row, err := m.mm.Update(r.Context(), RequestContext(r), bankID, id, u)
	if err == nil && row == nil {
		err = mmNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	m.write(w, &mentalmodels.Model{Row: row, Dict: row.Dict(mentalmodels.DetailFull)}, where)
}

func (m mmRoutes) delete(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["mental_model_id"].(string)
	where := "/v1/default/banks/" + bankID + "/mental-models/" + id
	ok, err := m.mm.Delete(r.Context(), RequestContext(r), bankID, id)
	if err == nil && !ok {
		err = mmNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	out := pyjson.NewOrderedMap()
	out.Set("status", "deleted")
	writeRaw(w, out)
}
