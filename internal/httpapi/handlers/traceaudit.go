package handlers

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func init() { registrars = append(registrars, (*Server).registerTraceAudit) }

type traceAuditRoutes struct {
	llm   *llmtrace.Service
	audit *audit.Reader
}

func (s *Server) registerTraceAudit() error {
	if s.banks == nil {
		return nil
	}
	t := traceAuditRoutes{llm: llmtrace.New(s.d.Engine, s.banks), audit: audit.NewReader(s.d.Engine, s.banks)}
	for _, r := range []struct {
		path string
		h    func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{"/v1/default/banks/{bank_id}/audit-logs", t.listAuditLogs},
		{"/v1/default/banks/{bank_id}/audit-logs/stats", t.auditLogStats},
		{"/v1/default/banks/{bank_id}/audit-logs/{log_id}", t.getAuditLog},
		{"/v1/default/banks/{bank_id}/llm-requests", t.listLLMRequests},
		{"/v1/default/banks/{bank_id}/llm-requests/stats", t.llmRequestStats},
		{"/v1/default/banks/{bank_id}/llm-requests/{request_id}", t.getLLMRequest},
	} {
		if err := s.Handle(http.MethodGet, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func strValue(v any) string {
	s, _ := v.(string)
	return s
}

// dictValue validates a dict[str, Any] model field.
func dictValue(v any, model, field string) (apiresp.Object, error) {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		return object(m), nil
	}
	return apiresp.Object{}, fmt.Errorf("1 validation error for %s\n%s\n  Input should be a valid dictionary [type=dict_type, input_value=%s, input_type=%s]",
		model, field, truncatedRepr(v), pyval.TypeName(v))
}

func optDictValue(v any, model, field string) (*apiresp.Object, error) {
	if v == nil {
		return nil, nil
	}
	o, err := dictValue(v, model, field)
	return &o, err
}

func intPtr(p *int64) *int {
	if p == nil {
		return nil
	}
	n := int(*p)
	return &n
}

// dateWindow parses start_date then end_date, answering 400 for a bad one.
func dateWindow(w http.ResponseWriter, b *binding.Bound) (start, end *time.Time, ok bool) {
	if start, ok = docDate(w, b.Values["start_date"], "start_date"); !ok {
		return nil, nil, false
	}
	end, ok = docDate(w, b.Values["end_date"], "end_date")
	return start, end, ok
}

func (t traceAuditRoutes) listLLMRequests(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID := strValue(b.Values["bank_id"])
	where := "GET /v1/default/banks/" + bankID + "/llm-requests"
	start, end, ok := dateWindow(w, b)
	if !ok {
		return
	}
	group, _ := b.Values["group"].(bool)
	q := llmtrace.ListQuery{
		Status: strValue(b.Values["status"]), Operation: strValue(b.Values["operation"]), Scope: strValue(b.Values["scope"]),
		CallType: strValue(b.Values["call_type"]), Provider: strValue(b.Values["provider"]), TraceID: strValue(b.Values["trace_id"]),
		DocumentID: docOptStr(b.Values["document_id"]), MemoryID: docOptStr(b.Values["memory_id"]),
		OperationID: docOptStr(b.Values["operation_id"]), OtelTraceID: docOptStr(b.Values["otel_trace_id"]),
		StartDate: start, EndDate: end, Group: group,
		Limit: docInt(b.Values["limit"], 50), Offset: docOffset(b.Values["offset"]),
	}
	l, err := t.llm.List(r.Context(), RequestContext(r), bankID, q)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.LLMRequestListResponse{BankID: bankID, Total: int(l.Total), Limit: int(q.Limit), Offset: int(q.Offset.Int64()),
		Items: make([]apiresp.LLMRequestEntry, len(l.Items)), RetentionDays: l.RetentionDays}
	for i, e := range l.Items {
		if resp.Items[i], err = llmRequestEntry(e); err != nil {
			errmap.Write(w, errmap.Internal(err, where))
			return
		}
	}
	writeModel(w, resp)
}

func llmRequestEntry(e llmtrace.Entry) (apiresp.LLMRequestEntry, error) {
	it := apiresp.LLMRequestEntry{
		ID: e.ID, BankID: e.BankID, Operation: e.Operation, Scope: e.Scope, TraceID: e.TraceID, SpanID: e.SpanID,
		ParentSpanID: e.ParentSpanID, Provider: e.Provider, Model: e.Model, Status: e.Status, StartedAt: e.StartedAt,
		EndedAt: e.EndedAt, DurationMs: intPtr(e.DurationMs), InputTokens: intPtr(e.InputTokens),
		OutputTokens: intPtr(e.OutputTokens), CachedTokens: intPtr(e.CachedTokens), ThoughtsTokens: intPtr(e.ThoughtsTokens),
		TotalTokens: intPtr(e.TotalTokens), Input: apiresp.Any{V: e.Input}, Output: apiresp.Any{V: e.Output}, Error: e.Error,
	}
	var err error
	if it.LLMInfo, err = dictValue(e.LLMInfo, "LLMRequestEntry", "llm_info"); err == nil {
		it.Metadata, err = dictValue(e.Metadata, "LLMRequestEntry", "metadata")
	}
	return it, err
}

func (t traceAuditRoutes) getLLMRequest(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, requestID := strValue(b.Values["bank_id"]), strValue(b.Values["request_id"])
	where := "GET /v1/default/banks/" + bankID + "/llm-requests/" + requestID
	e, err := t.llm.Get(r.Context(), RequestContext(r), bankID, requestID)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	if e == nil {
		errmap.Write(w, errmap.New(http.StatusNotFound, fmt.Sprintf("LLM request '%s' not found", requestID)))
		return
	}
	it, err := llmRequestEntry(*e)
	if err != nil {
		errmap.Write(w, errmap.Internal(err, where))
		return
	}
	writeModel(w, it)
}

func (t traceAuditRoutes) llmRequestStats(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID := strValue(b.Values["bank_id"])
	period, ok := b.Values["period"].(string)
	if !ok {
		period = "7d"
	}
	st, err := t.llm.Stats(r.Context(), RequestContext(r), bankID, strValue(b.Values["operation"]), strValue(b.Values["call_type"]),
		period, strValue(b.Values["split_by"]))
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/llm-requests/stats")
		return
	}
	resp := apiresp.LLMRequestStatsResponse{BankID: bankID, Period: st.Period, Trunc: st.Trunc, Start: st.Start,
		Buckets: make([]apiresp.LLMRequestStatsBucket, len(st.Buckets)), RetentionDays: st.RetentionDays}
	for i, x := range st.Buckets {
		thoughts := int(x.Tokens.Thoughts)
		ms := int(x.DurationMs)
		bk := apiresp.LLMRequestStatsBucket{Time: x.Time, Total: int(x.Total), Tokens: apiresp.LLMRequestTokenSums{
			Input: int(x.Tokens.Input), Output: int(x.Tokens.Output), Cached: int(x.Tokens.Cached), Thoughts: &thoughts, Total: int(x.Tokens.Total)},
			DurationMs: &ms}
		for _, k := range x.StatusKeys {
			bk.Statuses.Set(k, int(x.Statuses[k]))
		}
		if x.SeriesActive {
			var series apiresp.Map[apiresp.LLMRequestSeriesSums]
			for _, k := range x.SeriesKeys {
				sums := x.Series[k]
				errs, ms := int(sums.Errors), int(sums.DurationMs)
				series.Set(k, apiresp.LLMRequestSeriesSums{Calls: int(sums.Calls), Tokens: int(sums.Tokens), Errors: &errs, DurationMs: &ms})
			}
			bk.Series = &series
		}
		resp.Buckets[i] = bk
	}
	writeModel(w, resp)
}

func auditSummary(s audit.Summary) (apiresp.AuditLogSummary, error) {
	md, err := dictValue(s.Metadata, "AuditLogSummary", "metadata")
	return apiresp.AuditLogSummary{ID: s.ID, Action: s.Action, Transport: s.Transport, BankID: s.BankID, StartedAt: s.StartedAt,
		EndedAt: s.EndedAt, DurationMs: intPtr(s.DurationMs), Metadata: md}, err
}

func (t traceAuditRoutes) listAuditLogs(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID := strValue(b.Values["bank_id"])
	where := "GET /v1/default/banks/" + bankID + "/audit-logs"
	start, end, ok := dateWindow(w, b)
	if !ok {
		return
	}
	q := audit.ListQuery{Action: strValue(b.Values["action"]), Transport: strValue(b.Values["transport"]), StartDate: start, EndDate: end,
		Limit: docInt(b.Values["limit"], 50), Offset: docOffset(b.Values["offset"])}
	l, err := t.audit.List(r.Context(), RequestContext(r), bankID, q)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	resp := apiresp.AuditLogListResponse{BankID: bankID, Total: int(l.Total), Limit: int(q.Limit), Offset: int(q.Offset.Int64()),
		Items: make([]apiresp.AuditLogSummary, len(l.Items))}
	for i, s := range l.Items {
		if resp.Items[i], err = auditSummary(s); err != nil {
			errmap.Write(w, errmap.Internal(err, where))
			return
		}
	}
	writeModel(w, resp)
}

func (t traceAuditRoutes) getAuditLog(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, logID := strValue(b.Values["bank_id"]), strValue(b.Values["log_id"])
	where := "GET /v1/default/banks/" + bankID + "/audit-logs/" + logID
	e, err := t.audit.Get(r.Context(), RequestContext(r), bankID, logID)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	if e == nil {
		errmap.Write(w, errmap.New(http.StatusNotFound, fmt.Sprintf("Audit log entry '%s' not found", logID)))
		return
	}
	s, err := auditSummary(e.Summary)
	resp := apiresp.AuditLogEntry{ID: s.ID, Action: s.Action, Transport: s.Transport, BankID: s.BankID, StartedAt: s.StartedAt,
		EndedAt: s.EndedAt, DurationMs: s.DurationMs, Metadata: s.Metadata}
	if err == nil {
		if resp.Request, err = optDictValue(e.Request, "AuditLogEntry", "request"); err == nil {
			resp.Response, err = optDictValue(e.Response, "AuditLogEntry", "response")
		}
	}
	if err != nil {
		errmap.Write(w, errmap.Internal(err, where))
		return
	}
	writeModel(w, resp)
}

func (t traceAuditRoutes) auditLogStats(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID := strValue(b.Values["bank_id"])
	period, ok := b.Values["period"].(string)
	if !ok {
		period = "7d"
	}
	st, err := t.audit.Stats(r.Context(), RequestContext(r), bankID, strValue(b.Values["action"]), period)
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/audit-logs/stats")
		return
	}
	resp := apiresp.AuditLogStatsResponse{BankID: bankID, Period: st.Period, Trunc: st.Trunc, Start: st.Start,
		Buckets: make([]apiresp.AuditLogStatsBucket, len(st.Buckets))}
	for i, x := range st.Buckets {
		bk := apiresp.AuditLogStatsBucket{Time: x.Time}
		for _, k := range x.ActionKeys {
			bk.Actions.Set(k, int(x.Actions[k]))
			bk.Total += int(x.Actions[k])
		}
		resp.Buckets[i] = bk
	}
	writeModel(w, resp)
}

// auditSpec is a route's audit action and the name of its request model parameter ("" when the
// request is not recorded).
type auditSpec struct{ action, requestParam string }

var auditedRoutes = map[string]auditSpec{
	"PATCH /v1/default/banks/{bank_id}/memories/{memory_id}":                           {"update_memory", "request"},
	"POST /v1/default/banks/{bank_id}/memories/recall":                                 {"recall", "request"},
	"POST /v1/default/banks/{bank_id}/reflect":                                         {"reflect", "request"},
	"POST /v1/default/banks/{bank_id}/mental-models":                                   {"create_mental_model", "body"},
	"POST /v1/default/banks/{bank_id}/mental-models/{mental_model_id}/refresh":         {"refresh_mental_model", ""},
	"POST /v1/default/banks/{bank_id}/mental-models/{mental_model_id}/dry-run-refresh": {"dry_run_refresh_mental_model", ""},
	"POST /v1/default/banks/{bank_id}/mental-models/{mental_model_id}/clear":           {"clear_mental_model", ""},
	"PATCH /v1/default/banks/{bank_id}/mental-models/{mental_model_id}":                {"update_mental_model", "body"},
	"DELETE /v1/default/banks/{bank_id}/mental-models/{mental_model_id}":               {"delete_mental_model", ""},
	"POST /v1/default/banks/{bank_id}/directives":                                      {"create_directive", "body"},
	"PATCH /v1/default/banks/{bank_id}/directives/{directive_id}":                      {"update_directive", "body"},
	"DELETE /v1/default/banks/{bank_id}/directives/{directive_id}":                     {"delete_directive", ""},
	"POST /v1/default/banks/{bank_id}/documents/{document_id:path}/reprocess":          {"reprocess_document", "request"},
	"PATCH /v1/default/banks/{bank_id}/documents/{document_id:path}":                   {"update_document", "body"},
	"DELETE /v1/default/banks/{bank_id}/documents/{document_id:path}":                  {"delete_document", ""},
	"POST /v1/default/banks/{bank_id}/documents/delete":                                {"delete_documents", "body"},
	"POST /v1/default/banks/{bank_id}/memories/invalidate":                             {"invalidate_memories", "request"},
	"DELETE /v1/default/banks/{bank_id}/operations/{operation_id}":                     {"cancel_operation", ""},
	"POST /v1/default/banks/{bank_id}/operations/{operation_id}/retry":                 {"retry_operation", ""},
	"DELETE /v1/default/banks/{bank_id}/operations/{operation_id}/delete":              {"delete_operation", ""},
	"POST /v1/default/banks/{bank_id}/aliases":                                         {"create_bank_alias", "request"},
	"PATCH /v1/default/banks/{bank_id}/aliases/{alias}":                                {"set_bank_alias_primary", "request"},
	"DELETE /v1/default/banks/{bank_id}/aliases/{alias}":                               {"delete_bank_alias", "request"},
	"PUT /v1/default/banks/{bank_id}":                                                  {"create_bank", "request"},
	"PATCH /v1/default/banks/{bank_id}":                                                {"update_bank", "request"},
	"DELETE /v1/default/banks/{bank_id}":                                               {"delete_bank", ""},
	"POST /v1/default/banks/{bank_id}/import":                                          {"import_bank_template", ""},
	"POST /v1/default/banks/{bank_id}/document-transfer":                               {"import_documents", ""},
	"POST /v1/default/banks/{bank_id}/transfer/import":                                 {"import_bank_transfer", ""},
	"POST /v1/default/banks/{bank_id}/clone":                                           {"clone_bank", ""},
	"DELETE /v1/default/banks/{bank_id}/observations":                                  {"clear_observations", ""},
	"POST /v1/default/banks/{bank_id}/consolidation/recover":                           {"recover_consolidation", ""},
	"DELETE /v1/default/banks/{bank_id}/memories/{memory_id}/observations":             {"clear_memory_observations", ""},
	"PATCH /v1/default/banks/{bank_id}/config":                                         {"update_bank_config", "request"},
	"DELETE /v1/default/banks/{bank_id}/config":                                        {"reset_bank_config", ""},
	"POST /v1/default/banks/{bank_id}/consolidate":                                     {"consolidation", "request"},
	"POST /v1/default/banks/{bank_id}/webhooks":                                        {"create_webhook", "request"},
	"DELETE /v1/default/banks/{bank_id}/webhooks/{webhook_id}":                         {"delete_webhook", ""},
	"PATCH /v1/default/banks/{bank_id}/webhooks/{webhook_id}":                          {"update_webhook", "request"},
	"POST /v1/default/banks/{bank_id}/memories":                                        {"retain", "request"},
	"POST /v1/default/banks/{bank_id}/files/retain":                                    {"file_retain", ""},
	"DELETE /v1/default/banks/{bank_id}/memories":                                      {"clear_memories", ""},
	"POST /v1/default/banks/{bank_id}/pages/folders":                                   {"create_page_folder", "body"},
	"POST /v1/default/banks/{bank_id}/pages":                                           {"create_page", "body"},
	"PATCH /v1/default/banks/{bank_id}/pages/nodes/{node_id}":                          {"update_page_node", "body"},
	"DELETE /v1/default/banks/{bank_id}/pages/nodes/{node_id}":                         {"delete_page_node", ""},
	"POST /v1/default/banks/{bank_id}/knowledge-base/folders":                          {"create_page_folder", "body"},
	"POST /v1/default/banks/{bank_id}/knowledge-base/pages":                            {"create_page", "body"},
	"PATCH /v1/default/banks/{bank_id}/knowledge-base/nodes/{node_id}":                 {"update_page_node", "body"},
	"DELETE /v1/default/banks/{bank_id}/knowledge-base/nodes/{node_id}":                {"delete_page_node", ""},
}

// auditResponseFieldNames maps the serialization names of response fields back to the field
// names the recorded response uses.
var auditResponseFieldNames = map[string]map[string]string{
	"POST /v1/default/banks/{bank_id}/memories": {"async": "is_async"},
}

// responseByFieldName renames the top-level keys of a JSON object body.
func responseByFieldName(body []byte, names map[string]string) []byte {
	v, err := pyjson.Loads(body)
	m, ok := v.(*pyjson.OrderedMap)
	if err != nil || !ok {
		return body
	}
	out := pyjson.NewOrderedMap()
	for k, x := range m.All() {
		if n, ok := names[k]; ok {
			k = n
		}
		out.Set(k, x)
	}
	s, err := pyjson.Dumps(out, pyjson.Options{})
	if err != nil {
		return body
	}
	return []byte(s)
}

// auditRecorder passes the response through and keeps its status and body.
type auditRecorder struct {
	http.ResponseWriter
	status int
	body   []byte
	keep   bool
}

func (a *auditRecorder) WriteHeader(code int) {
	if a.status == 0 {
		a.status = code
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditRecorder) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.keep {
		a.body = append(a.body, p...)
	}
	return a.ResponseWriter.Write(p)
}

// returned is whether the handler finished without an error response.
func (a *auditRecorder) returned() bool { return a.status < http.StatusBadRequest }

// auditRequest is the recorded request: the model dumped by field name, a dict body as is.
func auditRequest(b *binding.Bound, param string) any {
	if param == "" {
		return nil
	}
	if m, ok := b.Model(param); ok {
		return m.Dump()
	}
	if d, ok := b.Values[param].(*pyjson.OrderedMap); ok {
		return d
	}
	return nil
}

// withAudit wraps an audited route's handler: the destructive-op line for destructive actions,
// and an audit_log row when the bank's audit_log_enabled resolves true.
func (s *Server) withAudit(method, path string, h func(http.ResponseWriter, *http.Request, *binding.Bound)) func(http.ResponseWriter, *http.Request, *binding.Bound) {
	spec, ok := auditedRoutes[method+" "+path]
	if !ok || s.audit == nil {
		return h
	}
	names := auditResponseFieldNames[method+" "+path]
	return func(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
		var bankID *string
		if v, ok := b.Values["bank_id"].(string); ok {
			bankID = &v
		}
		rec := &auditRecorder{ResponseWriter: w}
		done := s.audit.DestructiveOp(r.Context(), spec.action, "http", bankID)
		finished := false
		defer func() { done(finished && rec.returned()) }()
		if !s.audit.ShouldLog(r.Context(), spec.action, bankID) {
			h(rec, r, b)
			finished = true
			return
		}
		entry := &audit.Record{Action: spec.action, Transport: "http", BankID: bankID, StartedAt: s.audit.Now(),
			Request: auditRequest(b, spec.requestParam)}
		rec.keep = true
		defer func() {
			if finished && rec.returned() {
				entry.ResponseJSON = slices.Clone(rec.body)
				if names != nil {
					entry.ResponseJSON = responseByFieldName(rec.body, names)
				}
			}
			ended := s.audit.Now()
			entry.EndedAt = &ended
			s.audit.Log(r.Context(), entry)
		}()
		h(rec, r, b)
		finished = true
	}
}
