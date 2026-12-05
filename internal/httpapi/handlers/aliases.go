package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

// bankBefore rewrites an aliased bank_id to the bank's own id and refuses knowledge banks on
// memory-bank routes. A lookup that cannot run (unauthenticated, or failing) keeps the id as
// given and lets the request through.
func (s *Server) bankBefore(r *http.Request, params map[string]string, memoryBankRoute bool) error {
	bankID := params["bank_id"]
	if bankID == "" {
		return nil
	}
	rc := RequestContext(r)
	var ae *apikey.AuthenticationError
	canonical, err := s.banks.ResolveAlias(r.Context(), rc, bankID)
	switch {
	case errors.As(err, &ae):
	case err != nil:
		slog.WarnContext(r.Context(), fmt.Sprintf("Bank alias resolution failed for %q; using it as-is: %v", bankID, err))
	case canonical != bankID:
		params["bank_id"] = canonical
		bankID = canonical
	}
	if !memoryBankRoute {
		return nil
	}
	err = s.banks.RefuseKnowledgeBank(r.Context(), rc, bankID)
	var ov *engine.ErrValidation
	switch {
	case err == nil, errors.As(err, &ae):
		return nil
	case errors.As(err, &ov):
		return errmap.New(ov.Status, ov.Reason)
	}
	slog.WarnContext(r.Context(), fmt.Sprintf("Knowledge-bank check failed for %q; letting the request through: %v", bankID, err))
	return nil
}

func (s *Server) registerAliases() error {
	if s.banks == nil {
		return nil
	}
	routes := []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, "/v1/default/banks/{bank_id}/aliases", s.listAliases},
		{http.MethodPost, "/v1/default/banks/{bank_id}/aliases", s.createAlias},
		{http.MethodPatch, "/v1/default/banks/{bank_id}/aliases/{alias}", s.setAliasPrimary},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/aliases/{alias}", s.deleteAlias},
	}
	for _, r := range routes {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

// writeAliases answers status with the bank's whole alias list.
func (s *Server) writeAliases(w http.ResponseWriter, r *http.Request, status int, bankID, where string) {
	list, err := s.banks.ListAliases(r.Context(), RequestContext(r), bankID)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.BankAliasesResponse{BankID: bankID, Aliases: make([]apiresp.BankAliasEntry, len(list))}
	for i, a := range list {
		resp.Aliases[i] = apiresp.BankAliasEntry{Alias: a.Alias, Primary: a.Primary}
	}
	b, err := apiresp.Marshal(resp)
	if err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.WriteBody(w, status, "application/json", b)
}

func (s *Server) listAliases(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	s.writeAliases(w, r, http.StatusOK, bankID, "/v1/default/banks/"+bankID+"/aliases")
}

func (s *Server) createAlias(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/aliases"
	var req apireq.CreateBankAliasRequest
	if err := b.DecodeModel("request", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	if err := s.banks.CreateAlias(r.Context(), RequestContext(r), bankID, req.Alias, req.Primary != nil && *req.Primary); err != nil {
		WriteError(w, err, where)
		return
	}
	s.writeAliases(w, r, http.StatusCreated, bankID, where)
}

func (s *Server) setAliasPrimary(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	alias, _ := b.Values["alias"].(string)
	where := "/v1/default/banks/" + bankID + "/aliases/" + alias
	var req apireq.SetBankAliasPrimaryRequest
	if err := b.DecodeModel("request", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	ok, err := s.banks.SetAliasPrimary(r.Context(), RequestContext(r), bankID, alias, req.Primary)
	if err == nil && !ok {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Bank '%s' has no alias '%s'", bankID, alias))
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	s.writeAliases(w, r, http.StatusOK, bankID, where)
}

func (s *Server) deleteAlias(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	alias, _ := b.Values["alias"].(string)
	where := "/v1/default/banks/" + bankID + "/aliases/" + alias
	ok, err := s.banks.DeleteAlias(r.Context(), RequestContext(r), bankID, alias)
	if err == nil && !ok {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Bank '%s' has no alias '%s'", bankID, alias))
	}
	if err != nil {
		WriteError(w, err, where)
		return
	}
	s.writeAliases(w, r, http.StatusOK, bankID, where)
}
