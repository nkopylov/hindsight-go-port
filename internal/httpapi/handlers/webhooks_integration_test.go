//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kbstore"
	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
)

const webhookTenant = "webhooks_iso_it"

type tenantAuth struct{ schema string }

func (a tenantAuth) Authenticate(context.Context, *string) (apikey.Caller, error) {
	return apikey.Caller{Schema: a.schema}, nil
}

func (a tenantAuth) Tenants() []apikey.Tenant { return []apikey.Tenant{{Schema: a.schema}} }

type webhookRig struct {
	t    *testing.T
	pool *pool.Pool
	emb  *embeddings.Client
	base string
	eng  *engine.Engine
}

type kbEmbedder struct{}

func (kbEmbedder) Provider() string                       { return "stub" }
func (kbEmbedder) Model() string                          { return "stub" }
func (kbEmbedder) Modalities() map[kb.Modality]bool       { return map[kb.Modality]bool{"text": true} }
func (kbEmbedder) Dimension(context.Context) (int, error) { return 4, nil }
func (kbEmbedder) EmbedDocuments(context.Context, []kb.Input) ([][]float64, error) {
	return nil, errors.New("not here")
}
func (kbEmbedder) EmbedQuery(context.Context, kb.QueryInput) ([]float64, error) {
	return []float64{1, 0, 0, 0}, nil
}

func newWebhookRig(t *testing.T, url string, extraEnv ...string) *webhookRig {
	t.Helper()
	env := append([]string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:1/v1",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536", "HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:1/v1"}, extraEnv...)
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.FromConfig(&cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(context.Background(), pool.OptionsFromConfig(&cfg.Static, url, "webhooks-it"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	var auth apikey.Authenticator = tenantAuth{schema: webhookTenant}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "HINDSIGHT_API_TENANT_EXTENSION=") }) {
		if auth, err = apikey.FromEnv(env, webhookTenant); err != nil {
			t.Fatal(err)
		}
	}
	eng := engine.New(cfg, p, auth, clock.Real{})
	s, err := New(Deps{Engine: eng, Config: cfg, Metrics: metrics.New(), Started: clock.MonoNow(), Embeddings: emb,
		NewKnowledge: func(b *banks.Service, _ *operations.Service) *knowledge.Service {
			return knowledge.New(knowledge.Deps{Engine: eng, Banks: b, Store: kbstore.New(eng.Pool, eng.Names, 0),
				Embedder: func() (kb.Embedder, error) { return kbEmbedder{}, nil }})
		}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return &webhookRig{t: t, pool: p, emb: emb, base: srv.URL, eng: eng}
}

func webhookDB(t *testing.T) string {
	t.Helper()
	url := dbtest.URL(t)
	ctx := fq.WithSchema(context.Background(), webhookTenant)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public", webhookTenant}, Configured: "public",
		Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	return url
}

func (r *webhookRig) do(method, path string, body any) (int, map[string]any) {
	r.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.base+path, rd)
	if err != nil {
		r.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func (r *webhookRig) create(bankID, url string) string {
	r.t.Helper()
	st, body := r.do("POST", "/v1/default/banks/"+bankID+"/webhooks", map[string]any{"url": url, "event_types": []string{"consolidation.completed"}})
	if st != 201 {
		r.t.Fatalf("create: %d %v", st, body)
	}
	return body["id"].(string)
}

func (r *webhookRig) exec(sql string, args ...any) {
	r.t.Helper()
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), sql, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *webhookRig) exists(table string, id string) bool {
	r.t.Helper()
	c, err := r.pool.Acquire(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var n int
	if err := c.QueryRow(context.Background(), "SELECT count(*) FROM "+table+" WHERE id = $1", uuid.MustParse(id)).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n > 0
}

func (r *webhookRig) insertDelivery(bankID, webhookID string, payload map[string]any, metadata string) string {
	r.t.Helper()
	id := ids.NewUUID()
	p, _ := json.Marshal(payload)
	r.exec(`INSERT INTO `+fq.TableExplicit("async_operations", webhookTenant)+`
		(operation_id, bank_id, operation_type, status, retry_count, task_payload, result_metadata, created_at, updated_at)
		VALUES ($1, $2, 'webhook_delivery', 'completed', 0, $3::jsonb, $4::jsonb, now(), now())`, id, bankID, string(p), metadata)
	return id.String()
}

func items(body map[string]any) []map[string]any {
	l, _ := body["items"].([]any)
	out := make([]map[string]any, 0, len(l))
	for _, e := range l {
		out = append(out, e.(map[string]any))
	}
	return out
}

func itemIDs(body map[string]any) []string {
	var out []string
	for _, it := range items(body) {
		out = append(out, it["id"].(string))
	}
	return out
}

func newBankID(prefix string) string { return prefix + "-" + ids.NewHex()[:8] }

// TestWebhookHTTPAPI ports TestWebhookHttpApi: the CRUD and deliveries routes over a database.
func TestWebhookHTTPAPI(t *testing.T) {
	url := webhookDB(t)
	r := newWebhookRig(t, url)
	hooks := func(bankID string) string { return "/v1/default/banks/" + bankID + "/webhooks" }

	t.Run("http_rejects_malformed_webhook_id", func(t *testing.T) {
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"DELETE", "/webhooks/not-a-uuid", nil},
			{"PATCH", "/webhooks/not-a-uuid", map[string]any{"enabled": false}},
			{"GET", "/webhooks/not-a-uuid/deliveries", nil},
		} {
			st, body := r.do(c.method, "/v1/default/banks/validation-bank"+c.path, c.body)
			if st != 422 || body["detail"] != "Invalid webhook ID" {
				t.Errorf("%s %s: %d %v", c.method, c.path, st, body)
			}
		}
	})
	t.Run("http_create_webhook", func(t *testing.T) {
		bank := newBankID("http-wh")
		st, body := r.do("POST", hooks(bank), map[string]any{"url": "https://example.com/create", "event_types": []string{"consolidation.completed"}})
		if st != 201 || body["url"] != "https://example.com/create" || body["bank_id"] != bank || body["secret"] != nil || body["id"] == nil {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_create_webhook_creates_missing_bank", func(t *testing.T) {
		bank := newBankID("http-wh-newbank")
		r.create(bank, "https://example.com/new-bank")
		st, body := r.do("GET", "/v1/default/banks?limit=1000", nil)
		if st != 200 {
			t.Fatalf("%d %v", st, body)
		}
		var found bool
		for _, b := range body["banks"].([]any) {
			found = found || b.(map[string]any)["bank_id"] == bank
		}
		if !found {
			t.Fatalf("bank %s not listed", bank)
		}
	})
	t.Run("http_list_webhooks", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/list")
		st, body := r.do("GET", hooks(bank), nil)
		if st != 200 || !slices.Contains(itemIDs(body), id) {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_list_webhooks_pagination", func(t *testing.T) {
		bank := newBankID("http-wh")
		var created []string
		for _, u := range []string{"https://example.com/page-0", "https://example.com/page-1", "https://example.com/page-2"} {
			created = append(created, r.create(bank, u))
		}
		st, first := r.do("GET", hooks(bank)+"?limit=2&offset=0", nil)
		if st != 200 || first["total"] != 3.0 || first["limit"] != 2.0 || first["offset"] != 0.0 || len(items(first)) != 2 {
			t.Fatalf("first page: %d %v", st, first)
		}
		st, second := r.do("GET", hooks(bank)+"?limit=2&offset=2", nil)
		if st != 200 || second["total"] != 3.0 || second["offset"] != 2.0 || len(items(second)) != 1 {
			t.Fatalf("second page: %d %v", st, second)
		}
		paged := append(itemIDs(first), itemIDs(second)...)
		slices.Sort(paged)
		slices.Sort(created)
		if !slices.Equal(paged, created) {
			t.Fatalf("pages %v, created %v", paged, created)
		}
	})
	t.Run("http_delete_webhook", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/delete")
		st, body := r.do("DELETE", hooks(bank)+"/"+id, nil)
		if st != 200 || body["success"] != true {
			t.Fatalf("%d %v", st, body)
		}
		_, body = r.do("GET", hooks(bank), nil)
		if slices.Contains(itemIDs(body), id) {
			t.Fatal("deleted webhook still listed")
		}
	})
	t.Run("http_delete_webhook_not_found", func(t *testing.T) {
		if st, body := r.do("DELETE", hooks(newBankID("http-wh"))+"/"+ids.NewUUID().String(), nil); st != 404 {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_list_deliveries", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/deliveries")
		del := r.insertDelivery(bank, id, map[string]any{"type": "webhook_delivery", "bank_id": bank, "url": "https://example.com/deliveries",
			"secret": nil, "event_type": "consolidation.completed", "payload": `{"event":"consolidation.completed"}`, "webhook_id": id,
			"event_id": "evt-listed"}, "{}")
		st, body := r.do("GET", hooks(bank)+"/"+id+"/deliveries", nil)
		if st != 200 {
			t.Fatalf("%d %v", st, body)
		}
		i := slices.Index(itemIDs(body), del)
		if i < 0 {
			t.Fatalf("delivery %s not listed: %v", del, body)
		}
		d := items(body)[i]
		if d["status"] != "completed" || d["event_type"] != "consolidation.completed" || d["attempts"] != 1.0 || d["event_id"] != "evt-listed" {
			t.Fatalf("delivery %v", d)
		}
	})
	t.Run("http_list_deliveries_webhook_not_found", func(t *testing.T) {
		if st, body := r.do("GET", hooks(newBankID("http-wh"))+"/"+ids.NewUUID().String()+"/deliveries", nil); st != 404 {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_create_webhook_rejects_internal_url", func(t *testing.T) {
		for _, u := range []string{"http://169.254.169.254/latest/meta-data/", "http://127.0.0.1:8080/admin", "https://10.1.2.3/hook", "ftp://example.com/x"} {
			if st, body := r.do("POST", hooks(newBankID("http-wh")), map[string]any{"url": u, "event_types": []string{"consolidation.completed"}}); st != 400 {
				t.Errorf("%s: %d %v", u, st, body)
			}
		}
	})
	t.Run("http_update_webhook_rejects_internal_url", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/hook")
		if st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"url": "http://169.254.169.254/latest/meta-data/"}); st != 400 {
			t.Fatalf("%d %v", st, body)
		}
	})
	bodyDelivery := func(r *webhookRig) (string, string, string) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/deliveries")
		del := r.insertDelivery(bank, id, map[string]any{"type": "webhook_delivery", "bank_id": bank, "url": "https://example.com/deliveries",
			"event_type": "consolidation.completed", "payload": "{}", "webhook_id": id},
			`{"last_status_code": 200, "last_response_body": "INTERNAL_SECRET_BODY"}`)
		return bank, id, del
	}
	t.Run("deliveries_hide_response_body_by_default", func(t *testing.T) {
		bank, id, del := bodyDelivery(r)
		_, body := r.do("GET", hooks(bank)+"/"+id+"/deliveries", nil)
		i := slices.Index(itemIDs(body), del)
		if i < 0 || items(body)[i]["last_response_body"] != nil || items(body)[i]["last_response_status"] != 200.0 {
			t.Fatalf("%v", body)
		}
	})
	t.Run("deliveries_expose_response_body_when_opted_in", func(t *testing.T) {
		opted := newWebhookRig(t, url, "HINDSIGHT_API_WEBHOOK_EXPOSE_RESPONSE_BODY=true")
		bank, id, del := bodyDelivery(opted)
		_, body := opted.do("GET", hooks(bank)+"/"+id+"/deliveries", nil)
		i := slices.Index(itemIDs(body), del)
		if i < 0 || items(body)[i]["last_response_body"] != "INTERNAL_SECRET_BODY" {
			t.Fatalf("%v", body)
		}
	})
	t.Run("http_update_webhook_url", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/original")
		st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"url": "https://example.com/updated"})
		if st != 200 || body["url"] != "https://example.com/updated" || !slices.Contains(body["event_types"].([]any), any("consolidation.completed")) {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_update_webhook_event_types", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/hook")
		st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"event_types": []string{"retain.completed"}})
		if st != 200 || len(body["event_types"].([]any)) != 1 || body["event_types"].([]any)[0] != "retain.completed" {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_update_webhook_enabled", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/hook")
		st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"enabled": false})
		if st != 200 || body["enabled"] != false {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_update_webhook_http_config", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/hook")
		st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"http_config": map[string]any{"method": "POST", "timeout_seconds": 10,
			"headers": map[string]string{"X-Custom": "value"}, "params": map[string]string{}}})
		cfg, _ := body["http_config"].(map[string]any)
		h, _ := cfg["headers"].(map[string]any)
		if st != 200 || cfg["timeout_seconds"] != 10.0 || len(h) != 1 || h["X-Custom"] != "value" {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_update_webhook_not_found", func(t *testing.T) {
		if st, body := r.do("PATCH", hooks(newBankID("http-wh"))+"/"+ids.NewUUID().String(), map[string]any{"url": "https://example.com/new"}); st != 404 {
			t.Fatalf("%d %v", st, body)
		}
	})
	t.Run("http_update_webhook_no_fields", func(t *testing.T) {
		bank := newBankID("http-wh")
		id := r.create(bank, "https://example.com/hook")
		if st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{}); st != 422 {
			t.Fatalf("%d %v", st, body)
		}
	})
}

// TestWebhookSchemaIsolation ports TestWebhookSchemaIsolation: every route reads and writes the
// tenant schema the authenticator resolves, never public.
func TestWebhookSchemaIsolation(t *testing.T) {
	r := newWebhookRig(t, webhookDB(t))
	tenantHooks := fq.TableExplicit("webhooks", webhookTenant)
	hooks := func(bankID string) string { return "/v1/default/banks/" + bankID + "/webhooks" }
	seedPublicID := func(bankID, id, url string) {
		r.exec("INSERT INTO public.banks (bank_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING", bankID, bankID)
		r.exec(`INSERT INTO public.webhooks (id, bank_id, url, secret, event_types, enabled, created_at, updated_at)
			VALUES ($1, $2, $3, NULL, $4, true, NOW(), NOW())`, id, bankID, url, []string{"consolidation.completed"})
	}
	seedPublic := func(bankID string) string {
		id := ids.NewUUID().String()
		seedPublicID(bankID, id, "https://example.com/in-public")
		return id
	}
	publicURL := func(id string) string {
		c, err := r.pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		var u string
		if err := c.QueryRow(context.Background(), "SELECT url FROM public.webhooks WHERE id = $1", uuid.MustParse(id)).Scan(&u); err != nil {
			t.Fatal(err)
		}
		return u
	}

	t.Run("create_webhook_lands_in_resolved_schema", func(t *testing.T) {
		id := r.create(newBankID("http-wh-iso"), "https://example.com/iso")
		if !r.exists(tenantHooks, id) || r.exists("public.webhooks", id) {
			t.Fatal("webhook row not in the tenant schema only")
		}
	})
	t.Run("list_webhooks_reads_from_resolved_schema", func(t *testing.T) {
		bank := newBankID("http-wh-iso")
		id := r.create(bank, "https://example.com/in-target")
		public := seedPublic(bank)
		_, body := r.do("GET", hooks(bank), nil)
		if got := itemIDs(body); !slices.Contains(got, id) || slices.Contains(got, public) {
			t.Fatalf("listed %v", got)
		}
	})
	t.Run("update_webhook_targets_resolved_schema", func(t *testing.T) {
		bank := newBankID("http-wh-iso")
		id := r.create(bank, "https://example.com/before")
		seedPublicID(bank, id, "https://example.com/public-stale")
		st, body := r.do("PATCH", hooks(bank)+"/"+id, map[string]any{"url": "https://example.com/after"})
		if st != 200 || body["url"] != "https://example.com/after" {
			t.Fatalf("%d %v", st, body)
		}
		if u := publicURL(id); u != "https://example.com/public-stale" {
			t.Fatalf("public row changed: %s", u)
		}
	})
	t.Run("delete_webhook_targets_resolved_schema", func(t *testing.T) {
		bank := newBankID("http-wh-iso")
		id := r.create(bank, "https://example.com/iso")
		seedPublicID(bank, id, "https://example.com/public-survivor")
		st, body := r.do("DELETE", hooks(bank)+"/"+id, nil)
		if st != 200 || body["success"] != true {
			t.Fatalf("%d %v", st, body)
		}
		if r.exists(tenantHooks, id) || !r.exists("public.webhooks", id) {
			t.Fatal("delete did not target the tenant schema only")
		}
	})
	t.Run("list_deliveries_targets_resolved_schema", func(t *testing.T) {
		bank := newBankID("http-wh-iso")
		public := seedPublic(bank)
		if st, _ := r.do("GET", hooks(bank)+"/"+public+"/deliveries", nil); st != 404 {
			t.Fatalf("public webhook found: %d", st)
		}
	})
	t.Run("list_deliveries_returns_rows_from_resolved_schema", func(t *testing.T) {
		bank := newBankID("http-wh-iso")
		id := r.create(bank, "https://example.com/iso")
		del := r.insertDelivery(bank, id, map[string]any{"url": "https://example.com/iso", "event_type": "consolidation.completed",
			"payload": "{}", "webhook_id": id}, "{}")
		r.exec("INSERT INTO public.banks (bank_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING", bank, bank)
		r.exec(`INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, retry_count, task_payload, created_at, updated_at)
			VALUES ($1, $2, 'webhook_delivery', 'completed', 0, $3::jsonb, now(), now())`, ids.NewUUID(), bank, `{"webhook_id": "`+id+`"}`)
		_, body := r.do("GET", hooks(bank)+"/"+id+"/deliveries", nil)
		if got := itemIDs(body); len(got) != 1 || got[0] != del {
			t.Fatalf("deliveries %v", got)
		}
	})
}
