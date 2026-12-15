package handlers

import (
	_ "embed"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llmhealth"
)

//go:generate sh -c "../../../.venv-ref/bin/python -I assets/gen_template_schema.py > assets/bank-template-schema.json"

//go:embed assets/bank-template-schema.json
var bankTemplateSchema []byte

const knowledgeRequireEnabled = "hindsight_api.knowledge.routes._require_enabled"

// registerFlagOff registers the routes of switched-off features (their flags are forced off, so
// they answer as the reference does with the flag off), the attachment read, the bank template
// schema and the LLM health probe.
func (s *Server) registerFlagOff() error {
	notFound := func(detail string) func(http.ResponseWriter, *http.Request, *binding.Bound) {
		return func(w http.ResponseWriter, _ *http.Request, _ *binding.Bound) {
			errmap.Write(w, errmap.New(http.StatusNotFound, detail))
		}
	}
	routes := []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodPost, "/v1/default/banks/{bank_id}/document-transfer/export",
			notFound("Document export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable.")},
		{http.MethodPost, "/v1/default/banks/{bank_id}/document-transfer",
			notFound("Document import API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true to enable.")},
		{http.MethodPost, "/v1/default/banks/{bank_id}/transfer/export",
			notFound("Bank export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable.")},
		{http.MethodPost, "/v1/default/banks/{bank_id}/transfer/import",
			notFound("Bank import API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true to enable.")},
		{http.MethodPost, "/v1/default/banks/{bank_id}/clone",
			notFound("Bank clone API is disabled. It requires both HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API and HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API.")},
		{http.MethodGet, "/v1/default/files/download/{key:path}",
			notFound("Document export API is disabled. Set HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true to enable.")},
		{http.MethodPost, "/v1/default/banks/{bank_id}/files/retain",
			notFound("File upload API is disabled. Set HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=true to enable.")},
		{http.MethodGet, "/v1/default/banks/{bank_id}/attachments/{attachment_id}", s.getAttachment},
		{http.MethodPost, "/v1/default/banks/{bank_id}/health/llm", s.bankLLMHealth},
		{http.MethodGet, "/v1/bank-template-schema", func(w http.ResponseWriter, _ *http.Request, _ *binding.Bound) {
			errmap.WriteBody(w, http.StatusOK, "application/json", bankTemplateSchema)
		}},
	}
	for _, r := range routes {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	kbOff := func(call string, _ map[string]any) error {
		if call == knowledgeRequireEnabled {
			return errmap.New(http.StatusNotFound, "Not Found")
		}
		return nil
	}
	for _, rt := range httpapi.Routes {
		if !strings.HasPrefix(rt.Path, "/v1/default/knowledge-banks") {
			continue
		}
		for _, m := range rt.Methods {
			if err := s.handleWith(m, rt.Path, kbOff, notFound("Not Found")); err != nil {
				return err
			}
		}
	}
	return nil
}

// getAttachment authenticates the caller and finds nothing: attachments are never stored.
func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	if s.d.Engine != nil {
		if _, err := s.d.Engine.Authenticate(r.Context(), RequestContext(r)); err != nil {
			bankID, _ := b.Values["bank_id"].(string)
			attachmentID, _ := b.Values["attachment_id"].(string)
			WriteError(w, err, "GET /v1/default/banks/"+bankID+"/attachments/"+attachmentID)
			return
		}
	}
	errmap.Write(w, errmap.New(http.StatusNotFound, "Attachment not found"))
}

func (s *Server) bankLLMHealth(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	if !s.d.Config.Static.EnableBankLLMHealth {
		errmap.Write(w, errmap.New(http.StatusNotFound, "Bank LLM health check is disabled. Set HINDSIGHT_API_ENABLE_BANK_LLM_HEALTH=true to enable."))
		return
	}
	bankID, _ := b.Values["bank_id"].(string)
	e := s.d.Engine
	if _, err := e.Authenticate(r.Context(), RequestContext(r)); err != nil {
		WriteError(w, err, "POST /v1/default/banks/"+bankID+"/health/llm")
		return
	}
	rec := s.llmTrace()
	ops := llmhealth.Operations(e.Config, func(c *config.Config, timeout *float64) (llm.Interface, error) {
		impl, _, _, err := providers.New(c, timeout, e.Clock, rec)
		return impl, err
	})
	resp := apiresp.BankLlmHealthResponse{BankID: bankID, Operations: []apiresp.LlmOperationHealth{}}
	for _, res := range llmhealth.Check(r.Context(), ops) {
		op := apiresp.LlmOperationHealth{Operation: res.Operation, Ok: res.OK, Status: res.Status}
		if res.LatencyMs != nil {
			ms := apiresp.Float(*res.LatencyMs)
			op.LatencyMs = &ms
		}
		resp.Operations = append(resp.Operations, op)
	}
	writeModel(w, resp)
}
