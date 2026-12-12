package handlers

import (
	"fmt"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() { registrars = append(registrars, (*Server).registerDirectives) }

func (s *Server) registerDirectives() error {
	if s.banks == nil {
		return nil
	}
	ds := directives.New(s.d.Engine, s.banks)
	for _, r := range []struct {
		method, path string
		h            func(*directives.Service, http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, "/v1/default/banks/{bank_id}/directives", listDirectives},
		{http.MethodGet, "/v1/default/banks/{bank_id}/directives/{directive_id}", getDirective},
		{http.MethodPost, "/v1/default/banks/{bank_id}/directives", createDirective},
		{http.MethodPatch, "/v1/default/banks/{bank_id}/directives/{directive_id}", updateDirective},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/directives/{directive_id}", deleteDirective},
	} {
		h := r.h
		if err := s.Handle(r.method, r.path, func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { h(ds, w, r, b) }); err != nil {
			return err
		}
	}
	return nil
}

func directiveResponse(d *directives.Directive) apiresp.DirectiveResponse {
	resp := apiresp.DirectiveResponse{ID: d.ID, BankID: d.BankID, Name: d.Name, Content: d.Content, Priority: d.Priority,
		IsActive: d.IsActive, Tags: d.Tags}
	if d.CreatedAt != nil {
		v := pyfmt.Isoformat(d.CreatedAt.UTC())
		resp.CreatedAt = &v
	}
	if d.UpdatedAt != nil {
		v := pyfmt.Isoformat(d.UpdatedAt.UTC())
		resp.UpdatedAt = &v
	}
	return resp
}

func directiveNotFound(id string) error {
	return errmap.New(http.StatusNotFound, fmt.Sprintf("Directive '%s' not found", id))
}

func listDirectives(ds *directives.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/directives"
	o := directives.ListOptions{Tags: stringList(b.Values["tags_filter"]), Match: tags.Any, ActiveOnly: true}
	if m, ok := b.Values["tags_match"].(string); ok {
		o.Match = tags.Match(m)
	}
	if v, ok := b.Values["active_only"].(bool); ok {
		o.ActiveOnly = v
	}
	limit := intArg(b.Values["limit"], 100).Int64()
	o.Limit = &limit
	o.Offset = intArg(b.Values["offset"], 0)
	page, err := ds.List(r.Context(), RequestContext(r), bankID, o)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.DirectiveListResponse{Items: make([]apiresp.DirectiveResponse, len(page.Items)), Total: int(page.Total),
		Limit: int(limit), Offset: int(o.Offset.Int64())}
	for i := range page.Items {
		resp.Items[i] = directiveResponse(&page.Items[i])
	}
	writeModel(w, resp)
}

func getDirective(ds *directives.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["directive_id"].(string)
	where := "/v1/default/banks/" + bankID + "/directives/" + id
	d, err := ds.Get(r.Context(), RequestContext(r), bankID, id)
	if err == nil && d == nil {
		err = directiveNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, directiveResponse(d))
}

func createDirective(ds *directives.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/directives"
	var req apireq.CreateDirectiveRequest
	if err := b.DecodeModel("body", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	in := directives.Create{Name: req.Name, Content: req.Content, IsActive: true}
	if req.Priority != nil {
		in.Priority = int64(*req.Priority)
	}
	if req.IsActive != nil {
		in.IsActive = *req.IsActive
	}
	if req.Tags != nil {
		in.Tags = *req.Tags
	}
	d, err := ds.Create(r.Context(), RequestContext(r), bankID, in)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, directiveResponse(d))
}

func updateDirective(ds *directives.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["directive_id"].(string)
	where := "/v1/default/banks/" + bankID + "/directives/" + id
	var req apireq.UpdateDirectiveRequest
	if err := b.DecodeModel("body", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	var u directives.Update
	if v, ok := set(req.Name); ok {
		u.Name = &v
	}
	if v, ok := set(req.Content); ok {
		u.Content = &v
	}
	if v, ok := set(req.Priority); ok {
		p := int64(v)
		u.Priority = &p
	}
	if v, ok := set(req.IsActive); ok {
		u.IsActive = &v
	}
	if v, ok := set(req.Tags); ok {
		u.Tags = &v
	}
	d, err := ds.Update(r.Context(), RequestContext(r), bankID, id, u)
	if err == nil && d == nil {
		err = directiveNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, directiveResponse(d))
}

func deleteDirective(ds *directives.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, _ := b.Values["directive_id"].(string)
	where := "/v1/default/banks/" + bankID + "/directives/" + id
	ok, err := ds.Delete(r.Context(), RequestContext(r), bankID, id)
	if err == nil && !ok {
		err = directiveNotFound(id)
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	errmap.WriteBody(w, http.StatusOK, "application/json", []byte(`{"status":"deleted"}`))
}
