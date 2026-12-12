package handlers

import (
	"fmt"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/observations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
)

func init() { registrars = append(registrars, (*Server).registerObservations) }

func (s *Server) registerObservations() error {
	if s.banks == nil {
		return nil
	}
	o := observations.New(s.d.Engine, s.banks)
	for _, r := range []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodPost, "/v1/default/banks/{bank_id}/consolidate", s.triggerConsolidation},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/observations", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { clearObservations(o, w, r, b) }},
		{http.MethodGet, "/v1/default/banks/{bank_id}/observations/scopes", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { listObservationScopes(o, w, r, b) }},
		{http.MethodPost, "/v1/default/banks/{bank_id}/consolidation-strategies/preview", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
			previewConsolidationStrategies(o, w, r, b)
		}},
		{http.MethodPost, "/v1/default/banks/{bank_id}/consolidation/recover", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) { recoverConsolidation(o, w, r, b) }},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/memories/{memory_id}/observations", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
			clearMemoryObservations(o, w, r, b)
		}},
	} {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) triggerConsolidation(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	opts := submit.ConsolidationOptions{CallerRequested: true}
	if _, ok := b.Model("request"); ok {
		var req apireq.ConsolidationRequest
		if err := b.DecodeModel("request", &req); err != nil {
			errmap.WriteEscaped(w, err)
			return
		}
		if scopes, ok := set(req.ObservationScopes); ok {
			opts.ObservationScopes = scopes
			if opts.ObservationScopes == nil {
				opts.ObservationScopes = [][]string{}
			}
		}
	}
	res, err := submit.Consolidation(r.Context(), s.d.Engine, RequestContext(r), bankID, opts)
	if err != nil {
		WriteError(w, err, "POST /v1/default/banks/"+bankID+"/consolidate")
		return
	}
	writeModel(w, apiresp.ConsolidationResponse{OperationID: res.OperationID, Deduplicated: res.Deduplicated})
}

func clearObservations(o *observations.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	n, err := o.Clear(r.Context(), RequestContext(r), bankID)
	if err != nil {
		WriteError(w, err, "DELETE /v1/default/banks/"+bankID+"/observations")
		return
	}
	count := int(n)
	msg := fmt.Sprintf("Cleared %d observations", count)
	writeModel(w, apiresp.DeleteResponse{Success: true, Message: &msg, DeletedCount: &count})
}

func listObservationScopes(o *observations.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	l, err := o.Scopes(r.Context(), RequestContext(r), bankID, intValue(b.Values["limit"], 100), intValue(b.Values["offset"], 0))
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/observations/scopes")
		return
	}
	resp := apiresp.ObservationScopesResponse{Scopes: make([]apiresp.ObservationScope, len(l.Scopes)),
		Total: int(l.Total), Limit: int(l.Limit), Offset: int(l.Offset)}
	for i, sc := range l.Scopes {
		tags := sc.Tags
		if tags == nil {
			tags = []string{}
		}
		resp.Scopes[i] = apiresp.ObservationScope{Tags: tags, Count: int(sc.Count)}
	}
	writeModel(w, resp)
}

func previewConsolidationStrategies(o *observations.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "POST /v1/default/banks/" + bankID + "/consolidation-strategies/preview"
	m, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, fmt.Errorf("binding: request is not a model"))
		return
	}
	dumped := m.Dump()
	strategies, _ := dumped.Get("strategies")
	list, _ := strategies.([]any)
	limit, _ := dumped.Get("sample_limit")
	res, err := o.PreviewStrategies(r.Context(), RequestContext(r), bankID, list, intValue(limit, 5))
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, res)
}

func recoverConsolidation(o *observations.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	n, err := o.RetryFailed(r.Context(), RequestContext(r), bankID)
	if err != nil {
		WriteError(w, err, "POST /v1/default/banks/"+bankID+"/consolidation/recover")
		return
	}
	writeModel(w, apiresp.RecoverConsolidationResponse{RetriedCount: int(n)})
}

func clearMemoryObservations(o *observations.Service, w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	memoryID, _ := b.Values["memory_id"].(string)
	n, err := o.ClearForMemory(r.Context(), RequestContext(r), bankID, memoryID)
	if err != nil {
		WriteError(w, err, "DELETE /v1/default/banks/"+bankID+"/memories/"+memoryID+"/observations")
		return
	}
	writeModel(w, apiresp.ClearMemoryObservationsResponse{DeletedCount: n})
}
