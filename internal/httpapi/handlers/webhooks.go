package handlers

import (
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/crud"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func init() { registrars = append(registrars, (*Server).registerWebhooks) }

type webhookRoutes struct {
	svc          *crud.Service
	allow        webhooks.Allowlist
	exposeBodies bool
}

func (s *Server) registerWebhooks() error {
	if s.banks == nil {
		return nil
	}
	wr := webhookRoutes{svc: crud.New(s.d.Engine, s.banks), allow: webhooks.ParseAllowlist(s.d.Config.Static.WebhookAllowedHosts),
		exposeBodies: s.d.Config.Static.WebhookExposeResponseBody}
	for _, r := range []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodPost, "/v1/default/banks/{bank_id}/webhooks", wr.create},
		{http.MethodGet, "/v1/default/banks/{bank_id}/webhooks", wr.list},
		{http.MethodDelete, "/v1/default/banks/{bank_id}/webhooks/{webhook_id}", wr.delete},
		{http.MethodPatch, "/v1/default/banks/{bank_id}/webhooks/{webhook_id}", wr.update},
		{http.MethodGet, "/v1/default/banks/{bank_id}/webhooks/{webhook_id}/deliveries", wr.deliveries},
	} {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

// asyncpgError prints a Postgres error with its DETAIL and HINT lines, as the 500 detail does.
type asyncpgError struct{ pg *pgconn.PgError }

func (e *asyncpgError) Error() string { return pyerrors.StrOf(e.pg) }
func (e *asyncpgError) Unwrap() error { return e.pg }

func writeWebhookError(w http.ResponseWriter, err error, where string) {
	if pg, ok := err.(*pgconn.PgError); ok {
		err = &asyncpgError{pg: pg}
	}
	WriteError(w, err, where)
}

func (wr webhookRoutes) checkURL(url string) error {
	err := webhooks.ValidateURLSyntax(url, wr.allow)
	var ue *webhooks.URLError
	if errors.As(err, &ue) {
		return errmap.New(http.StatusBadRequest, ue.Msg)
	}
	return err
}

func parseWebhookID(s string) (uuid.UUID, error) {
	u, ok := operations.ParseUUID(s)
	if !ok {
		return u, errmap.New(http.StatusUnprocessableEntity, "Invalid webhook ID")
	}
	return u, nil
}

func modelJSON(v any) (string, error) {
	m, ok := v.(*binding.Model)
	if !ok {
		return "", errors.New("'NoneType' object has no attribute 'model_dump_json'")
	}
	return pyjson.Dumps(m.Dump(), pyjson.Options{Separators: &[2]string{",", ":"}})
}

func stringSlice(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

// httpConfigResponse is WebhookHttpConfig.model_validate_json of the stored jsonb text.
func httpConfigResponse(text string) (*pyjson.OrderedMap, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	stored, _ := v.(*pyjson.OrderedMap)
	out := pyjson.NewOrderedMap()
	out.Set("method", "POST")
	out.Set("timeout_seconds", int64(30))
	out.Set("headers", pyjson.NewOrderedMap())
	out.Set("params", pyjson.NewOrderedMap())
	if stored != nil {
		for _, k := range []string{"method", "timeout_seconds", "headers", "params"} {
			if x, ok := stored.Get(k); ok {
				out.Set(k, x)
			}
		}
	}
	return out, nil
}

func webhookResponse(h *crud.Webhook) (*pyjson.OrderedMap, error) {
	cfg, err := httpConfigResponse(h.HTTPConfig)
	if err != nil {
		return nil, err
	}
	out := pyjson.NewOrderedMap()
	out.Set("id", h.ID.String())
	if h.BankID != nil {
		out.Set("bank_id", *h.BankID)
	} else {
		out.Set("bank_id", nil)
	}
	out.Set("url", h.URL)
	out.Set("secret", nil)
	types := make([]any, len(h.EventTypes))
	for i, t := range h.EventTypes {
		types[i] = t
	}
	out.Set("event_types", types)
	out.Set("enabled", h.Enabled)
	out.Set("http_config", cfg)
	out.Set("created_at", h.CreatedAt)
	out.Set("updated_at", h.UpdatedAt)
	return out, nil
}

func writeWebhook(w http.ResponseWriter, h *crud.Webhook, status int, where string) {
	resp, err := webhookResponse(h)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	s, err := pyjson.Dumps(resp, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		errmap.WriteEscaped(w, err)
		return
	}
	errmap.WriteBody(w, status, "application/json", []byte(s))
}

func (wr webhookRoutes) create(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "POST /v1/default/banks/" + bankID + "/webhooks"
	m, _ := b.Model("request")
	url, _ := m.Fields.Get("url")
	urlText, _ := url.(string)
	if err := wr.checkURL(urlText); err != nil {
		WriteError(w, err, where)
		return
	}
	in := crud.Create{URL: urlText}
	if v, _ := m.Fields.Get("secret"); v != nil {
		s, _ := v.(string)
		in.Secret = &s
	}
	et, _ := m.Fields.Get("event_types")
	in.EventTypes = stringSlice(et)
	en, _ := m.Fields.Get("enabled")
	in.Enabled, _ = en.(bool)
	cfg, _ := m.Fields.Get("http_config")
	var err error
	if in.HTTPConfigJSON, err = modelJSON(cfg); err != nil {
		WriteError(w, err, where)
		return
	}
	h, err := wr.svc.Create(r.Context(), RequestContext(r), bankID, in)
	if err != nil {
		writeWebhookError(w, err, where)
		return
	}
	writeWebhook(w, h, http.StatusCreated, where)
}

func (wr webhookRoutes) list(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/webhooks"
	limit := intArg(b.Values["limit"], 100).Int64()
	offset := intArg(b.Values["offset"], 0)
	items, total, err := wr.svc.List(r.Context(), RequestContext(r), bankID, limit, offset)
	if err != nil {
		writeWebhookError(w, err, where)
		return
	}
	list := make([]any, 0, len(items))
	for i := range items {
		resp, err := webhookResponse(&items[i])
		if err != nil {
			WriteError(w, err, where)
			return
		}
		list = append(list, resp)
	}
	out := pyjson.NewOrderedMap()
	out.Set("items", list)
	out.Set("total", total)
	out.Set("limit", limit)
	out.Set("offset", offset)
	writeRaw(w, out)
}

func (wr webhookRoutes) delete(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	raw, _ := b.Values["webhook_id"].(string)
	where := "DELETE /v1/default/banks/" + bankID + "/webhooks/" + raw
	id, err := parseWebhookID(raw)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	ok, err := wr.svc.Delete(r.Context(), RequestContext(r), bankID, id)
	if err == nil && !ok {
		err = errmap.New(http.StatusNotFound, "Webhook not found")
	}
	if err != nil {
		writeWebhookError(w, err, where)
		return
	}
	writeModel(w, apiresp.DeleteResponse{Success: true})
}

func (wr webhookRoutes) update(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	raw, _ := b.Values["webhook_id"].(string)
	where := "PATCH /v1/default/banks/" + bankID + "/webhooks/" + raw
	id, err := parseWebhookID(raw)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	m, _ := b.Model("request")
	var sets []crud.Set
	field := func(name string) (any, bool) {
		if !slices.Contains(m.Set, name) {
			return nil, false
		}
		v, _ := m.Fields.Get(name)
		return v, true
	}
	if v, ok := field("url"); ok {
		if s, isStr := v.(string); isStr {
			if err := wr.checkURL(s); err != nil {
				WriteError(w, err, where)
				return
			}
		}
		sets = append(sets, crud.Set{Column: "url", Value: v})
	}
	if v, ok := field("secret"); ok {
		sets = append(sets, crud.Set{Column: "secret", Value: v})
	}
	if v, ok := field("event_types"); ok {
		var val any
		if v != nil {
			val = stringSlice(v)
		}
		sets = append(sets, crud.Set{Column: "event_types", Value: val})
	}
	if v, ok := field("enabled"); ok {
		sets = append(sets, crud.Set{Column: "enabled", Value: v})
	}
	if v, ok := field("http_config"); ok {
		js, err := modelJSON(v)
		if err != nil {
			WriteError(w, err, where)
			return
		}
		sets = append(sets, crud.Set{Column: "http_config", Value: js, Cast: "::jsonb"})
	}
	if len(sets) == 0 {
		WriteError(w, errmap.New(http.StatusUnprocessableEntity, "No fields provided to update"), where)
		return
	}
	h, err := wr.svc.Update(r.Context(), RequestContext(r), bankID, id, sets)
	if err == nil && h == nil {
		err = errmap.New(http.StatusNotFound, "Webhook not found")
	}
	if err != nil {
		writeWebhookError(w, err, where)
		return
	}
	writeWebhook(w, h, http.StatusOK, where)
}

func payloadString(m *pyjson.OrderedMap, key string) *string {
	if m == nil {
		return nil
	}
	v, _ := m.Get(key)
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func decodeJSONObject(text *string) (*pyjson.OrderedMap, error) {
	if text == nil || *text == "" {
		return nil, nil
	}
	v, err := pyjson.LoadsString(*text)
	if err != nil {
		return nil, err
	}
	m, _ := v.(*pyjson.OrderedMap)
	return m, nil
}

// deliveryResponse is WebhookDeliveryResponse.from_async_operation_row.
func (wr webhookRoutes) deliveryResponse(d *crud.Delivery) (apiresp.WebhookDeliveryResponse, error) {
	payload, err := decodeJSONObject(d.TaskPayload)
	if err != nil {
		return apiresp.WebhookDeliveryResponse{}, err
	}
	meta, err := decodeJSONObject(d.ResultMetadata)
	if err != nil {
		return apiresp.WebhookDeliveryResponse{}, err
	}
	created, updated := d.CreatedAt, d.UpdatedAt
	resp := apiresp.WebhookDeliveryResponse{ID: d.OperationID.String(), EventID: payloadString(payload, "event_id"),
		WebhookID: payloadString(payload, "webhook_id"), Status: d.Status, Attempts: int(d.RetryCount) + 1,
		NextRetryAt: d.NextRetryAt, LastError: d.ErrorMessage, LastAttemptAt: payloadString(meta, "last_attempt_at"),
		CreatedAt: &created, UpdatedAt: &updated}
	if s := payloadString(payload, "url"); s != nil {
		resp.URL = *s
	}
	if s := payloadString(payload, "event_type"); s != nil {
		resp.EventType = *s
	}
	if meta != nil {
		if v, ok := meta.Get("last_status_code"); ok {
			if n, isInt := v.(int64); isInt {
				code := int(n)
				resp.LastResponseStatus = &code
			}
		}
	}
	if wr.exposeBodies {
		resp.LastResponseBody = payloadString(meta, "last_response_body")
	}
	return resp, nil
}

func (wr webhookRoutes) deliveries(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	raw, _ := b.Values["webhook_id"].(string)
	where := "GET /v1/default/banks/" + bankID + "/webhooks/" + raw + "/deliveries"
	id, err := parseWebhookID(raw)
	if err != nil {
		WriteError(w, err, where)
		return
	}
	limit := intArg(b.Values["limit"], 50).Int64()
	cursor, _ := b.Values["cursor"].(string)
	rows, err := wr.svc.Deliveries(r.Context(), RequestContext(r), bankID, id, limit, cursor)
	if errors.Is(err, crud.ErrWebhookNotFound) {
		err = errmap.New(http.StatusNotFound, "Webhook not found")
	}
	if err != nil {
		writeWebhookError(w, err, where)
		return
	}
	page := rows
	var next *string
	if int64(len(rows)) > limit {
		page = rows[:limit]
		if len(page) > 0 {
			c := page[len(page)-1].CreatedAt
			next = &c
		}
	}
	out := apiresp.WebhookDeliveryListResponse{Items: make([]apiresp.WebhookDeliveryResponse, 0, len(page)), NextCursor: next}
	for i := range page {
		resp, err := wr.deliveryResponse(&page[i])
		if err != nil {
			WriteError(w, err, where)
			return
		}
		out.Items = append(out.Items, resp)
	}
	writeModel(w, out)
}
