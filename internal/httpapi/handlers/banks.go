package handlers

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"net/http"

	"github.com/oapi-codegen/nullable"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func (s *Server) registerBanks() error {
	if s.banks == nil {
		return nil
	}
	s.banks.SubmitConsolidation = func(ctx context.Context, rc *engine.RequestContext, bankID string) error {
		_, err := submit.Consolidation(ctx, s.d.Engine, rc, bankID, submit.ConsolidationOptions{})
		return err
	}
	routes := []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, "/v1/default/banks", s.listBanks},
		{http.MethodPut, "/v1/default/banks/{bank_id}", s.updateBank(true)},
		{http.MethodPatch, "/v1/default/banks/{bank_id}", s.updateBank(false)},
		{http.MethodDelete, "/v1/default/banks/{bank_id}", s.deleteBank},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/memories", s.clearBankMemories},
	}
	for _, r := range routes {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

// intValue is a bound non-negative integer clamped into int.
func intValue(v any, def int) int {
	switch x := v.(type) {
	case int64:
		return int(min(x, math.MaxInt32))
	case *big.Int:
		if x.IsInt64() {
			return int(min(x.Int64(), math.MaxInt32))
		}
		return math.MaxInt32
	}
	return def
}

func (s *Server) listBanks(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	var q *string
	if v, ok := b.Values["q"].(string); ok {
		q = &v
	}
	l, err := s.banks.ListBanks(r.Context(), RequestContext(r), q, intValue(b.Values["limit"], 100), intValue(b.Values["offset"], 0))
	if err != nil {
		WriteError(w, err, "/v1/default/banks")
		return
	}
	resp := apiresp.BankListResponse{Banks: make([]apiresp.BankListItem, len(l.Banks)), Total: l.Total, Limit: l.Limit, Offset: l.Offset}
	for i, x := range l.Banks {
		mission := x.Mission
		resp.Banks[i] = apiresp.BankListItem{
			BankID: x.BankID, Name: x.Name, Disposition: dispositionResp(x.Disposition), Mission: &mission,
			CreatedAt: x.CreatedAt, UpdatedAt: x.UpdatedAt, FactCount: int(x.FactCount),
			LastDocumentAt: x.LastDocumentAt, LastWriteAt: x.LastWriteAt, DisplayAlias: x.DisplayAlias,
			MatchedAliases: x.MatchedAliases,
		}
	}
	writeModel(w, resp)
}

func dispositionResp(d banks.Disposition) apiresp.DispositionTraits {
	return apiresp.DispositionTraits{Skepticism: d.Skepticism, Literalism: d.Literalism, Empathy: d.Empathy}
}

func set[T any](n nullable.Nullable[T]) (T, bool) {
	if !n.IsSpecified() || n.IsNull() {
		var zero T
		return zero, false
	}
	return n.MustGet(), true
}

// bankConfigUpdates is the config each set field of a create/update request asks for: the first
// non-empty of reflect_mission, mission and background (else background, even empty), each
// disposition trait over the legacy disposition object, then the other settings as given.
func bankConfigUpdates(req *apireq.CreateBankRequest) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if v, ok := set(req.ReflectMission); ok && v != "" {
		out.Set("reflect_mission", v)
	} else if v, ok := set(req.Mission); ok && v != "" {
		out.Set("reflect_mission", v)
	} else if v, ok := set(req.Background); ok {
		out.Set("reflect_mission", v)
	}
	legacy, hasLegacy := set(req.Disposition)
	for _, f := range []struct {
		key    string
		v      nullable.Nullable[int]
		legacy int
	}{
		{"disposition_skepticism", req.DispositionSkepticism, legacy.Skepticism},
		{"disposition_literalism", req.DispositionLiteralism, legacy.Literalism},
		{"disposition_empathy", req.DispositionEmpathy, legacy.Empathy},
	} {
		if v, ok := set(f.v); ok {
			out.Set(f.key, int64(v))
		} else if hasLegacy {
			out.Set(f.key, int64(f.legacy))
		}
	}
	setStr := func(key string, n nullable.Nullable[string]) {
		if v, ok := set(n); ok {
			out.Set(key, v)
		}
	}
	setInt := func(key string, n nullable.Nullable[int]) {
		if v, ok := set(n); ok {
			out.Set(key, int64(v))
		}
	}
	setBool := func(key string, n nullable.Nullable[bool]) {
		if v, ok := set(n); ok {
			out.Set(key, v)
		}
	}
	setStr("retain_mission", req.RetainMission)
	setStr("retain_extraction_mode", req.RetainExtractionMode)
	setStr("retain_custom_instructions", req.RetainCustomInstructions)
	setInt("retain_chunk_size", req.RetainChunkSize)
	setInt("retain_structured_chunk_size", req.RetainStructuredChunkSize)
	setInt("retain_max_attachments_per_chunk", req.RetainMaxAttachmentsPerChunk)
	setBool("enable_observations", req.EnableObservations)
	setStr("observations_mission", req.ObservationsMission)
	setBool("enable_text_search", req.EnableTextSearch)
	setBool("enable_temporal_retrieval", req.EnableTemporalRetrieval)
	setBool("enable_graph_retrieval", req.EnableGraphRetrieval)
	setBool("enable_reranking", req.EnableReranking)
	return out
}

func (s *Server) updateBank(createIfMissing bool) func(http.ResponseWriter, *http.Request, *binding.Bound) {
	return func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		bankID, _ := b.Values["bank_id"].(string)
		where := "/v1/default/banks/" + bankID
		if !createIfMissing {
			where = "PATCH /v1/default/banks/" + bankID
		}
		var req apireq.CreateBankRequest
		if err := b.DecodeModel("request", &req); err != nil {
			errmap.WriteEscaped(w, err)
			return
		}
		var name *string
		if n, ok := set(req.Name); ok {
			name = &n
		}
		updates := bankConfigUpdates(&req)
		if updates.Len() == 0 {
			updates = nil
		}
		p, err := s.banks.UpdateBank(r.Context(), RequestContext(r), bankID, name, updates, createIfMissing)
		if err != nil {
			WriteError(w, err, where)
			return
		}
		resp := apiresp.BankProfileResponse{BankID: bankID, Disposition: dispositionResp(p.Disposition), Mission: p.Mission}
		if p.Name != nil {
			resp.Name = *p.Name
		}
		resp.Background = &resp.Mission
		writeModel(w, resp)
	}
}

func (s *Server) deleteBank(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	res, err := s.banks.DeleteBank(r.Context(), RequestContext(r), bankID, true)
	if err != nil {
		WriteError(w, err, "DELETE /v1/default/banks/"+bankID)
		return
	}
	msg := fmt.Sprintf("Bank '%s' and all associated data deleted successfully", bankID)
	n := int(res.MemoryUnitsDeleted + res.EntitiesDeleted + res.DocumentsDeleted)
	writeModel(w, apiresp.DeleteResponse{Success: true, Message: &msg, DeletedCount: &n})
}

func (s *Server) clearBankMemories(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	var n int
	scope := ""
	if t, _ := b.Values["type"].(string); t != "" {
		cleared, err := s.banks.ClearMemoriesOfType(r.Context(), RequestContext(r), bankID, t)
		if err != nil {
			WriteError(w, err, "/v1/default/banks/"+bankID+"/memories")
			return
		}
		n, scope = int(cleared), fmt.Sprintf(" of type '%s'", t)
	} else {
		res, err := s.banks.DeleteBank(r.Context(), RequestContext(r), bankID, false)
		if err != nil {
			WriteError(w, err, "/v1/default/banks/"+bankID+"/memories")
			return
		}
		n = int(res.MemoryUnitsDeleted)
	}
	msg := fmt.Sprintf("Cleared %d memory unit(s)%s from bank '%s'", n, scope, bankID)
	writeModel(w, apiresp.DeleteResponse{Success: true, Message: &msg, DeletedCount: &n})
}
