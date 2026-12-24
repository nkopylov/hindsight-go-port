//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

// TestTenantsStayApart gives two users banks of the same name: each row, the audit log's too, is in its user's schema.
func TestTenantsStayApart(t *testing.T) {
	ctx, url := context.Background(), dbtest.URL(t)
	schemas := []string{"tenants_it_ada", "tenants_it_bruno_b"}
	env := []string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:1/v1", "HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:1/v1",
		"HINDSIGHT_API_AUDIT_LOG_ENABLED=true", "HINDSIGHT_API_METRICS_INCLUDE_TENANT=true", "HINDSIGHT_API_DATABASE_SCHEMA=tenants_it_base", "HINDSIGHT_API_TENANT_SCHEMA_PREFIX=tenants_it",
		"HINDSIGHT_API_TENANT_EXTENSION=hindsight_ext_static_keys_tenant:StaticKeysTenantExtension",
		"HINDSIGHT_API_TENANT_USERS=ada:ka,ada:ka2,bruno-b:kb"}
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := apikey.FromEnv(env, cfg.Static.DatabaseSchema)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.FromConfig(&cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.OptionsFromConfig(&cfg.Static, url, "tenants-it"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	query := func(sql string) (n int) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if err := c.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append(slices.Clone(schemas), cfg.Static.DatabaseSchema) {
		if _, err := c.Exec(ctx, "DROP SCHEMA IF EXISTS "+s+" CASCADE"); err != nil {
			t.Fatal(err)
		}
	}
	c.Release()
	startup := func(ctx context.Context, name string) error {
		_, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{name}, Configured: cfg.Static.DatabaseSchema, Dim: 1536, RunMigrations: true})
		return err
	}
	if err := startup(ctx, cfg.Static.DatabaseSchema); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(cfg, p, auth, clock.Real{})
	var provisioned atomic.Int32
	eng.Provision = func(ctx context.Context, name string) error {
		provisioned.Add(1)
		return startup(ctx, name)
	}
	reg := metrics.NewWith(metrics.FromConfig(metrics.ServiceAPI, &cfg.Static))
	s, err := New(Deps{Engine: eng, Config: cfg, Metrics: reg, Started: clock.MonoNow(), Embeddings: emb})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	do := func(key, method, path, body string) (int, string) {
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
		}
		return resp.StatusCode, string(raw)
	}
	for _, key := range []string{"", "ka3"} {
		if st, body := do(key, "GET", "/v1/default/banks", ""); st != 401 || provisioned.Load() != 0 {
			t.Fatalf("key %q: %d %s", key, st, body)
		}
	}
	var wg sync.WaitGroup
	for _, key := range []string{"ka", "ka2", "kb", "kb"} {
		wg.Go(func() {
			if st, body := do(key, "PUT", "/v1/default/banks/same", `{"mission": "of `+key[:2]+`"}`); st != 200 {
				t.Errorf("%s: %d %s", key, st, body)
			}
		})
	}
	wg.Wait()
	if n := provisioned.Load(); n != 2 {
		t.Fatalf("%d schemas provisioned, want 2", n)
	}
	for key, other := range map[string]string{"ka": "of kb", "kb": "of ka"} {
		if st, body := do(key, "POST", "/v1/default/banks/same/memories", `{"async": true, "items": [{"content": "x"}]}`); st != 200 {
			t.Fatalf("%s: %d %s", key, st, body)
		}
		if st, body := do(key, "GET", "/v1/default/banks", ""); st != 200 || strings.Contains(body, other) || !json.Valid([]byte(body)) {
			t.Fatalf("%s: %d %s", key, st, body)
		}
	}
	for i, s := range schemas {
		user, key := auth.Tenants()[i].ID, []string{"ka", "kb"}[i]
		caller, err := auth.Authenticate(ctx, &key)
		if err != nil {
			t.Fatal(err)
		}
		if n := query(fmt.Sprintf(`SELECT count(*) FROM %s.async_operations WHERE task_payload->>'_tenant_id' = '%s' AND task_payload->>'_api_key_id' = '%s'`,
			s, user, caller.KeyID)); n != 1 {
			t.Errorf("%s: %d tasks carry the user and the key", s, n)
		}
		const want = 3
		for deadline := time.Now().Add(5 * time.Second); query("SELECT count(*) FROM "+s+".audit_log") < want; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d audit rows, want %d", s, query("SELECT count(*) FROM "+s+".audit_log"), want)
			}
		}
	}
	page, err := reg.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range schemas {
		if !regexp.MustCompile(`http_duration_seconds_count.*/memories".*tenant="` + s + `"`).Match(page) {
			t.Errorf("no HTTP metric of %s", s)
		}
	}
	for _, table := range []string{"banks", "async_operations", "audit_log"} {
		if n := query("SELECT count(*) FROM " + cfg.Static.DatabaseSchema + "." + table); n != 0 {
			t.Errorf("%d rows of %s in the base schema", n, table)
		}
	}
}
