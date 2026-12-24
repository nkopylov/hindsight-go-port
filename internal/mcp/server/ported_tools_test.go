package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports of the transport-level tests of tests/test_mcp_tools.py (TestBankToolFiltering,
// TestMcpCallLogging, TestRenamedPageTools), the legacy-token test of test_mcp_endpoint_routing.py
// that passes on the prod freeze, and the two config tests of test_mcp_server_instructions.py.

// configBackend answers mcp_enabled_tools from one bank config and counts the lookups; bankless
// resolves every bank to none, the reference's bank_id_resolver returning None.
type configBackend struct {
	echoBackend
	enabled  []string
	schema   string
	bankless bool

	mu      sync.Mutex
	lookups int
}

func (b *configBackend) AuthenticateMCP(ctx context.Context, rc *engine.RequestContext) (string, error) {
	if b.schema != "" {
		return b.schema, nil
	}
	return b.echoBackend.AuthenticateMCP(ctx, rc)
}

func (b *configBackend) ResolveAlias(ctx context.Context, rc *engine.RequestContext, bank string) (string, error) {
	if b.bankless {
		return "", nil
	}
	return b.echoBackend.ResolveAlias(ctx, rc, bank)
}

func (b *configBackend) EnabledTools(context.Context, *engine.RequestContext, string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lookups++
	return b.enabled, nil
}

func configHandler(b *configBackend, a Auditor, tools ...string) *Handler {
	o := optionsFor("", &b.echoBackend, a)
	o.Backend = b
	o.Catalog.EnabledTools = &tools
	return New(o)
}

func captureLogs(t *testing.T) *bytes.Buffer {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

func logLines(logs *bytes.Buffer, prefix string) []string {
	var out []string
	for _, l := range strings.Split(logs.String(), "\n") {
		if _, msg, ok := strings.Cut(l, `msg="`); ok && strings.HasPrefix(msg, prefix) {
			out = append(out, msg)
		}
	}
	return out
}

func TestPortedBankToolFiltering(t *testing.T) {
	t.Run("test_disallowed_tool_raises_error", func(t *testing.T) {
		b := &configBackend{enabled: []string{"retain"}}
		c := newClient(t, configHandler(b, nil, "retain", "recall"), "/mcp/test-bank/")
		if got := c.toolNames(); !slices.Equal(got, []string{"retain"}) {
			t.Errorf("visible %v", got)
		}
		if text, isErr := c.call("recall", `{"query":"q"}`); !isErr || text != "Unknown tool: 'recall'" {
			t.Errorf("hidden recall: %q %v", text, isErr)
		}
	})
	t.Run("test_allowed_tool_remains_visible", func(t *testing.T) {
		b := &configBackend{enabled: []string{"retain", "recall"}}
		if got := newClient(t, configHandler(b, nil, "retain", "recall"), "/mcp/test-bank/").toolNames(); !slices.Equal(got, []string{"retain", "recall"}) {
			t.Errorf("visible %v", got)
		}
	})
	t.Run("test_no_filter_when_mcp_enabled_tools_absent", func(t *testing.T) {
		b := &configBackend{}
		if got := newClient(t, configHandler(b, nil, "retain", "recall"), "/mcp/test-bank/").toolNames(); !slices.Equal(got, []string{"retain", "recall"}) {
			t.Errorf("visible %v", got)
		}
	})
	t.Run("test_filter_skipped_when_no_bank_id", func(t *testing.T) {
		b := &configBackend{enabled: []string{"retain"}, bankless: true}
		if got := newClient(t, configHandler(b, nil, "retain", "recall"), "/mcp/").toolNames(); !slices.Contains(got, "recall") {
			t.Errorf("visible %v", got)
		}
		if b.lookups != 0 {
			t.Errorf("bank config read %d times", b.lookups)
		}
	})
}

// disabledAudit is the reference's AuditLogger(enabled=False) over a bank config of {}: the
// destructive-op line still comes from the real logger.
type disabledAudit struct{ *audit.Logger }

func (disabledAudit) ShouldLog(context.Context, string, *string) bool { return false }

func TestPortedMcpCallLogging(t *testing.T) {
	cfg := &config.Config{}
	cfg.Static.DatabaseSchema = "public"
	logger := audit.NewLogger(engine.New(cfg, nil, apikey.Key{}, nil))

	t.Run("test_delete_bank_logged_with_audit_disabled", func(t *testing.T) {
		logs := captureLogs(t)
		b := &configBackend{schema: "tenant_x"}
		c := newClient(t, configHandler(b, disabledAudit{logger}, "delete_bank"), "/mcp/test-bank/")
		if _, isErr := c.call("delete_bank", `{}`); isErr {
			t.Fatal("delete_bank failed")
		}
		ops := logLines(logs, "destructive_op action=delete_bank")
		if len(ops) != 1 || !strings.HasPrefix(ops[0], "destructive_op action=delete_bank bank=test-bank transport=mcp") ||
			!strings.Contains(ops[0], "schema=tenant_x") || !strings.Contains(ops[0], "status=ok") {
			t.Errorf("destructive_op lines %q", ops)
		}
		if got := logLines(logs, "mcp tool=delete_bank bank=test-bank status=ok"); len(got) != 1 {
			t.Errorf("tool lines %q", got)
		}
	})
	t.Run("test_read_tool_named_but_not_destructive", func(t *testing.T) {
		logs := captureLogs(t)
		c := newClient(t, configHandler(&configBackend{}, disabledAudit{logger}, "list_tags"), "/mcp/test-bank/")
		c.call("list_tags", `{}`)
		if got := logLines(logs, "mcp tool=list_tags bank=test-bank status=ok"); len(got) != 1 {
			t.Errorf("tool lines %q", got)
		}
		if got := logLines(logs, "destructive_op"); len(got) != 0 {
			t.Errorf("destructive_op lines %q", got)
		}
	})
	t.Run("test_write_tool_missing_from_old_allowlist_is_audited", func(t *testing.T) {
		a := &recAudit{}
		c := newClient(t, configHandler(&configBackend{}, a, "sync_retain"), "/mcp/test-bank/")
		c.call("sync_retain", `{"content":"hello"}`)
		if len(a.records) != 1 {
			t.Fatalf("%d audit rows", len(a.records))
		}
		r := a.records[0]
		if r.Action != "sync_retain" || r.Transport != "mcp" || pyStrOpt(r.BankID) != "test-bank" {
			t.Errorf("row %s %s %s", r.Action, r.Transport, pyStrOpt(r.BankID))
		}
	})
}

func TestPortedRenamedPageTools(t *testing.T) {
	t.Run("test_old_name_resolves_to_new_tool_and_is_not_listed", func(t *testing.T) {
		var renamed []string
		for _, n := range catalog.Renamed {
			renamed = append(renamed, n)
		}
		b := &configBackend{}
		c := newClient(t, configHandler(b, nil, renamed...), "/mcp/")
		for old, name := range catalog.Renamed {
			if _, isErr := c.call(old, `{"query":"q","page_id":"kp-1","name":"n","node_id":"kp-1","source_query":"s"}`); isErr {
				t.Errorf("%s refused", old)
				continue
			}
			if got := b.calls[len(b.calls)-1]; got.Tool != name || got.CalledAs != old {
				t.Errorf("%s ran %s", old, got.Tool)
			}
		}
		if got := c.toolNames(); !sameStrings(got, renamed) {
			t.Errorf("listed %v", got)
		}
	})
	t.Run("test_old_name_respects_the_bank_allow_list", func(t *testing.T) {
		b := &configBackend{enabled: []string{"recall"}}
		c := newClient(t, configHandler(b, nil, "get_page", "recall"), "/mcp/")
		if text, isErr := c.call("get_knowledge_page", `{"page_id":"kp-1"}`); !isErr || text != "Unknown tool: 'get_knowledge_page'" {
			t.Errorf("%q %v", text, isErr)
		}
	})
}

func sameStrings(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// test_mcp_endpoint_routing.py::test_mcp_rejects_wrong_mcp_token_even_if_matches_tenant_key.
func TestPortedLegacyTokenRefusesTenantKey(t *testing.T) {
	tok := "mcp-secret-token"
	h := testHandler(&echoBackend{}, func(o *Options) { o.AuthToken = &tok })
	srv := httptest.NewServer(h)
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	for _, path := range []string{"/mcp/", "/mcp/kb/k/"} {
		st, _, body := r.send("POST", path, [][2]string{{"Authorization", "Bearer tenant-secret-key"},
			{"Content-Type", "application/json"}, {"Accept", "application/json, text/event-stream"}},
			[]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`), false)
		if st != 401 {
			t.Fatalf("%s: status %d %s", path, st, body)
		}
	}
}

// test_mcp_server_instructions.py: the two tests that write the bank config, through the resolver's
// validation of a config update.
func TestPortedServerInstructionsConfig(t *testing.T) {
	r := configresolver.New(&config.Config{}, nil, fq.Names{Configured: "public"})
	validate := func(v any) error {
		u := pyjson.NewOrderedMap()
		u.Set("mcp_server_instructions", v)
		_, err := r.Validate(context.Background(), "b", u, pyjson.NewOrderedMap())
		return err
	}
	const maxChars = 4000
	t.Run("test_instructions_longer_than_the_cap_are_rejected", func(t *testing.T) {
		if err := validate(strings.Repeat("x", maxChars)); err != nil {
			t.Fatalf("at the cap: %v", err)
		}
		if err := validate(strings.Repeat("x", maxChars+1)); err == nil || !strings.Contains(err.Error(), "mcp_server_instructions must be at most") {
			t.Errorf("over the cap: %v", err)
		}
	})
	t.Run("test_non_string_instructions_are_rejected", func(t *testing.T) {
		v := pyjson.NewOrderedMap()
		v.Set("text", "not a string")
		if err := validate(v); err == nil || !strings.Contains(err.Error(), "mcp_server_instructions must be a string") {
			t.Errorf("err %v", err)
		}
	})
}

// test_mcp_routing.py::test_legacy_token_401_carries_bearer_challenge (10dbdc474): status and body
// are unchanged, and the 401 carries a Bearer challenge.
func TestPortedLegacyToken401Challenge(t *testing.T) {
	tok := "the-token"
	srv := httptest.NewServer(testHandler(&echoBackend{}, func(o *Options) { o.AuthToken = &tok }))
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	for _, tc := range []struct{ authorization, message, challenge string }{
		{"", "Authorization header required", "Bearer"},
		{"Bearer wrong", "Invalid authentication token", `Bearer error="invalid_token"`},
	} {
		hs := [][2]string{{"Content-Type", "application/json"}}
		if tc.authorization != "" {
			hs = append(hs, [2]string{"Authorization", tc.authorization})
		}
		st, h, body := r.send("POST", "/mcp/", hs, []byte(`{}`), false)
		if st != 401 || h.Get("WWW-Authenticate") != tc.challenge || h.Get("Content-Type") != "application/json" {
			t.Errorf("%q: %d %v", tc.authorization, st, h)
		}
		if want := `{"error": "` + tc.message + `"}`; string(body) != want {
			t.Errorf("%q: body %s, want %s", tc.authorization, body, want)
		}
	}
}

// test_mcp_server_instructions.py (f964e8428): the initialize result of a single-bank connection
// carries the bank's stripped mcp_server_instructions as its last key; no text, a blank or
// non-string value, a failed lookup and the multi-bank endpoint send none.
func TestPortedServerInstructionsOnInitialize(t *testing.T) {
	srv := httptest.NewServer(testHandler(&echoBackend{}))
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	init := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	for _, tc := range []struct {
		path   string
		header [][2]string
		want   string
	}{
		{"/mcp/withinstr/", nil, `,"instructions":"Bank instr — для withinstr"`},
		{"/mcp/blankinstr/", nil, ``},
		{"/mcp/intinstr/", nil, ``},
		{"/mcp/failinstr/", nil, ``},
		{"/mcp/b1/", nil, ``},
		{"/mcp/", [][2]string{{"X-Bank-Id", "withinstr"}}, ``},
	} {
		hs := append([][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"}}, tc.header...)
		st, _, body := r.send("POST", tc.path, hs, init, false)
		msg := string(sseMessage(t, body))
		if st != 200 || !strings.HasSuffix(msg, `"serverInfo":{"name":"hindsight-mcp-server","version":"1.4.1"}`+tc.want+`}}`) {
			t.Errorf("%s: %d %s", tc.path, st, msg)
		}
	}
}

// test_mcp_server_instructions.py, the on_initialize hook tests (#7181): the initialize result of a
// bank with instructions carries them; without instructions it is the plain result.
func TestPortedServerInstructionsInitializeResult(t *testing.T) {
	srv := httptest.NewServer(testHandler(&echoBackend{}))
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	init := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	initialize := func(path string) string {
		hs := [][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"}}
		st, _, body := r.send("POST", path, hs, init, false)
		if st != 200 {
			t.Fatalf("%s: status %d", path, st)
		}
		return string(sseMessage(t, body))
	}
	plain := `"serverInfo":{"name":"hindsight-mcp-server","version":"1.4.1"}}}`
	t.Run("test_initialize_result_returned_by_the_middleware_carries_the_instructions", func(t *testing.T) {
		if msg := initialize("/mcp/withinstr/"); !strings.HasSuffix(msg, `,"instructions":"Bank instr — для withinstr"}}`) {
			t.Errorf("%s", msg)
		}
	})
	t.Run("test_initialize_result_is_untouched_without_instructions", func(t *testing.T) {
		if msg := initialize("/mcp/b1/"); !strings.HasSuffix(msg, plain) || strings.Contains(msg, "instructions") {
			t.Errorf("%s", msg)
		}
	})
}
