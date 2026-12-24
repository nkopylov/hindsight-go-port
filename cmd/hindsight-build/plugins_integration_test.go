//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/fakellm"
)

// TestPlugins builds a server with the plugins of testdata/acme, a module of its own, and uses every one of them.
func TestPlugins(t *testing.T) {
	ctx, url, bin := context.Background(), dbtest.URL(t), t.TempDir()
	if err := run(ctx, []string{"--server", "../..", "--with", "./testdata/acme", "-o", bin}, io.Discard, os.Stderr); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	sql := func(q string, to any) {
		t.Helper()
		if err := conn.QueryRow(ctx, q).Scan(to); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range []string{"DROP SCHEMA IF EXISTS acme_ada CASCADE", "DROP SCHEMA IF EXISTS acme_bruno CASCADE",
		"DROP SCHEMA IF EXISTS acme_carla CASCADE", "DROP SCHEMA IF EXISTS acme CASCADE", "CREATE SCHEMA acme",
		"CREATE TABLE acme.users (name text PRIMARY KEY)", "INSERT INTO acme.users VALUES ('carla')"} {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	fake, err := fakellm.New(fakellm.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			var in struct{ Model string }
			_ = json.Unmarshal(raw, &in)
			mu.Lock()
			calls = append(calls, in.Model+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+" "+r.Header.Get("X-Acme-Operation"))
			if strings.Contains(string(raw), "Bluebird") {
				t.Error("the model saw a code name")
			}
			mu.Unlock()
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		fake.Handler().ServeHTTP(w, r)
	}))
	defer model.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	_, port, _ := net.SplitHostPort(addr)
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_HOST=127.0.0.1", "HINDSIGHT_API_PORT=" + port,
		"HINDSIGHT_API_BASE_PATH=/mem", "HINDSIGHT_API_MCP_STATELESS=true", "HINDSIGHT_API_SKIP_LLM_VERIFICATION=true",
		"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_MODEL=server-model", "HINDSIGHT_API_LLM_API_KEY=k-server", "HINDSIGHT_API_LLM_BASE_URL=" + model.URL + "/v1",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=x", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=" + model.URL + "/v1",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false",
		"HINDSIGHT_API_TENANT_EXTENSION=acme", "HINDSIGHT_API_TENANT_SECRET=s3cret", "HINDSIGHT_API_EXTENSION_PASSTHROUGH_HEADERS=X-Acme-User",
		"HINDSIGHT_API_LLM_REQUEST_EXTENSION=acme", "HINDSIGHT_API_LLM_REQUEST_URL=" + model.URL + "/v1",
		"HINDSIGHT_API_MEMORY_DEFENSE_EXTENSION=acme", "HINDSIGHT_API_HTTP_EXTENSION=acme", "HINDSIGHT_API_MCP_EXTENSION=acme",
		"HINDSIGHT_API_OPERATION_VALIDATOR_EXTENSION=acme"}
	program := func(name string, env []string, args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, filepath.Join(bin, name), args...)
		c.Dir, c.Env = bin, env
		return c
	}
	for _, bad := range []struct{ setting, want string }{
		{"HINDSIGHT_API_TENANT_SECRET=", "HINDSIGHT_API_TENANT_SECRET is required"},
		{"HINDSIGHT_API_HTTP_EXTENSION=other", "HINDSIGHT_API_HTTP_EXTENSION=other (only acme)"},
	} {
		if out, err := program("hindsight-api", append(slices.Clone(env), bad.setting), "check-config").CombinedOutput(); err == nil || !strings.Contains(string(out), bad.want) {
			t.Errorf("%s: %v %s", bad.setting, err, out)
		}
	}
	var log bytes.Buffer
	srv := program("hindsight-api", env)
	srv.Stdout, srv.Stderr = &log, &log
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = srv.Process.Signal(os.Interrupt)
		_ = srv.Wait()
		if t.Failed() {
			t.Log(log.String())
		}
	}()
	base := "http://" + addr
	do := func(user, method, path, body string, header ...string) (int, string, http.Header) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.Header.Set("Authorization", "Bearer s3cret")
			req.Header.Set("X-Acme-User", user)
		}
		for i := 0; i < len(header); i += 2 {
			req.Header.Add(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err.Error(), nil
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw), resp.Header
	}
	want := func(name string, wantStatus int, wantBody string, status int, body string, _ http.Header) {
		t.Helper()
		if status != wantStatus || !strings.Contains(body, wantBody) {
			t.Errorf("%s: %d %s, want %d %s", name, status, body, wantStatus, wantBody)
		}
	}
	for i := 0; ; i++ {
		if st, _, _ := do("", "GET", "/mem/health", ""); st == 200 {
			break
		} else if i == 300 {
			t.Fatalf("the server did not start: %s", log.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	var n int
	sql("SELECT count(*) FROM pg_tables WHERE schemaname = 'acme_carla' AND tablename = 'memory_units'", &n)
	if n != 1 {
		t.Error("the schema of a listed tenant was not made at the start")
	}

	call := func(user, method, path, body string, header ...string) (int, string, http.Header) {
		t.Helper()
		return do(user, method, "/mem"+path, body, header...)
	}
	banks := "/v1/default/banks/"
	policy := `{"updates":{"memory_defense":{"enabled":true,"rules":[{"on":"acme","action":"redact"}]}}}`
	retain := func(user, bank, text string) (int, string, http.Header) {
		t.Helper()
		return call(user, "POST", banks+bank+"/memories", `{"items":[{"content":"`+text+`","document_id":"d"}]}`)
	}
	s, b, h := call("", "GET", banks[:len(banks)-1], "")
	want("nobody", 401, "Authentication failed: not from the proxy", s, b, h)
	s, b, h = call("ada", "GET", banks[:len(banks)-1], "", "X-Acme-User", "bruno")
	want("a header sent twice", 401, "not from the proxy", s, b, h)
	s, b, h = call("broken", "GET", banks[:len(banks)-1], "")
	want("a sign-in that fails", 500, "", s, b, h)
	for _, user := range []string{"ada", "bruno"} {
		s, b, h = call(user, "PUT", banks+"own", `{}`)
		want("create", 200, "", s, b, h)
	}
	s, b, h = retain("ada", "own", "Ada likes tea.")
	want("retain", 200, `"success":true`, s, b, h)
	s, b, h = call("bruno", "GET", banks+"own/memories/list", "")
	want("another user", 200, `"total":0`, s, b, h)
	s, b, h = retain("ada", "strong", "Ada likes coffee.")
	want("another model", 200, `"success":true`, s, b, h)
	s, b, h = retain("ada", "forbidden", "Ada likes water.")
	want("a refused model", 500, "", s, b, h)
	mu.Lock()
	if want := []string{"server-model k-acme_ada retain", "acme-strong k-strong "}; !slices.Equal(slices.Compact(slices.Clone(calls)), want) {
		t.Errorf("the model was called with %q, want %q", calls, want)
	}
	mu.Unlock()

	s, b, h = call("ada", "GET", banks+"own/memories/list", "")
	want("a reviewed memory", 200, `"by:ada"`, s, b, h)
	s, b, h = call("ada", "POST", banks+"own/memories/recall", `{"query":"tea"}`)
	want("recall", 200, "", s, b, h)
	s, b, h = call("bruno", "POST", banks+"own/memories/recall", `{"query":"tea"}`)
	want("a refused recall", 402, "recall is not in the trial", s, b, h)
	s, b, h = call("ada", "POST", banks+"own/memories", `{"items":[{"content":"Ada likes cake.","document_id":"cake"}],"async":true}`)
	want("a retain in the background", 200, "operation_id", s, b, h)
	for i := 0; ; i++ {
		if sql("SELECT count(*) FROM acme.retains WHERE name = 'ada' AND operation <> '' AND tokens > 0", &n); n == 1 {
			break
		} else if i == 200 {
			t.Error("the validator was not told of the retain in the background")
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	s, b, h = call("ada", "GET", banks+"own/config", "")
	want("the tenant's setting", 200, `"retain_mission":"Notes of ada"`, s, b, h)
	want("every setting", 200, `"retain_extraction_mode"`, s, b, h)
	s, b, h = call("bruno", "GET", banks+"own/config", "")
	want("the visible setting", 200, `{"bank_id":"own","config":{"retain_mission":"Notes of bruno"}`, s, b, h)
	s, b, h = call("bruno", "PATCH", banks+"own/config", `{"updates":{"retain_mission":"Mine","retain_extraction_mode":"verbose"}}`)
	want("a setting out of reach", 400, "Not allowed to modify fields: ['retain_extraction_mode']. Your permissions allow: ['retain_mission']...", s, b, h)
	s, b, h = call("bruno", "PATCH", banks+"own/config", `{"updates":{"retain_mission":"Mine"}}`)
	want("a setting of the bank", 200, `"config":{"retain_mission":"Mine"}`, s, b, h)

	s, b, h = call("ada", "PUT", banks+"guarded", `{}`)
	want("create", 200, "", s, b, h)
	s, b, h = call("ada", "PATCH", banks+"guarded/config", policy)
	want("policy", 200, "", s, b, h)
	s, b, h = retain("ada", "guarded", "CLASSIFIED: the launch is on Monday.")
	want("a blocked item", 422, "company secret", s, b, h)
	s, b, h = retain("ada", "guarded", "Ada works on Bluebird in Berlin.")
	want("a redacted item", 200, "", s, b, h)
	s, b, h = call("ada", "GET", banks+"guarded/documents/d", "")
	want("the stored text", 200, "[project]", s, b, h)
	if strings.Contains(b, "Bluebird") {
		t.Errorf("the document keeps the code name: %s", b)
	}

	s, b, h = call("", "GET", "/ext/banks/own/size", "")
	want("a route without a key", 401, "not from the proxy", s, b, h)
	s, b, h = call("bruno", "GET", "/ext/banks/own/size", "")
	want("a route", 200, "0 memories", s, b, h)
	s, b, h = call("", "GET", "/.well-known/acme", "")
	want("a root route", 200, "acme", s, b, h)
	s, b, h = call("ada", "GET", "/ext/nothing", "")
	want("no route", 404, `{"detail":"Not Found"}`, s, b, h)

	rpc := func(user, method, params string) (int, string, http.Header) {
		t.Helper()
		return do(user, "POST", "/mcp/own/", `{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`, "Accept", "application/json, text/event-stream")
	}
	s, b, h = rpc("", "tools/list", "{}")
	want("MCP without a key", 401, "not from the proxy", s, b, h)
	if h.Get("WWW-Authenticate") != `Bearer realm="acme"` {
		t.Errorf("challenge %q", h.Get("WWW-Authenticate"))
	}
	s, b, h = rpc("ada", "tools/list", "{}")
	want("the tool", 200, `"acme_greet","description":"Greets a person.","inputSchema":{"type":"object"`, s, b, h)
	want("the server's own tools", 200, `"name":"recall"`, s, b, h)
	if strings.Contains(b, `"name":"delete_bank"`) {
		t.Error("the hidden tool is listed")
	}
	s, b, h = rpc("ada", "tools/call", `{"name":"acme_greet","arguments":{"name":"Ada"}}`)
	want("a call", 200, "Hello Ada, call 1 in own for ada", s, b, h)
	s, b, h = rpc("ada", "tools/call", `{"name":"acme_greet","arguments":{}}`)
	want("a failed call", 200, "name is missing", s, b, h)

	if _, err := conn.Exec(ctx, "DROP SCHEMA acme_carla CASCADE"); err != nil {
		t.Fatal(err)
	}
	if out, err := program("hindsight-admin", env, "run-db-migration").CombinedOutput(); err != nil {
		t.Errorf("run-db-migration: %v %s", err, out)
	}
	sql("SELECT count(*) FROM pg_tables WHERE schemaname = 'acme_carla' AND tablename = 'memory_units'", &n)
	if n != 1 {
		t.Error("run-db-migration left out a tenant of the plugin")
	}
}
