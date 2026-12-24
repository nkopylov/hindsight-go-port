package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/transfer"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

func init() { registrars = append(registrars, (*Server).registerTransfer) }

// transferRoute answers with the submitted operation's id.
type transferRoute func(r *http.Request, b *binding.Bound, bankID string) (string, error)

// Transfer is the server's export and import service; nil without a database.
func (s *Server) Transfer() *transfer.Service {
	if s.retain == nil {
		return nil
	}
	return &transfer.Service{Engine: s.d.Engine, Banks: s.banks, Pipeline: s.retain.rt.Pipeline, Retain: s.retain.svc}
}

func (s *Server) registerTransfer() error {
	if s.banks == nil {
		return nil
	}
	t := s.Transfer()
	st := &s.d.Config.Static
	export, imports := st.EnableDocumentExportAPI, st.EnableDocumentImportAPI
	const bank = "/v1/default/banks/{bank_id}"
	for _, rt := range []struct {
		path     string
		enabled  bool
		disabled string
		submit   transferRoute
	}{
		{bank + "/document-transfer/export", export, "Document export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable.",
			func(r *http.Request, b *binding.Bound, bankID string) (string, error) {
				if err := s.requireBank(r, bankID, "export documents"); err != nil {
					return "", err
				}
				return t.SubmitExportDocuments(r.Context(), RequestContext(r), bankID, documentIDs(b), flag(b, "include_observations"), flag(b, "include_knowledge_base"))
			}},
		{bank + "/document-transfer", imports, "Document import API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true to enable.",
			func(r *http.Request, b *binding.Bound, bankID string) (string, error) {
				onConflict := text(b, "on_conflict")
				if !validConflict(onConflict) {
					return "", badRequest("Invalid on_conflict '" + onConflict + "' (expected skip|replace|new-id)")
				}
				return t.SubmitImportDocuments(r.Context(), RequestContext(r), bankID, uploadedFile(b), onConflict)
			}},
		{bank + "/transfer/export", export, "Bank export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable.",
			func(r *http.Request, b *binding.Bound, bankID string) (string, error) {
				scope := scopeOf(b)
				if scope == (transfer.Scope{}) {
					return "", badRequest("Nothing to export: set at least one of include_data, include_bank_config, include_history")
				}
				if err := s.requireBank(r, bankID, "export the bank"); err != nil {
					return "", err
				}
				docs := documentIDs(b)
				if len(docs) == 0 {
					return t.SubmitExportBank(r.Context(), RequestContext(r), bankID, scope)
				}
				if scope.BankConfig || scope.History {
					return "", badRequest("include_bank_config and include_history are only supported for a whole-bank export (omit document_id)")
				}
				return t.SubmitExportDocuments(r.Context(), RequestContext(r), bankID, docs, false, false)
			}},
		{bank + "/transfer/import", imports, "Bank import API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true to enable.",
			func(r *http.Request, b *binding.Bound, bankID string) (string, error) {
				return importTransfer(t, r, b, bankID)
			}},
		{bank + "/clone", export && imports,
			"Bank clone API is disabled. It requires both HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API and HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API.",
			func(r *http.Request, b *binding.Bound, bankID string) (string, error) {
				scope := scopeOf(b)
				if scope == (transfer.Scope{}) {
					return "", badRequest("Nothing to clone: set at least one of include_data, include_bank_config, include_history")
				}
				if err := s.requireBank(r, bankID, "clone the bank"); err != nil {
					return "", err
				}
				return t.SubmitCloneBank(r.Context(), RequestContext(r), bankID, text(b, "target_bank_id"), scope)
			}},
	} {
		opts := binding.Options{Spool: strings.HasSuffix(rt.path, "/document-transfer") || strings.HasSuffix(rt.path, "/import")}
		if err := s.handleOptions(http.MethodPost, rt.path, opts, func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
			if !rt.enabled {
				errmap.Write(w, errmap.New(http.StatusNotFound, rt.disabled))
				return
			}
			bankID := text(b, "bank_id")
			id, err := rt.submit(r, b, bankID)
			if err != nil {
				WriteError(w, err, "POST "+strings.Replace(rt.path, "{bank_id}", bankID, 1))
				return
			}
			// The three submit responses have one shape.
			body, err := apiresp.Marshal(apiresp.BankTransferSubmitResponse{OperationID: id, Status: "pending"})
			if err != nil {
				errmap.WriteEscaped(w, err)
				return
			}
			errmap.WriteBody(w, http.StatusAccepted, "application/json", body)
		}); err != nil {
			return err
		}
	}
	return s.Handle(http.MethodGet, "/v1/default/files/download/{key:path}", func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		if !export {
			errmap.Write(w, errmap.New(http.StatusNotFound, "Document export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable."))
			return
		}
		key := text(b, "key")
		if err := s.downloadFile(w, r, key); err != nil {
			WriteError(w, err, "GET /v1/default/files/download/"+key)
		}
	})
}

func text(b *binding.Bound, name string) string { v, _ := b.Values[name].(string); return v }

func flag(b *binding.Bound, name string) bool { v, _ := b.Values[name].(bool); return v }

func uploadedFile(b *binding.Bound) []byte {
	if f, ok := b.Values["file"].(*binding.Upload); ok {
		return f.Data
	}
	return nil
}

func badRequest(msg string) error { return errmap.New(http.StatusBadRequest, msg) }

func validConflict(s string) bool { return slices.Contains([]string{"skip", "replace", "new-id"}, s) }

func scopeOf(b *binding.Bound) transfer.Scope {
	return transfer.Scope{Data: flag(b, "include_data"), BankConfig: flag(b, "include_bank_config"), History: flag(b, "include_history")}
}

func documentIDs(b *binding.Bound) []string {
	l, _ := b.Values["document_id"].([]any)
	out := make([]string, len(l))
	for i, v := range l {
		out[i], _ = v.(string)
	}
	return out
}

func (s *Server) requireBank(r *http.Request, bankID, what string) error {
	rc := RequestContext(r)
	ctx, err := s.d.Engine.BankWide(r.Context(), rc, what, bankID, plugin.GetBankProfile)
	if err != nil {
		return err
	}
	p, err := s.banks.GetProfile(engine.Authorized(ctx), rc, bankID)
	if err == nil && p == nil {
		err = errmap.New(http.StatusNotFound, "Bank '"+bankID+"' not found")
	}
	return err
}

func importTransfer(t *transfer.Service, r *http.Request, b *binding.Bound, bankID string) (string, error) {
	mode, conflict, target := text(b, "mode"), text(b, "document_conflict"), text(b, "target_bank_id")
	if mode != "restore" && mode != "merge" {
		return "", badRequest("Invalid mode '" + mode + "' (expected restore|merge)")
	}
	if !validConflict(conflict) {
		return "", badRequest("Invalid document_conflict '" + conflict + "' (expected skip|replace|new-id)")
	}
	data, config, history := b.Values["include_data"], b.Values["include_bank_config"], b.Values["include_history"]
	if mode == "restore" {
		scope := transfer.Scope{Data: data != false, BankConfig: config != false, History: history == true}
		return t.SubmitImportBank(r.Context(), RequestContext(r), bankID, uploadedFile(b), target, scope)
	}
	if target != "" {
		return "", badRequest("target_bank_id is only valid in restore mode; merge imports into {bank_id}")
	}
	if data != nil || config != nil || history != nil {
		return "", badRequest("include_data / include_bank_config / include_history apply to mode=restore; a merge imports the archive's documents only")
	}
	return t.SubmitImportDocuments(r.Context(), RequestContext(r), bankID, uploadedFile(b), conflict)
}

var notPlainASCII = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func attachmentDisposition(filename string) string { return contentDisposition("attachment", filename) }

func contentDisposition(kind, filename string) string {
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, kind, notPlainASCII.ReplaceAllString(filename, "_"), pyQuote(filename))
}

// pyQuote is urllib.parse.quote(s, safe="").
func pyQuote(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

// downloadFile streams a stored archive to a caller who sees the bank its key names; anything
// else is one and the same 404.
func (s *Server) downloadFile(w http.ResponseWriter, r *http.Request, key string) error {
	missing := errmap.New(http.StatusNotFound, "File not found")
	parts := strings.Split(key, "/")
	bankID := ""
	switch {
	case slices.Contains(parts, ".."):
	case len(parts) > 4 && parts[0] == "tenants" && parts[2] == "banks":
		bankID, _ = url.PathUnescape(parts[3])
	case len(parts) > 2 && parts[0] == "banks":
		bankID = parts[1]
	}
	if bankID == "" {
		return missing
	}
	rc := RequestContext(r)
	e := s.d.Engine
	ctx, err := e.Authenticate(r.Context(), rc)
	if err != nil {
		return err
	}
	p, err := s.banks.GetProfile(ctx, rc, bankID)
	if err != nil {
		return err
	}
	if p == nil || !strings.HasPrefix(key, banks.StoragePrefix(e.Names.Schema(ctx), bankID)) && !strings.HasPrefix(key, "banks/"+bankID+"/") {
		return missing
	}
	size, err := e.Files.Size(ctx, key)
	var gone *filestore.NotFoundError
	if errors.As(err, &gone) {
		return missing
	}
	var refused *filestore.BucketError
	if errors.As(err, &refused) { // Hindsight takes any failure of the bucket here for a missing file
		slog.WarnContext(ctx, "Failed to look up "+key, "error", err)
		return missing
	}
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Disposition", attachmentDisposition(bankID+"-documents.zip"))
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Content-Type", "application/zip")
	w.WriteHeader(http.StatusOK)
	if err := e.Files.CopyTo(ctx, key, w); err != nil {
		slog.ErrorContext(ctx, "Failed to stream "+key, "error", err)
		panic(http.ErrAbortHandler)
	}
	return nil
}
