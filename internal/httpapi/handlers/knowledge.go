package handlers

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/admission"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/bankconfig"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/markitdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func init() { registrars = append(registrars, (*Server).registerKnowledge) }

const (
	knowledgePath = "/v1/default/knowledge-banks"
	// traceSnippetChars is how much of a passage's own text a trace shows.
	traceSnippetChars = 200
)

type knowledgeRoutes struct {
	s         *Server
	svc       *knowledge.Service
	admission *admission.Controller
}

func (s *Server) registerKnowledge() error {
	st := &s.d.Config.Static
	k := &knowledgeRoutes{s: s, svc: s.knowledge, admission: admission.FromConfig(st)}
	dependency := func(call string, _ map[string]any) error {
		switch {
		case call == "hindsight_api.knowledge.routes._require_enabled" && (!st.EnableKB || k.svc == nil):
			return errmap.New(http.StatusNotFound, "Not Found")
		case call == "hindsight_api.knowledge.routes._require_config_writes" && !st.EnableBankConfigAPI:
			return errmap.New(http.StatusNotFound, "Bank configuration API is disabled. Set HINDSIGHT_API_ENABLE_BANK_CONFIG_API=true to re-enable.")
		}
		return nil
	}
	const get, post, del = http.MethodGet, http.MethodPost, http.MethodDelete
	for _, r := range []struct {
		method, path string
		h            func(w http.ResponseWriter, r *http.Request, b *binding.Bound) error
	}{
		{post, "", k.createBank},
		{get, "", k.listBanks},
		{get, "/{bank_id}", k.getBank},
		{del, "/{bank_id}", k.deleteBank},
		{get, "/{bank_id}/config", k.getConfig},
		{http.MethodPatch, "/{bank_id}/config", k.updateConfig},
		{del, "/{bank_id}/config", k.resetConfig},
		{get, "/{bank_id}/stats/timeseries", k.timeseries},
		{post, "/{bank_id}/files/ingest", k.ingestFiles},
		{post, "/{bank_id}/ingest", k.ingestTexts},
		{get, "/{bank_id}/documents", k.listDocuments},
		{get, "/{bank_id}/documents/{document_id:path}/file", k.getFile},
		{get, "/{bank_id}/documents/{document_id:path}/passages/{index}/media", k.getPassageMedia},
		{get, "/{bank_id}/documents/{document_id:path}", k.getDocument},
		{del, "/{bank_id}/documents/{document_id:path}", k.deleteDocument},
		{get, "/{bank_id}/operations", k.listOperations},
		{get, "/{bank_id}/operations/{operation_id}", k.getOperation},
		{del, "/{bank_id}/operations/{operation_id}", k.cancelOperation},
		{post, "/{bank_id}/operations/{operation_id}/retry", k.retryOperation},
		{del, "/{bank_id}/operations/{operation_id}/delete", k.deleteOperation},
		{get, "/{bank_id}/tags", k.listTags},
		{post, "/{bank_id}/search", k.search},
	} {
		opts := binding.Options{Dependency: dependency, Spool: strings.HasSuffix(r.path, "/files/ingest")}
		err := s.handleOptions(r.method, knowledgePath+r.path, opts, func(w http.ResponseWriter, req *http.Request, b *binding.Bound) {
			if err := r.h(w, req, b); err != nil {
				writeKnowledgeError(w, err)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// writeKnowledgeError answers as the original's _http_error; what it does not name escapes the route.
func writeKnowledgeError(w http.ResponseWriter, err error) {
	var he *errmap.HTTPError
	var ke *knowledge.Error
	var refused *engine.ErrValidation
	var ae *apikey.AuthenticationError
	switch {
	case errors.As(err, &he):
	case errmap.StoreUnavailable(err) != nil:
		he = errmap.StoreUnavailable(err)
	case errors.As(err, &ke):
		he = errmap.New(ke.Status, ke.Msg)
	case errors.As(err, &refused):
		he = errmap.New(refused.Status, refused.Reason)
	case errors.As(err, &ae):
		he = errmap.New(http.StatusUnauthorized, ae.Error())
	case knowledge.IsValueError(err):
		he = errmap.New(http.StatusBadRequest, pyerrors.Str(err))
	case knowledge.IsUpstreamError(err):
		he = errmap.New(http.StatusServiceUnavailable, "knowledge embedder unavailable: "+pyerrors.Str(err))
	case knowledge.IsTimeout(err):
		he = errmap.New(http.StatusServiceUnavailable, "timed out waiting for the embedder or the database")
	default:
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.Write(w, he)
}

func pathValue(b *binding.Bound, name string) string {
	v, _ := b.Values[name].(string)
	return v
}

func optionalString(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// queryInt is an int parameter. One past a bigint is a plain 500, as asyncpg's refusal of it is in the original.
func queryInt(b *binding.Bound, name string) (int, error) {
	n := bigValue(b.Values[name])
	if !n.IsInt64() {
		return 0, fmt.Errorf("%s: %s (value out of int64 range)", name, n)
	}
	return int(n.Int64()), nil
}

func paging(b *binding.Bound) (limit, offset int, err error) {
	if limit, err = queryInt(b, "limit"); err == nil {
		offset, err = queryInt(b, "offset")
	}
	return limit, offset, err
}

func pydanticTime(t *time.Time) *apiresp.PydanticTime {
	if t == nil {
		return nil
	}
	return &apiresp.PydanticTime{Time: t.UTC()}
}

func knowledgeBank(i *knowledge.BankInfo) apiresp.KnowledgeBankResponse {
	st := i.Stats
	out := apiresp.KnowledgeBankResponse{
		BankID: i.BankID, CreatedAt: pydanticTime(i.CreatedAt), DocumentCount: st.DocumentCount, PassageCount: st.PassageCount,
		ReadyCount: st.ReadyCount, PendingCount: st.PendingCount, FailedCount: st.FailedCount, LastDocumentAt: pydanticTime(st.LastDocumentAt),
	}
	types := make([]string, 0, len(st.ByMediaType))
	for t := range st.ByMediaType {
		types = append(types, t)
	}
	slices.Sort(types)
	for _, t := range types {
		out.DocumentsByMediaType.Set(t, st.ByMediaType[t])
	}
	return out
}

func writeKnowledgeBank(w http.ResponseWriter, info *knowledge.BankInfo, err error) error {
	if err == nil {
		writeModel(w, knowledgeBank(info))
	}
	return err
}

func (k *knowledgeRoutes) createBank(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	m, _ := b.Model("body")
	bankID, _ := fileField(m, "bank_id").(string)
	info, err := k.svc.CreateBank(r.Context(), RequestContext(r), bankID)
	return writeKnowledgeBank(w, info, err)
}

func (k *knowledgeRoutes) getBank(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	info, err := k.svc.GetBank(r.Context(), RequestContext(r), pathValue(b, "bank_id"))
	return writeKnowledgeBank(w, info, err)
}

func (k *knowledgeRoutes) listBanks(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	limit, offset, err := paging(b)
	if err != nil {
		return err
	}
	page, err := k.svc.ListBanks(r.Context(), RequestContext(r), limit, offset, optionalString(b.Values["q"]))
	if err != nil {
		return err
	}
	writeModel(w, knowledgeBankList(page, limit, offset))
	return nil
}

func knowledgeBankList(page *knowledge.BankPage, limit, offset int) apiresp.KnowledgeBankListResponse {
	out := apiresp.KnowledgeBankListResponse{Total: page.Total, Limit: limit, Offset: offset}
	for i := range page.Banks {
		out.Banks = append(out.Banks, knowledgeBank(&page.Banks[i]))
	}
	return out
}

func writeDeleted(w http.ResponseWriter, err error) error {
	if err == nil {
		writeModel(w, apiresp.KnowledgeDeletedResponse{Deleted: true})
	}
	return err
}

func (k *knowledgeRoutes) deleteBank(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	return writeDeleted(w, k.svc.DeleteBank(r.Context(), RequestContext(r), pathValue(b, "bank_id")))
}

func mediaTypes(types []kb.MediaType) []string {
	out := make([]string, len(types))
	for i, t := range types {
		out[i] = string(t)
	}
	return out
}

// writeKnowledgeConfig leaves out the settings the bank does not override.
func writeKnowledgeConfig(w http.ResponseWriter, c *knowledge.Config, err error) error {
	if err != nil {
		return err
	}
	st := c.Settings
	config := apiresp.KnowledgeBankSettings{
		TextPassageTokens: st.TextPassageTokens, PdfPagePixels: st.PDFPagePixels, PdfBands: st.PDFBands, ImageTokens: st.ImageTokens,
		AudioWindowSeconds: st.AudioWindowSeconds, VideoWindowSeconds: st.VideoWindowSeconds, MediaOverlapSeconds: st.MediaOverlapSeconds,
		MaxMediaSeconds: st.MaxMediaSeconds, MaxPdfPages: st.MaxPDFPages, DisabledMediaTypes: mediaTypes(st.DisabledMediaTypes),
	}
	raw, err := config.AppendJSON(nil)
	if err != nil {
		return err
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return err
	}
	body := pyjson.NewOrderedMap()
	body.Set("bank_id", c.BankID)
	body.Set("config", v)
	overrides := pyjson.NewOrderedMap()
	for key, value := range bankconfig.ToStored(c.Overrides).All() {
		overrides.Set(strings.TrimPrefix(key, bankconfig.StoredPrefix), value)
	}
	body.Set("overrides", overrides)
	errmap.WriteJSON(w, http.StatusOK, body)
	return nil
}

func (k *knowledgeRoutes) getConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	c, err := k.svc.GetConfig(r.Context(), RequestContext(r), pathValue(b, "bank_id"))
	return writeKnowledgeConfig(w, c, err)
}

func (k *knowledgeRoutes) updateConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	m, _ := b.Model("body")
	updates, _ := fileField(m, "updates").(*pyjson.OrderedMap)
	c, err := k.svc.UpdateConfig(r.Context(), RequestContext(r), pathValue(b, "bank_id"), updates)
	return writeKnowledgeConfig(w, c, err)
}

func (k *knowledgeRoutes) resetConfig(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	c, err := k.svc.ResetConfig(r.Context(), RequestContext(r), pathValue(b, "bank_id"))
	return writeKnowledgeConfig(w, c, err)
}

func (k *knowledgeRoutes) timeseries(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	bankID, period := pathValue(b, "bank_id"), pathValue(b, "period")
	days := map[string]int{"1d": 1, "7d": 7, "30d": 30, "90d": 90}[period]
	trunc := "day"
	if period == "1d" {
		trunc = "hour"
	}
	buckets, err := k.svc.Timeseries(r.Context(), RequestContext(r), bankID, days, trunc, optionalString(b.Values["media_type"]))
	if err != nil {
		return err
	}
	resp := apiresp.KnowledgeTimeseriesResponse{BankID: bankID, Period: period, Trunc: trunc}
	for _, x := range buckets {
		resp.Buckets = append(resp.Buckets, apiresp.KnowledgeTimeseriesBucket{Time: *pydanticTime(&x.Time), Documents: x.Documents, Passages: x.Passages})
	}
	writeModel(w, resp)
	return nil
}

// uploadType is the upload's type; a generic one is guessed from the file name.
func uploadType(u *binding.Upload) string {
	declared, _, _ := strings.Cut(u.ContentType, ";")
	if declared = pyfmt.Strip(declared); declared != "" && declared != "application/octet-stream" {
		return declared
	}
	if guessed := markitdown.GuessType(u.Filename); guessed != "" {
		return guessed
	}
	return "application/octet-stream"
}

// fileOptions are the entries of the "request" form field, one per file or none.
func fileOptions(text string) ([]any, error) {
	if text == "" {
		return nil, nil
	}
	refuse := func(why string) error {
		return errmap.New(http.StatusBadRequest, "invalid 'request' field: "+why)
	}
	in, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, refuse(err.Error())
	}
	out, err := binding.Validate(binding.Definition(binding.KnowledgeIngestFilesOptions), in)
	var ve *binding.ValidationError
	if errors.As(err, &ve) {
		lines := make([]pyerrors.LineError, len(ve.Errors))
		for i, d := range ve.Errors {
			lines[i] = pyerrors.LineError{Loc: d.Loc, Type: d.Type, Msg: d.Msg, Input: pyval.ToFmt(d.Input)}
		}
		return nil, refuse((&pyerrors.ValidationError{Title: "KnowledgeIngestFilesOptions", Errors: lines}).Error())
	}
	if err != nil {
		return nil, err
	}
	m, _ := out.(*binding.Model)
	files, _ := fileField(m, "files").([]any)
	return files, nil
}

func ingestItem(m *binding.Model) *knowledge.Item {
	item := &knowledge.Item{Tags: []string{}}
	if m != nil {
		item.DocumentID, item.Strategy = optionalString(fileField(m, "document_id")), optionalString(fileField(m, "strategy"))
		item.Tags = append(item.Tags, stringList(fileField(m, "tags"))...)
	}
	return item
}

func ingestResponse(res *knowledge.IngestResult) apiresp.KnowledgeIngestResponse {
	return apiresp.KnowledgeIngestResponse{DocumentIDs: res.DocumentIDs, OperationIDs: slices.Repeat([]string{res.OperationID}, res.Queued),
		UnchangedDocumentIDs: res.UnchangedDocumentIDs}
}

func (k *knowledgeRoutes) ingestFiles(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	options, err := fileOptions(pathValue(b, "options"))
	if err != nil {
		return err
	}
	files, _ := b.Values["files"].([]any)
	if len(options) > 0 && len(options) != len(files) {
		return errmap.New(http.StatusBadRequest, "'request.files' must have one entry per file")
	}
	items := make([]*knowledge.Item, len(files))
	for i, f := range files {
		u, _ := f.(*binding.Upload)
		var m *binding.Model
		if len(options) > 0 {
			m, _ = options[i].(*binding.Model)
		}
		items[i] = ingestItem(m)
		items[i].Data, items[i].Upload, items[i].Filename, items[i].ContentType = u.Data, true, &u.Filename, uploadType(u)
	}
	res, err := k.svc.Ingest(r.Context(), RequestContext(r), pathValue(b, "bank_id"), items, false)
	if err != nil {
		return err
	}
	writeModelStatus(w, http.StatusAccepted, ingestResponse(res))
	return nil
}

func (k *knowledgeRoutes) ingestTexts(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	body, _ := b.Model("body")
	list, _ := fileField(body, "items").([]any)
	queued, _ := fileField(body, "async_").(bool)
	items := make([]*knowledge.Item, len(list))
	for i, x := range list {
		m, _ := x.(*binding.Model)
		text, _ := fileField(m, "text").(string)
		items[i] = ingestItem(m)
		items[i].Data, items[i].Filename, items[i].ContentType = []byte(text), optionalString(fileField(m, "filename")), "text/markdown"
	}
	res, err := k.svc.Ingest(r.Context(), RequestContext(r), pathValue(b, "bank_id"), items, !queued)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if queued {
		status = http.StatusAccepted
	}
	writeModelStatus(w, status, ingestResponse(res))
	return nil
}

func documentURL(bankID, documentID string) string {
	return knowledgePath + "/" + pyQuote(bankID) + "/documents/" + pyQuote(documentID)
}

func knowledgeDocument(bankID string, d *kb.Document) apiresp.KnowledgeDocumentResponse {
	return apiresp.KnowledgeDocumentResponse{
		DocumentID: d.ID, Filename: d.Filename, ContentType: d.ContentType, MediaType: string(d.MediaType), SizeBytes: int(d.SizeBytes),
		Status: string(d.Status), Error: d.Error, PassageCount: d.PassageCount, Tags: d.Tags, CreatedAt: pydanticTime(d.CreatedAt),
		UpdatedAt: pydanticTime(d.UpdatedAt), DocumentURL: documentURL(bankID, d.ID) + "/file", HasOriginal: d.StorageKey != nil,
		SourceDocumentID: d.SourceDocumentID,
	}
}

func knowledgePassage(bankID string, d *kb.Document, p *kb.Passage) apiresp.KnowledgePassageResponse {
	out := apiresp.KnowledgePassageResponse{Index: p.Index, MediaType: string(d.MediaType), Text: p.Text, Page: p.Page, StartMs: p.StartMS,
		EndMs: p.EndMS, ViewOf: p.ViewOf}
	if p.MediaKey != nil && *p.MediaKey != "" {
		u := documentURL(bankID, d.ID) + "/passages/" + strconv.Itoa(p.Index) + "/media"
		out.PassageURL = &u
	}
	return out
}

func (k *knowledgeRoutes) listDocuments(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	bankID := pathValue(b, "bank_id")
	limit, offset, err := paging(b)
	if err != nil {
		return err
	}
	page, err := k.svc.ListDocuments(r.Context(), RequestContext(r), bankID, kb.DocumentFilter{Limit: limit, Offset: offset,
		Query: optionalString(b.Values["q"]), Status: optionalString(b.Values["status"]), MediaType: optionalString(b.Values["media_type"]),
		Tags: stringList(b.Values["tags"])})
	if err != nil {
		return err
	}
	writeModel(w, knowledgeDocumentList(bankID, &page))
	return nil
}

func knowledgeDocumentList(bankID string, page *kb.DocumentPage) apiresp.KnowledgeDocumentListResponse {
	out := apiresp.KnowledgeDocumentListResponse{Total: page.Total}
	for i := range page.Documents {
		out.Documents = append(out.Documents, knowledgeDocument(bankID, &page.Documents[i]))
	}
	return out
}

func (k *knowledgeRoutes) getDocument(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	bankID := pathValue(b, "bank_id")
	d, passages, err := k.svc.GetDocument(r.Context(), RequestContext(r), bankID, pathValue(b, "document_id"))
	if err != nil {
		return err
	}
	writeModel(w, knowledgeDocumentDetail(bankID, &d, passages))
	return nil
}

func knowledgeDocumentDetail(bankID string, d *kb.Document, passages []kb.Passage) apiresp.KnowledgeDocumentDetailResponse {
	x := knowledgeDocument(bankID, d)
	out := apiresp.KnowledgeDocumentDetailResponse{
		DocumentID: x.DocumentID, Filename: x.Filename, ContentType: x.ContentType, MediaType: x.MediaType, SizeBytes: x.SizeBytes,
		Status: x.Status, Error: x.Error, PassageCount: x.PassageCount, Tags: x.Tags, CreatedAt: x.CreatedAt, UpdatedAt: x.UpdatedAt,
		DocumentURL: x.DocumentURL, HasOriginal: x.HasOriginal, SourceDocumentID: x.SourceDocumentID,
	}
	for i := range passages {
		out.Passages = append(out.Passages, knowledgePassage(bankID, d, &passages[i]))
	}
	return out
}

func (k *knowledgeRoutes) deleteDocument(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	return writeDeleted(w, k.svc.DeleteDocument(r.Context(), RequestContext(r), pathValue(b, "bank_id"), pathValue(b, "document_id")))
}

// startedWriter tells whether anything was sent, after which an error can only cut the connection.
type startedWriter struct {
	io.Writer
	started bool
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.started = true
	return w.Writer.Write(p)
}

func (k *knowledgeRoutes) stream(w http.ResponseWriter, f *knowledge.OpenedFile, header, value string) error {
	contentType := f.ContentType
	if strings.HasPrefix(contentType, "text/") && !strings.Contains(strings.ToLower(contentType), "charset=") {
		contentType += "; charset=utf-8"
	}
	h := w.Header()
	h.Set("Content-Type", contentType)
	if value != "" {
		h.Set(header, value)
	}
	out := &startedWriter{Writer: w}
	err := k.svc.Files.CopyTo(f.Ctx, f.Key, out)
	if err != nil && out.started {
		slog.Error("Failed to stream "+f.Key, "error", err)
		panic(http.ErrAbortHandler)
	}
	if err != nil {
		h.Del(header)
	}
	return err
}

func (k *knowledgeRoutes) getFile(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	f, err := k.svc.OpenFile(r.Context(), RequestContext(r), pathValue(b, "bank_id"), pathValue(b, "document_id"))
	if err != nil {
		return err
	}
	disposition := ""
	if f.Filename != nil && *f.Filename != "" {
		disposition = contentDisposition("inline", *f.Filename)
	}
	return k.stream(w, f, "Content-Disposition", disposition)
}

func (k *knowledgeRoutes) getPassageMedia(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	index, err := queryInt(b, "index")
	if err != nil {
		return err
	}
	f, err := k.svc.OpenPassageMedia(r.Context(), RequestContext(r), pathValue(b, "bank_id"), pathValue(b, "document_id"), index)
	if err != nil {
		return err
	}
	return k.stream(w, f, "Cache-Control", "private, max-age=3600")
}

func (k *knowledgeRoutes) listOperations(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	bankID, o := pathValue(b, "bank_id"), operationsQuery(b)
	total, ops, err := k.svc.ListOperations(r.Context(), RequestContext(r), bankID, o)
	if err != nil {
		return err
	}
	writeModel(w, operationsList(bankID, o, total, ops))
	return nil
}

func (k *knowledgeRoutes) getOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	id, ok := operationID(w, b)
	if !ok {
		return nil
	}
	include, _ := b.Values["include_payload"].(bool)
	st, err := k.svc.GetOperation(r.Context(), RequestContext(r), pathValue(b, "bank_id"), id, include)
	if err != nil {
		return err
	}
	writeModel(w, operationStatus(st))
	return nil
}

func (k *knowledgeRoutes) change(w http.ResponseWriter, r *http.Request, b *binding.Bound,
	call func(ctx context.Context, rc *engine.RequestContext, bankID, operationID string) (string, error),
	answer func(message, id string) apiresp.Appender) error {
	id, ok := operationID(w, b)
	if !ok {
		return nil
	}
	message, err := call(r.Context(), RequestContext(r), pathValue(b, "bank_id"), id)
	if err != nil {
		return err
	}
	writeModel(w, answer(message, id))
	return nil
}

func (k *knowledgeRoutes) cancelOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	return k.change(w, r, b, k.svc.CancelOperation, func(message, id string) apiresp.Appender {
		return apiresp.CancelOperationResponse{Success: true, Message: message, OperationID: id}
	})
}

func (k *knowledgeRoutes) retryOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	return k.change(w, r, b, k.svc.RetryOperation, func(message, id string) apiresp.Appender {
		return apiresp.RetryOperationResponse{Success: true, Message: message, OperationID: id}
	})
}

func (k *knowledgeRoutes) deleteOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	return k.change(w, r, b, k.svc.DeleteOperation, func(message, id string) apiresp.Appender {
		return apiresp.DeleteOperationResponse{Success: true, Message: message, OperationID: id}
	})
}

func (k *knowledgeRoutes) listTags(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	limit, offset, err := paging(b)
	if err != nil {
		return err
	}
	page, err := k.svc.ListTags(r.Context(), RequestContext(r), pathValue(b, "bank_id"), optionalString(b.Values["q"]), limit, offset)
	if err != nil {
		return err
	}
	writeModel(w, knowledgeTagList(&page, limit, offset))
	return nil
}

func knowledgeTagList(page *kb.TagPage, limit, offset int) apiresp.KnowledgeTagsResponse {
	out := apiresp.KnowledgeTagsResponse{Total: page.Total, Limit: limit, Offset: offset}
	for _, t := range page.Tags {
		out.Items = append(out.Items, apiresp.KnowledgeTagItem{Tag: t.Tag, Count: t.Documents})
	}
	return out
}

// base64Field is base64.b64decode(value, validate=True) of a body field, nil when it is empty.
func base64Field(m *binding.Model, name string) ([]byte, error) {
	text, _ := fileField(m, name).(string)
	if text == "" {
		return nil, nil
	}
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil || strings.ContainsAny(text, "\r\n") {
		return nil, errmap.New(http.StatusBadRequest, name+" must be base64")
	}
	return data, nil
}

func searchRequest(m *binding.Model) (req knowledge.SearchRequest, err error) {
	if req.QueryImage, err = base64Field(m, "query_image"); err != nil {
		return req, err
	}
	if req.QueryVideo, err = base64Field(m, "query_video"); err != nil {
		return req, err
	}
	req.Query = optionalString(fileField(m, "query"))
	req.Budget, _ = fileField(m, "budget").(string)
	maxTokens, _ := fileField(m, "max_tokens").(int64)
	req.MaxTokens = int(maxTokens)
	if on, ok := fileField(m, "enable_reranking").(bool); ok {
		req.EnableReranking = &on
	}
	match, _ := fileField(m, "tags_match").(string)
	req.Filters = kb.Filters{Tags: stringList(fileField(m, "tags")), TagsMatch: tags.Match(match),
		DocumentIDs: stringList(fileField(m, "document_ids")), MediaTypes: stringList(fileField(m, "media_types"))}
	if len(req.Filters.MediaTypes) == 0 {
		req.Filters.MediaTypes = nil
	}
	if fileField(m, "tag_groups") != nil {
		raw, _ := m.Dump().Get("tag_groups")
		req.Filters.TagGroups, err = tags.ParseGroups(raw)
	}
	return req, err
}

func (k *knowledgeRoutes) search(w http.ResponseWriter, r *http.Request, b *binding.Bound) error {
	release, err := k.admission.Admit(r.Context(), admission.KBSearch, true)
	if err != nil {
		return err
	}
	defer release()
	bankID := pathValue(b, "bank_id")
	m, _ := b.Model("body")
	req, err := searchRequest(m)
	if err != nil {
		return err
	}
	var trace *knowledge.SearchTrace
	if on, _ := fileField(m, "trace").(bool); on {
		trace = &knowledge.SearchTrace{}
	}
	items, err := k.svc.Search(r.Context(), RequestContext(r), bankID, req, trace)
	if err != nil {
		if r.Context().Err() != nil {
			slog.Info("[KB_SEARCH CANCELLED] bank=" + bankID + " reason=client disconnected")
			return errmap.New(499, "client disconnected")
		}
		return err
	}
	resp := apiresp.KnowledgeSearchResponse{}
	for _, item := range items {
		resp.Results = append(resp.Results, searchResult(bankID, item))
	}
	if trace != nil {
		resp.Trace = searchTrace(&req, trace, items)
	}
	writeModel(w, resp)
	return nil
}

func searchResult(bankID string, item *knowledge.ResultItem) apiresp.KnowledgeSearchResult {
	d := &item.Hit.Document
	p := knowledgePassage(bankID, d, &item.Hit.Passage)
	if item.Context != nil {
		p.Text = item.Context
	}
	return apiresp.KnowledgeSearchResult{
		Index: p.Index, MediaType: p.MediaType, Text: p.Text, Page: p.Page, StartMs: p.StartMs, EndMs: p.EndMs, PassageURL: p.PassageURL,
		ViewOf: p.ViewOf, DocumentID: d.ID, Filename: d.Filename, Tags: d.Tags, DocumentURL: documentURL(bankID, d.ID) + "/file",
	}
}

func searchTrace(req *knowledge.SearchRequest, t *knowledge.SearchTrace, items []*knowledge.ResultItem) *apiresp.KnowledgeSearchTrace {
	refOf := func(h *kb.SearchHit) kb.PassageRef {
		return kb.PassageRef{DocumentID: h.Document.ID, Index: h.Passage.Index}
	}
	scored := t.Store.Scored
	if len(scored) == 0 {
		for _, h := range t.Hits {
			scored = append(scored, *h.Hit)
		}
	}
	rankOf, resultRank, outcomeOf := map[kb.PassageRef]int{}, map[kb.PassageRef]int{}, map[kb.PassageRef]knowledge.TracedHit{}
	for i := range scored {
		rankOf[refOf(&scored[i])] = i + 1
	}
	for i, item := range items {
		resultRank[refOf(item.Hit)] = i + 1
	}
	for _, h := range t.Hits {
		outcomeOf[refOf(h.Hit)] = h
	}
	rank := func(ranks map[kb.PassageRef]int, h *kb.SearchHit) *int {
		if h == nil {
			return nil
		}
		if n, ok := ranks[refOf(h)]; ok {
			return &n
		}
		return nil
	}
	out := &apiresp.KnowledgeSearchTrace{Budget: req.Budget, Depth: len(t.Hits), MaxTokens: req.MaxTokens, TokensUsed: t.TokensUsed,
		Candidates: t.Store.Candidates, KeywordWeight: apiresp.Float(t.Store.KeywordWeight)}
	for _, x := range t.Store.KeywordTerms {
		out.KeywordTerms.Set(x.Term, apiresp.Float(x.IDF))
	}
	for _, p := range t.Phases {
		ms, _ := pyfmt.RoundDigits(p.Seconds*1000, 1)
		out.TimingsMs.Set(p.Name, apiresp.Float(ms))
	}
	for _, name := range []string{"vector", "extra_vectors", "keyword", "document"} {
		if len(t.Store.Arms[name]) == 0 {
			continue
		}
		arm := apiresp.KnowledgeTraceArm{Name: name}
		for _, a := range t.Store.Arms[name] {
			arm.Results = append(arm.Results, apiresp.KnowledgeTraceArmHit{DocumentID: a.DocumentID, Index: a.Index, Score: apiresp.Float(a.Score)})
		}
		out.CandidateSearches = append(out.CandidateSearches, arm)
	}
	for i := range scored {
		h := &scored[i]
		traced, known := outcomeOf[refOf(h)]
		hit := traceHit(h)
		hit.Rank, hit.Outcome, hit.ResultRank, hit.MergedIntoRank = i+1, "below_depth", rank(resultRank, h), rank(rankOf, traced.MergedInto)
		if known {
			hit.Outcome = traced.Outcome
		}
		out.Hits = append(out.Hits, hit)
	}
	for _, st := range t.BudgetSteps {
		out.BudgetSteps = append(out.BudgetSteps, apiresp.KnowledgeTraceBudgetStep{Action: st.Action, Rank: rankOf[refOf(st.Hit)],
			DocumentID: st.Hit.Document.ID, First: st.First, Last: st.Last, Tokens: st.Tokens, Total: st.Total, IntoRank: rank(rankOf, st.Into)})
	}
	return out
}

func traceHit(h *kb.SearchHit) apiresp.KnowledgeSearchTraceHit {
	p, score := &h.Passage, apiresp.Float(h.Score)
	out := apiresp.KnowledgeSearchTraceHit{DocumentID: h.Document.ID, Filename: h.Document.Filename, Index: p.Index,
		MediaType: string(h.Document.MediaType), Page: p.Page, StartMs: p.StartMS, EndMs: p.EndMS, Score: score,
		Similarity: score, PassageScore: score, WithDocument: score}
	if p.Text != nil && *p.Text != "" {
		snippet := pyfmt.Slice(*p.Text, 0, traceSnippetChars)
		out.Snippet = &snippet
	}
	if x := h.Explain; x != nil {
		out.FoundBy, out.Similarity, out.PassageScore = x.FoundBy, apiresp.Float(x.Similarity), apiresp.Float(x.PassageScore)
		out.WithDocument, out.Keyword = apiresp.Float(x.WithDocument), apiresp.Float(x.Keyword)
		roles := make([]string, 0, len(x.Roles))
		for role := range x.Roles {
			roles = append(roles, role)
		}
		slices.Sort(roles)
		for _, last := range []bool{false, true} { // the store adds the sentence role after the others
			for _, role := range roles {
				if (role == "sentence") == last {
					out.Roles.Set(role, apiresp.Float(x.Roles[role]))
				}
			}
		}
	}
	return out
}
