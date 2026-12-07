package handlers

import (
	"fmt"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/graphview"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/memories"
	"github.com/nkopylov/hindsight-go-port/internal/observations/history"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() { registrars = append(registrars, (*Server).registerMemories) }

type memoryRoutes struct {
	mem   *memories.Service
	hist  *history.Service
	graph *graphview.Service
}

func (s *Server) registerMemories() error {
	if s.banks == nil {
		return nil
	}
	m := memoryRoutes{mem: memories.New(s.d.Engine, s.banks), hist: history.New(s.d.Engine), graph: graphview.New(s.d.Engine, s.banks)}
	const memory = "/v1/default/banks/{bank_id}/memories/{memory_id}"
	for _, r := range []struct {
		path string
		h    func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/v1/default/banks/{bank_id}/graph", m.getGraph},
		{"/v1/default/banks/{bank_id}/memories/list", m.list},
		{memory, m.get},
		{memory + "/history", m.history},
	} {
		if err := s.Handle(http.MethodGet, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func optStr(v any) string {
	s, _ := v.(string)
	return s
}

// writeRaw answers 200 with a plain JSON value, compact and not ASCII-escaped.
func writeRaw(w http.ResponseWriter, v any) {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.WriteBody(w, http.StatusOK, "application/json", []byte(s))
}

func (m memoryRoutes) getGraph(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	q := pg.GraphQuery{BankID: bankID, FactType: optStr(b.Values["type"]), SearchQuery: optStr(b.Values["q"]),
		DocumentID: optStr(b.Values["document_id"]), ChunkID: optStr(b.Values["chunk_id"]),
		Tags: stringList(b.Values["tags"]), TagsMatch: tags.AllStrict, Limit: docInt(b.Values["limit"], 1000)}
	if v, ok := b.Values["tags_match"].(string); ok {
		q.TagsMatch = tags.Match(v)
	}
	data, err := m.graph.Get(r.Context(), RequestContext(r), q)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/graph")
		return
	}
	writeRaw(w, data)
}

func (m memoryRoutes) list(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "/v1/default/banks/" + bankID + "/memories/list"
	start, ok := docDate(w, b.Values["start_date"], "start_date")
	if !ok {
		return
	}
	end, ok := docDate(w, b.Values["end_date"], "end_date")
	if !ok {
		return
	}
	q := pg.MemoryListQuery{BankID: bankID, FactType: optStr(b.Values["type"]), SearchQuery: optStr(b.Values["q"]),
		ConsolidationState: optStr(b.Values["consolidation_state"]), State: docOptStr(b.Values["state"]),
		DocumentID: optStr(b.Values["document_id"]), EntityID: docOptStr(b.Values["entity_id"]),
		Tags: stringList(b.Values["tags"]), TagsMatch: tags.Any, TimeField: docOptStr(b.Values["time_field"]),
		Start: start, End: end, Limit: docInt(b.Values["limit"], 100), Offset: docOffset(b.Values["offset"])}
	if v, ok := b.Values["tags_match"].(string); ok {
		q.TagsMatch = tags.Match(v)
	}
	page, err := m.mem.List(r.Context(), RequestContext(r), q)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.ListMemoryUnitsResponse{Items: make([]apiresp.MemoryUnitListItem, len(page.Items)),
		Total: int(page.Total), Limit: int(page.Limit), Offset: int(page.Offset)}
	for i, it := range page.Items {
		md, ok := it.Metadata.(*pyjson.OrderedMap)
		if !ok {
			errmap.WriteEscaped(w, fmt.Errorf("ListMemoryUnitsResponse items.%d.metadata: input should be a valid dictionary", i))
			return
		}
		ft := it.FactType
		resp.Items[i] = apiresp.MemoryUnitListItem{ID: it.ID, Text: it.Text, Context: it.Context, Date: it.Date,
			FactType: &ft, DocumentID: it.DocumentID, MentionedAt: it.MentionedAt, OccurredStart: it.OccurredStart,
			OccurredEnd: it.OccurredEnd, Entities: it.Entities, ChunkID: it.ChunkID, ProofCount: int(it.ProofCount),
			Tags: it.Tags, Metadata: object(md), ConsolidatedAt: it.ConsolidatedAt,
			ConsolidationFailedAt: it.ConsolidationFailedAt, State: it.State, InvalidationReason: it.InvalidationReason,
			InvalidatedAt: it.InvalidatedAt, EditedAt: it.EditedAt, UpdatedAt: it.UpdatedAt, SourceMemoryIDs: it.SourceMemoryIDs}
	}
	writeModel(w, resp)
}

func (m memoryRoutes) get(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	memoryID, _ := b.Values["memory_id"].(string)
	data, err := m.mem.Get(r.Context(), RequestContext(r), bankID, memoryID)
	if err == nil && data == nil {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Memory unit '%s' not found", memoryID))
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/memories/"+memoryID)
		return
	}
	writeRaw(w, data)
}

func (m memoryRoutes) history(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	memoryID, _ := b.Values["memory_id"].(string)
	data, err := m.hist.Get(r.Context(), RequestContext(r), bankID, memoryID)
	if err == nil && data == nil {
		err = errmap.New(http.StatusNotFound, fmt.Sprintf("Memory unit '%s' not found", memoryID))
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/memories/"+memoryID+"/history")
		return
	}
	writeRaw(w, data)
}
