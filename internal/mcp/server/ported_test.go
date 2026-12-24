package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// client is one MCP session against a test handler.
type client struct {
	t    *testing.T
	r    *replayer
	path string
	hs   [][2]string
}

func newClient(t *testing.T, h *Handler, path string, extra ...[2]string) *client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	sid := r.session(path, extra)
	hs := append([][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"},
		{"Mcp-Session-Id", sid}, {"Mcp-Protocol-Version", "2025-06-18"}}, extra...)
	return &client{t: t, r: r, path: path, hs: hs}
}

func (c *client) rpc(method, params string) map[string]any {
	c.t.Helper()
	body := `{"jsonrpc":"2.0","id":7,"method":"` + method + `"`
	if params != "" {
		body += `,"params":` + params
	}
	st, _, out := c.r.send("POST", c.path, c.hs, []byte(body+"}"), false)
	if st != 200 {
		c.t.Fatalf("%s: %d %s", method, st, out)
	}
	msgs := sseData(out)
	if len(msgs) != 1 {
		c.t.Fatalf("%s: %q", method, out)
	}
	return msgs[0].(map[string]any)
}

func (c *client) toolNames() []string {
	var names []string
	for _, tl := range c.rpc("tools/list", "")["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tl.(map[string]any)["name"].(string))
	}
	return names
}

func (c *client) tools() map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, tl := range c.rpc("tools/list", "")["result"].(map[string]any)["tools"].([]any) {
		m := tl.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

func (c *client) call(name, args string) (string, bool) {
	c.t.Helper()
	res := c.rpc("tools/call", `{"name":"`+name+`","arguments":`+args+`}`)["result"].(map[string]any)
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
}

func testHandler(b *echoBackend, set ...func(*Options)) *Handler {
	o := optionsFor("", b, nil)
	for _, f := range set {
		f(&o)
	}
	return New(o)
}

// test_mcp_routing.py::test_mcp_context_variable and test_mcp_tools_use_context_bank_id: the
// bank of the request reaches the tool, and no request state outlives its request.
func TestPortedContextBank(t *testing.T) {
	b := &echoBackend{}
	h := testHandler(b)
	c := newClient(t, h, "/mcp/", [2]string{"X-Bank-Id", "context-bank-id"})
	if text, isErr := c.call("retain", `{"content":"test content","context":"test_context"}`); isErr || !strings.Contains(text, "bank=context-bank-id") {
		t.Fatalf("%q %v", text, isErr)
	}
	if got := b.calls[len(b.calls)-1]; got.Bank != "context-bank-id" || got.Tool != "retain" || got.Endpoint != Multi {
		t.Fatalf("%+v", got)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.states) != 0 {
		t.Fatalf("request state left behind: %d", len(h.states))
	}
}

// test_mcp_routing.py::test_path_parsing_logic and test_routing_logic_from_url_path.
func TestPortedPathParsing(t *testing.T) {
	cases := []struct {
		path     string
		endpoint Endpoint
		bank     string
		rest     string
	}{
		{"/my-bank/", Single, "my-bank", "/"},
		{"/my-bank", Single, "my-bank", "/"},
		{"/", Multi, "", "/"},
		{"/user_12345/", Single, "user_12345", "/"},
		{"/my-bank/some/path", Single, "my-bank", "/some/path"},
		{"/alice/messages", Single, "alice", "/messages"},
		{"/my-agent-123/", Single, "my-agent-123", "/"},
		{"/sse/", Single, "sse", "/"},
		{"/messages/", Single, "messages", "/"},
		{"/kb/", Single, "kb", "/"},
		{"/kb/k1/", Knowledge, "k1", "/"},
		{"/kb/k1", Knowledge, "k1", "/"},
		{"/kb//", Single, "kb", "//"},
	}
	for _, c := range cases {
		ep, bank, rest := route(c.path)
		if ep != c.endpoint || bank != c.bank || rest != c.rest {
			t.Errorf("%s: got %s %q %q, want %s %q %q", c.path, ep, bank, rest, c.endpoint, c.bank, c.rest)
		}
	}
}

// test_mcp_routing.py::test_api_key_context_variable, test_mcp_tools_propagate_api_key and the
// API-key half of test_mcp_tools_propagate_tenant_id_and_api_key_id: the bearer token reaches
// the tool's RequestContext. tenant_id and api_key_id come from metering extensions the port
// does not load, so the built-in authenticators leave them unset as the reference's do.
func TestPortedAPIKeyPropagation(t *testing.T) {
	for _, header := range []string{"Bearer hsk_test_key", "hsk_test_key", "Bearer  hsk_test_key "} {
		b := &echoBackend{}
		c := newClient(t, testHandler(b), "/mcp/test-bank/", [2]string{"Authorization", header})
		c.call("retain", `{"content":"test content"}`)
		got := b.calls[len(b.calls)-1].RC
		if got == nil || got.APIKey == nil || *got.APIKey != "hsk_test_key" || got.MCPAuthenticated {
			t.Fatalf("%q: %+v", header, got)
		}
	}
	b := &echoBackend{}
	c := newClient(t, testHandler(b), "/mcp/test-bank/")
	c.call("retain", `{"content":"x"}`)
	if got := b.calls[len(b.calls)-1].RC; got.APIKey != nil {
		t.Fatalf("no header gave key %q", *got.APIKey)
	}
	tok := "tok-legacy"
	b = &echoBackend{}
	c = newClient(t, testHandler(b, func(o *Options) { o.AuthToken = &tok }), "/mcp/b/", [2]string{"Authorization", "Bearer tok-legacy"})
	c.call("retain", `{"content":"x"}`)
	if got := b.calls[len(b.calls)-1].RC; !got.MCPAuthenticated || got.APIKey == nil || *got.APIKey != tok {
		t.Fatalf("legacy token: %+v", got)
	}
}

var bankScoped = []string{"retain", "recall", "reflect", "list_mental_models", "get_mental_model", "create_mental_model",
	"update_mental_model", "delete_mental_model", "refresh_mental_model"}

// test_mcp_routing.py::test_multi_bank_mode_exposes_all_tools,
// test_single_bank_mode_excludes_bank_management_tools, test_multi_bank_mode_tools_have_bank_id_param,
// test_single_bank_mode_tools_no_bank_id_param, test_middleware_handles_both_endpoints.
func TestPortedModes(t *testing.T) {
	h := testHandler(&echoBackend{})
	multi := newClient(t, h, "/mcp/").tools()
	single := newClient(t, h, "/mcp/b/").tools()
	for _, n := range append(slices.Clone(bankScoped), "list_banks", "create_bank") {
		if multi[n] == nil {
			t.Errorf("multi lacks %s", n)
		}
	}
	for _, n := range bankScoped {
		if single[n] == nil {
			t.Errorf("single lacks %s", n)
		}
		if !hasProperty(multi[n], "bank_id") {
			t.Errorf("multi %s has no bank_id", n)
		}
		if hasProperty(single[n], "bank_id") {
			t.Errorf("single %s has bank_id", n)
		}
	}
	for _, n := range []string{"list_banks", "create_bank"} {
		if single[n] != nil {
			t.Errorf("single offers %s", n)
		}
	}
}

func hasProperty(tool map[string]any, name string) bool {
	if tool == nil {
		return false
	}
	props, _ := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
	_, ok := props[name]
	return ok
}

// test_mcp_routing.py::test_registered_tool_sets_match_the_allowlists: multi lists every tool,
// single drops exactly the cross-bank and the knowledge ones, the knowledge-bank endpoint lists its own.
func TestPortedToolSets(t *testing.T) {
	h := testHandler(&echoBackend{})
	multi := newClient(t, h, "/mcp/").toolNames()
	single := newClient(t, h, "/mcp/b/").toolNames()
	kb := newClient(t, h, "/mcp/kb/k/").toolNames()
	if !slices.Equal(multi, catalog.Names) {
		t.Errorf("multi %v", multi)
	}
	var dropped []string
	for _, n := range multi {
		if !slices.Contains(single, n) && !catalog.KnowledgeTools[n] {
			dropped = append(dropped, n)
		}
	}
	slices.Sort(dropped)
	if !slices.Equal(dropped, []string{"create_bank", "get_bank_stats", "list_banks"}) {
		t.Errorf("multi - single = %v", dropped)
	}
	if !slices.Equal(kb, []string{"get_knowledge_bank", "delete_knowledge_bank", "search_knowledge_bank", "ingest_knowledge_text",
		"list_knowledge_documents", "get_knowledge_document", "delete_knowledge_document", "list_knowledge_tags"}) {
		t.Errorf("knowledge endpoint %v", kb)
	}
	for _, n := range single {
		if catalog.KnowledgeTools[n] {
			t.Errorf("single lists %s", n)
		}
	}
}

// test_mcp_routing.py::test_global_mcp_enabled_tools_filter_restricts_registered_tools,
// ..._none_exposes_all_tools, ..._intersects_with_single_bank_mode and
// test_global_mcp_enabled_tools_with_no_built_in_registers_no_built_in[True|False].
func TestPortedGlobalAllowlist(t *testing.T) {
	with := func(list ...string) func(*Options) {
		return func(o *Options) { o.Catalog.EnabledTools = &list }
	}
	if got := newClient(t, testHandler(&echoBackend{}, with("retain", "recall")), "/mcp/").toolNames(); !slices.Equal(got, []string{"retain", "recall"}) {
		t.Errorf("restricted %v", got)
	}
	if got := newClient(t, testHandler(&echoBackend{}), "/mcp/").toolNames(); len(got) != len(catalog.Names) {
		t.Errorf("unset: %d tools", len(got))
	}
	if got := newClient(t, testHandler(&echoBackend{}, with("retain", "recall", "list_banks")), "/mcp/b/").toolNames(); !slices.Equal(got, []string{"retain", "recall"}) {
		t.Errorf("single %v", got)
	}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	h := testHandler(&echoBackend{}, with("my_extension_tool"))
	for _, path := range []string{"/mcp/", "/mcp/b/"} {
		if got := newClient(t, h, path).toolNames(); len(got) != 0 {
			t.Errorf("%s: %v", path, got)
		}
	}
	if !strings.Contains(logs.String(), "matches no built-in tool") || !strings.Contains(logs.String(), "['my_extension_tool']") {
		t.Errorf("warning: %s", logs.String())
	}
}

// test_mcp_routing.py::test_mcp_instructions_append_to_retain_and_recall_descriptions.
func TestPortedInstructions(t *testing.T) {
	text := "Also store every action you take."
	list := []string{"retain", "recall", "reflect"}
	h := testHandler(&echoBackend{}, func(o *Options) { o.Catalog.Instructions = &text; o.Catalog.EnabledTools = &list })
	tools := newClient(t, h, "/mcp/").tools()
	suffix := "Additional instructions: " + text
	for name, want := range map[string]bool{"retain": true, "recall": true, "reflect": false} {
		if got := strings.Contains(tools[name]["description"].(string), suffix); got != want {
			t.Errorf("%s: suffix %v", name, got)
		}
	}
}

// test_mcp_server_version.py::test_mcp_server_reports_hindsight_version.
func TestPortedServerVersion(t *testing.T) {
	h := testHandler(&echoBackend{}, func(o *Options) { o.Version = version.API })
	srv := httptest.NewServer(h)
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client()}
	_, _, body := r.send("POST", "/mcp/", [][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"}},
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"v","version":"0"}}}`), false)
	info := sseData(body)[0].(map[string]any)["result"].(map[string]any)["serverInfo"].(map[string]any)
	if info["version"] != version.API || info["name"] != "hindsight-mcp-server" {
		t.Fatalf("%v", info)
	}
}

// bankTools is a backend whose banks carry their own mcp_enabled_tools.
type bankTools struct {
	echoBackend
	tools map[string][]string
}

func (b *bankTools) EnabledTools(_ context.Context, _ *engine.RequestContext, bank string) ([]string, error) {
	if bank == "k" {
		bank = "kb/k"
	}
	return b.tools[bank], nil
}

// test_mcp_tool_filtering.py::test_no_validator_returns_unfiltered, the bank-config half of
// test_bank_config_and_validator_compose, and renamed names in a bank's list (the validator
// layer is not ported).
func TestPortedBankEnabledTools(t *testing.T) {
	b := &bankTools{tools: map[string][]string{
		"open":    nil,
		"ceiling": {"recall", "reflect"},
		"renamed": {"get_knowledge_base_tree", "recall"},
		"kb/k":    {"recall", "search_knowledge_bank", "create_knowledge_bank"},
	}}
	o := optionsFor("", &b.echoBackend, nil)
	o.Backend = b
	h := New(o)
	for bank, want := range map[string][]string{
		"open":    nil,
		"ceiling": {"recall", "reflect"},
		"renamed": {"recall", "get_page_tree"},
		"kb/k":    {"search_knowledge_bank"},
	} {
		got := newClient(t, h, "/mcp/"+bank+"/").toolNames()
		if bank == "open" {
			if !slices.Contains(got, "retain") || !slices.Contains(got, "recall") || !slices.Contains(got, "reflect") {
				t.Errorf("open: %v", got)
			}
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", bank, got)
		}
	}
	c := newClient(t, h, "/mcp/ceiling/")
	if text, isErr := c.call("retain", `{"content":"c"}`); !isErr || text != "Unknown tool: 'retain'" {
		t.Errorf("gated retain: %q %v", text, isErr)
	}
	c = newClient(t, h, "/mcp/renamed/")
	if text, isErr := c.call("search_knowledge_base", `{"query":"q"}`); !isErr || text != "Unknown tool: 'search_knowledge_base'" {
		t.Errorf("gated old name: %q %v", text, isErr)
	}
	if _, isErr := c.call("get_knowledge_base_tree", `{}`); isErr {
		t.Errorf("old name of an enabled tool refused")
	}
}

type countingAudit struct {
	recAudit
	mu       sync.Mutex
	destruct []string
}

func (a *countingAudit) DestructiveOp(_ context.Context, action, transport string, bank *string) func(bool) {
	return func(ok bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.destruct = append(a.destruct, action+"/"+transport+"/"+pyStrOpt(bank)+"/"+map[bool]string{true: "ok", false: "error"}[ok])
	}
}

// The audit wrapper: the action is the name as called, read tools are not audited (an old name
// of one is), an unknown tool is audited without a response, a bank_id argument wins.
func TestAuditedCalls(t *testing.T) {
	b := &echoBackend{}
	a := &countingAudit{}
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	h := testHandler(b, func(o *Options) { o.Audit = a })
	c := newClient(t, h, "/mcp/", [2]string{"X-Bank-Id", "sess"})
	c.call("list_tags", `{}`)
	c.call("get_knowledge_base_tree", `{}`)
	c.call("no_such_tool", `{"x":1}`)
	c.call("retain", `{"content":"c","bank_id":"other","extra":true}`)
	type row struct{ action, bank, request, response string }
	var got []row
	for _, r := range a.records {
		req, _ := audit.SafeJSON(r.Request).(string)
		got = append(got, row{r.Action, pyStrOpt(r.BankID), req, string(r.ResponseJSON)})
	}
	want := []row{
		{"get_knowledge_base_tree", "sess", "{}", `{"result": "dispatched get_page_tree bank=sess"}`},
		{"no_such_tool", "sess", `{"x": 1}`, ""},
		{"retain", "other", `{"content": "c", "bank_id": "other", "extra": true}`, `{"result": "dispatched retain bank=sess"}`},
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n got %+v\nwant %+v", got, want)
	}
	for _, line := range []string{"mcp tool=list_tags bank=sess status=ok", "mcp tool=no_such_tool bank=sess status=error",
		"mcp tool=retain bank=other status=ok"} {
		if !strings.Contains(logs.String(), line) {
			t.Errorf("no log line %q in\n%s", line, logs.String())
		}
	}
}

func TestAuditTruncatesResult(t *testing.T) {
	long := strings.Repeat("ж", auditResultLimit+10)
	if got := truncate(long, auditResultLimit); len([]rune(got)) != auditResultLimit {
		t.Fatalf("%d runes", len([]rune(got)))
	}
	if truncate("abc", 5) != "abc" {
		t.Fatal("short text changed")
	}
}

// A tool error is an isError result with its text, logged with status=error.
func TestToolError(t *testing.T) {
	b := &echoBackend{}
	o := optionsFor("", b, nil)
	o.Tools = func(context.Context, *Call) (*Result, error) {
		return nil, &json.UnsupportedValueError{Str: "1 validation error for call[list_tags]"}
	}
	c := newClient(t, New(o), "/mcp/")
	if text, isErr := c.call("list_tags", `{"limit":-1}`); !isErr || !strings.Contains(text, "validation error") {
		t.Fatalf("%q %v", text, isErr)
	}
}

// MCPAuthDisabled applies to the API-key extension only, with the reference's truthy strings.
func TestMCPAuthDisabled(t *testing.T) {
	key := "HINDSIGHT_API_TENANT_EXTENSION=" + apikey.APIKeyExtension
	for env, want := range map[string]bool{
		key + "|HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED=YES": true,
		key + "|HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED=1":   true,
		key + "|HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED=on":  false,
		key: false,
		"HINDSIGHT_API_TENANT_MCP_AUTH_DISABLED=true": false,
	} {
		if got := MCPAuthDisabled(strings.Split(env, "|")); got != want {
			t.Errorf("%s: %v", env, got)
		}
	}
	cfg := &config.Config{}
	cfg.Static.DatabaseSchema = "public"
	e := engine.New(cfg, nil, apikey.Key{Expected: "k", Schema: "tenant"}, nil)
	bk := &EngineBackend{Engine: e}
	if _, err := bk.AuthenticateMCP(context.Background(), &engine.RequestContext{}); err == nil || err.Error() != "Authentication failed: Invalid API key" {
		t.Errorf("no key: %v", err)
	}
	k := "k"
	if s, err := bk.AuthenticateMCP(context.Background(), &engine.RequestContext{APIKey: &k}); err != nil || s != "tenant" {
		t.Errorf("key: %q %v", s, err)
	}
	bk.MCPAuthDisabled = true
	if s, err := bk.AuthenticateMCP(context.Background(), &engine.RequestContext{}); err != nil || s != "public" {
		t.Errorf("disabled: %q %v", s, err)
	}
}
