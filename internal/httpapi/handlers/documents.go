package handlers

import (
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"time"

	"github.com/oapi-codegen/nullable"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/documents"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apireq"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

func init() { registrars = append(registrars, (*Server).registerDocuments) }

type documentRoutes struct {
	s   *Server
	svc *documents.Service
}

func (s *Server) documents() *documents.Service {
	svc := documents.New(s.d.Engine, s.banks)
	svc.FlushTraces = s.llmTrace().Flush
	svc.ResolveTagGroups = entities.New(s.d.Engine, s.banks).ResolveFuzzyTagGroups
	return svc
}

func (s *Server) registerDocuments() error {
	if s.banks == nil {
		return nil
	}
	d := documentRoutes{s: s, svc: s.documents()}
	const doc = "/v1/default/banks/{bank_id}/documents/{document_id:path}"
	for _, r := range []struct {
		path string
		h    func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/v1/default/banks/{bank_id}/documents", d.list},
		{doc + "/chunks", d.chunks},
		{doc + "/history", d.history},
		{doc, d.get},
		{"/v1/default/chunks/{chunk_id:path}", d.chunk},
	} {
		if err := s.Handle(http.MethodGet, r.path, r.h); err != nil {
			return err
		}
	}
	if err := s.Handle(http.MethodPatch, doc, d.update); err != nil {
		return err
	}
	if err := s.Handle(http.MethodPost, doc+"/reprocess", d.reprocess); err != nil {
		return err
	}
	if err := s.Handle(http.MethodPost, "/v1/default/banks/{bank_id}/documents/delete", d.deleteMany); err != nil {
		return err
	}
	return s.Handle(http.MethodDelete, doc, d.delete)
}

func (d documentRoutes) reprocess(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	where := "/v1/default/banks/" + bankID + "/documents/" + documentID + "/reprocess"
	res, err := d.s.RetainEntry().ReprocessDocument(r.Context(), RequestContext(r), d.svc, bankID, documentID)
	var invalid *engine.ErrValue
	switch {
	case errors.As(err, &invalid):
		errmap.Write(w, errmap.Internal(err, where))
	case err != nil:
		WriteError(w, err, where)
	case res == nil:
		errmap.Write(w, errmap.New(http.StatusNotFound, "Document not found"))
	default:
		writeModel(w, apiresp.ReprocessDocumentResponse{Success: true, OperationID: res.OperationID, ItemsCount: res.ItemsCount})
	}
}

func (d documentRoutes) update(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	var req apireq.UpdateDocumentRequest
	if err := b.DecodeModel("body", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	list := func(n nullable.Nullable[[]string]) []string {
		v, ok := set(n)
		if ok && v == nil {
			v = []string{}
		}
		return v
	}
	u := documents.Update{Tags: list(req.Tags), AddTags: list(req.AddTags), RemoveTags: list(req.RemoveTags)}
	if sc, ok := set(req.ObservationScopes); ok {
		if mode, err := sc.AsUpdateDocumentRequestObservationScopes0(); err == nil {
			u.ObservationScopes = string(mode)
		} else if l, err := sc.AsUpdateDocumentRequestObservationScopes1(); err == nil {
			if l == nil {
				l = [][]string{}
			}
			for i := range l {
				if l[i] == nil {
					l[i] = []string{}
				}
			}
			u.ObservationScopes = l
		}
	}
	if u.Tags == nil && u.AddTags == nil && u.RemoveTags == nil && u.ObservationScopes == nil {
		errmap.Write(w, errmap.New(http.StatusUnprocessableEntity, "At least one field (tags, add_tags, remove_tags, observation_scopes) must be provided"))
		return
	}
	found, err := d.svc.Update(r.Context(), RequestContext(r), bankID, documentID, u)
	if err == nil && !found {
		err = errmap.New(http.StatusNotFound, "Document not found")
	}
	if err != nil {
		WriteError(w, err, "PATCH /v1/default/banks/"+bankID+"/documents/"+documentID)
		return
	}
	writeModel(w, apiresp.UpdateDocumentResponse{Success: true})
}

func (d documentRoutes) delete(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	res, err := d.svc.Delete(r.Context(), RequestContext(r), bankID, documentID)
	if err == nil && !res.DocumentDeleted {
		err = errmap.New(http.StatusNotFound, "Document not found")
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID)
		return
	}
	writeModel(w, apiresp.DeleteDocumentResponse{Success: true,
		Message:    fmt.Sprintf("Document '%s' and %d associated memory units deleted successfully", documentID, res.MemoryUnitsDeleted),
		DocumentID: documentID, MemoryUnitsDeleted: int(res.MemoryUnitsDeleted)})
}

func (d documentRoutes) deleteMany(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	var req apireq.DeleteDocumentsRequest
	if err := b.DecodeModel("body", &req); err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	sel := pg.DocumentSelector{TagsMatch: tags.AnyStrict}
	if v, ok := set(req.DocumentIds); ok {
		sel.DocumentIDs = append([]string{}, v...)
	}
	if v, ok := set(req.IdPrefix); ok {
		sel.IDPrefix = &v
	}
	if v, ok := set(req.Tags); ok {
		sel.Tags = v
	}
	if req.TagsMatch != nil {
		sel.TagsMatch = tags.Match(*req.TagsMatch)
	}
	if v, ok := set(req.Metadata); ok {
		sel.Metadata = v
	}
	if sel.IsEmpty() {
		errmap.Write(w, errmap.New(http.StatusUnprocessableEntity, documents.EmptySelectorMsg))
		return
	}
	where := "POST /v1/default/banks/" + bankID + "/documents/delete"
	if req.DryRun != nil && *req.DryRun {
		n, err := d.svc.PreviewDelete(r.Context(), RequestContext(r), bankID, sel)
		if err != nil {
			WriteError(w, err, where)
			return
		}
		writeModel(w, apiresp.DeleteDocumentsResponse{DryRun: true, Counts: &apiresp.DocumentDeleteCounts{Documents: n.Documents,
			MemoryUnits: n.MemoryUnits, Observations: n.Observations, SourcesRequeued: n.SourcesRequeued}})
		return
	}
	res, err := d.svc.SubmitDelete(r.Context(), RequestContext(r), bankID, sel)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	writeModel(w, apiresp.DeleteDocumentsResponse{OperationID: &res.OperationID})
}

func docInt(v any, def int64) int64 {
	if n, ok := v.(int64); ok {
		return n
	}
	return def
}

func docOffset(v any) *big.Int {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x)
	case *big.Int:
		return x
	}
	return big.NewInt(0)
}

func docOptStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func docObject(m *pyjson.OrderedMap) *apiresp.Object {
	if m == nil {
		return nil
	}
	o := object(m)
	return &o
}

// docDate parses a date-window parameter, or answers 400 and returns false.
func docDate(w http.ResponseWriter, v any, param string) (*time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return nil, true
	}
	d, err := pyiso.ParseISODatetime(s, param)
	if err != nil {
		he := err.(*pyiso.HTTPError)
		errmap.Write(w, errmap.New(he.Status, he.Detail))
		return nil, false
	}
	t := d.Time()
	return &t, true
}

func (d documentRoutes) list(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	groups, err := TagGroupsQuery(b.Values["tag_groups"], stringList(b.Values["tags"]))
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents")
		return
	}
	start, ok := docDate(w, b.Values["start_date"], "start_date")
	if !ok {
		return
	}
	end, ok := docDate(w, b.Values["end_date"], "end_date")
	if !ok {
		return
	}
	q := documents.ListQuery{BankID: bankID, SearchQuery: docOptStr(b.Values["q"]), TagsMatch: tags.AnyStrict,
		TimeField: docOptStr(b.Values["time_field"]), Start: start, End: end,
		Limit: docInt(b.Values["limit"], 100), Offset: docOffset(b.Values["offset"])}
	if l, ok := b.Values["tags"].([]any); ok {
		q.Tags = make([]string, len(l))
		for i, x := range l {
			q.Tags[i], _ = x.(string)
		}
	}
	if m, ok := b.Values["tags_match"].(string); ok {
		q.TagsMatch = tags.Match(m)
	}
	q.Cursor = docOptStr(b.Values["cursor"])
	q.Groups = groups
	res, err := d.svc.List(r.Context(), RequestContext(r), q)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents")
		return
	}
	resp := apiresp.ListDocumentsResponse{Items: make([]apiresp.DocumentListItem, len(res.Items)), Total: int(res.Total),
		Limit: int(q.Limit), Offset: int(q.Offset.Int64()), TotalIsEstimate: res.TotalIsEstimate, NextCursor: res.NextCursor}
	for i, it := range res.Items {
		resp.Items[i] = apiresp.DocumentListItem{ID: it.ID, BankID: it.BankID, ContentHash: it.ContentHash,
			CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt, TextLength: int(it.TextLength),
			MemoryUnitCount: int(it.MemoryUnitCount), RetainParams: docObject(it.RetainParams),
			DocumentMetadata: docObject(it.DocumentMetadata), Tags: it.Tags, MatchedFields: it.MatchedFields}
	}
	writeModel(w, resp)
}

func (d documentRoutes) get(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	doc, err := d.svc.Get(r.Context(), RequestContext(r), bankID, documentID)
	if err == nil && doc == nil {
		err = errmap.New(http.StatusNotFound, "Document not found")
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID)
		return
	}
	attached, err := d.s.attachments().ForDocuments(r.Context(), RequestContext(r), bankID, []string{documentID})
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID)
		return
	}
	var counts apiresp.Map[int]
	counts.Set("world", int(doc.World))
	counts.Set("experience", int(doc.Experience))
	counts.Set("observation", int(doc.Observation))
	writeModel(w, apiresp.DocumentResponse{ID: doc.ID, BankID: doc.BankID, OriginalText: doc.OriginalText,
		ContentHash: doc.ContentHash, CreatedAt: doc.CreatedAt, UpdatedAt: doc.UpdatedAt,
		MemoryUnitCount: int(doc.MemoryUnitCount), NodesByFactType: &counts, Tags: doc.Tags,
		DocumentMetadata: docObject(doc.DocumentMetadata), RetainParams: docObject(doc.RetainParams),
		ObservationScopes: apiresp.Any{V: doc.ObservationScopes},
		Attachments:       attachmentModels(bankID, attached[documentID])})
}

// chunkAttachments are the attachments each chunk's text names, by chunk id.
func (d documentRoutes) chunkAttachments(r *http.Request, bankID string, chunks ...documents.Chunk) (map[string][]pg.Attachment, error) {
	in := make([]attachments.Chunk, len(chunks))
	for i, c := range chunks {
		in[i] = attachments.Chunk{ID: c.ChunkID, DocumentID: &c.DocumentID, Text: c.ChunkText}
	}
	return d.s.attachments().ForChunks(r.Context(), RequestContext(r), bankID, in)
}

func chunkResp(c documents.Chunk, attached map[string][]pg.Attachment) apiresp.ChunkResponse {
	return apiresp.ChunkResponse{ChunkID: c.ChunkID, DocumentID: c.DocumentID, BankID: c.BankID,
		ChunkIndex: int(c.ChunkIndex), ChunkText: c.ChunkText, CreatedAt: c.CreatedAt,
		Attachments: attachmentModels(c.BankID, attached[c.ChunkID])}
}

func (d documentRoutes) chunks(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	limit, offset := docInt(b.Values["limit"], 100), docOffset(b.Values["offset"])
	res, err := d.svc.ListChunks(r.Context(), RequestContext(r), bankID, documentID, limit, offset)
	if err == nil && res == nil {
		err = errmap.New(http.StatusNotFound, "Document not found")
	}
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID+"/chunks")
		return
	}
	attached, err := d.chunkAttachments(r, bankID, res.Items...)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID+"/chunks")
		return
	}
	resp := apiresp.ListChunksResponse{Items: make([]apiresp.ChunkResponse, len(res.Items)), Total: int(res.Total),
		Limit: int(limit), Offset: int(offset.Int64())}
	for i, c := range res.Items {
		resp.Items[i] = chunkResp(c, attached)
	}
	writeModel(w, resp)
}

func (d documentRoutes) chunk(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	chunkID, _ := b.Values["chunk_id"].(string)
	c, err := d.svc.GetChunk(r.Context(), RequestContext(r), chunkID)
	if err == nil && c == nil {
		err = errmap.New(http.StatusNotFound, "Chunk not found")
	}
	if err != nil {
		WriteError(w, err, "/v1/default/chunks/"+chunkID)
		return
	}
	attached, err := d.chunkAttachments(r, c.BankID, *c)
	if err != nil {
		WriteError(w, err, "/v1/default/chunks/"+chunkID)
		return
	}
	writeModel(w, chunkResp(*c, attached))
}

func idSample(s documents.IDSample) apiresp.ObservationIdSample {
	return apiresp.ObservationIdSample{Count: int(s.Count), IDs: s.IDs}
}

func (d documentRoutes) history(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	documentID, _ := b.Values["document_id"].(string)
	limit, offset := docInt(b.Values["limit"], 100), docOffset(b.Values["offset"])
	h, err := d.svc.History(r.Context(), RequestContext(r), bankID, documentID, limit, offset)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/documents/"+documentID+"/history")
		return
	}
	resp := apiresp.DocumentHistoryResponse{DocumentID: h.DocumentID, Total: int(h.Total), Limit: int(limit),
		Offset: int(offset.Int64()), Items: make([]apiresp.DocumentEvent, len(h.Items))}
	for i, e := range h.Items {
		resp.Items[i] = apiresp.DocumentEvent{DocumentID: e.DocumentID, Kind: apiresp.DocumentEventKind(e.Kind),
			CreatedAt: apiresp.PydanticTime{Time: e.CreatedAt, Naive: e.Naive}, OperationID: e.OperationID,
			FactID: e.FactID, FactsAdded: int(e.FactsAdded), FactsRemoved: int(e.FactsRemoved),
			ObservationsCreated: idSample(e.Created), ObservationsUpdated: idSample(e.Updated),
			ObservationsRemoved: idSample(e.Removed)}
	}
	writeModel(w, resp)
}
