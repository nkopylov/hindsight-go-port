package handlers

import (
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const bankConfigAPIDisabled = "Bank configuration API is disabled. Set HINDSIGHT_API_ENABLE_BANK_CONFIG_API=true to re-enable."

func (s *Server) registerBankConfig() error {
	if s.banks == nil {
		return nil
	}
	const path = "/v1/default/banks/{bank_id}/config"
	for _, r := range []struct {
		method string
		h      func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, s.getBankConfig},
		{http.MethodPatch, s.updateBankConfig},
		{http.MethodDelete, s.resetBankConfig},
	} {
		if err := s.Handle(r.method, path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func object(m *pyjson.OrderedMap) apiresp.Object {
	var o apiresp.Object
	for k, v := range m.All() {
		o.Set(k, apiresp.Any{V: v})
	}
	return o
}

func writeBankConfig(w http.ResponseWriter, bankID string, st *banks.ConfigState) {
	resp := apiresp.BankConfigResponse{BankID: bankID, Config: object(st.Config), Overrides: object(st.Overrides)}
	resp.AddDeprecatedPageTriggerKey()
	writeModel(w, resp)
}

func (s *Server) getBankConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	st, err := s.banks.GetConfig(r.Context(), RequestContext(r), bankID)
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/config")
		return
	}
	writeBankConfig(w, bankID, st)
}

func (s *Server) updateBankConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	if !s.d.Config.Static.EnableBankConfigAPI {
		errmap.Write(w, errmap.New(http.StatusNotFound, bankConfigAPIDisabled))
		return
	}
	m, _ := b.Model("request")
	raw, _ := m.Fields.Get("updates")
	updates, _ := raw.(*pyjson.OrderedMap)
	st, err := s.banks.UpdateConfig(r.Context(), RequestContext(r), bankID, updates)
	if err != nil {
		WriteError(w, err, "PATCH /v1/default/banks/"+bankID+"/config")
		return
	}
	writeBankConfig(w, bankID, st)
}

func (s *Server) resetBankConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	if !s.d.Config.Static.EnableBankConfigAPI {
		errmap.Write(w, errmap.New(http.StatusNotFound, bankConfigAPIDisabled))
		return
	}
	st, err := s.banks.ResetConfig(r.Context(), RequestContext(r), bankID)
	if err != nil {
		WriteError(w, err, "DELETE /v1/default/banks/"+bankID+"/config")
		return
	}
	writeBankConfig(w, bankID, st)
}
