package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const edgeDir = "../../../testdata/mcp/kb-off/edge-cases"

var wireOnly = flag.String("wire.only", "", "comma-separated exchange classes to replay: initialize, tools/list, unknown, transport")

type exchange struct {
	n                 int
	note              string
	method, path      string
	reqHeaders        [][2]string
	reqBody           []byte
	status            int
	respHeaders       [][2]string
	respBody          []byte
	open              bool
	method2, toolName string
}

type wireFile struct {
	name      string
	server    string
	exchanges []exchange
	extra     map[string]string
}

var sectionRE = regexp.MustCompile(`(?m)^=== `)

func parseWire(t *testing.T, path string) *wireFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wf := &wireFile{name: filepath.Base(path), extra: map[string]string{}}
	idx := sectionRE.FindAllIndex(data, -1)
	for _, line := range strings.Split(string(data[:idx[0][0]]), "\n") {
		if s, ok := strings.CutPrefix(line, "# server: "); ok {
			wf.server = s
		}
	}
	var cur *exchange
	for i, loc := range idx {
		end := len(data)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		sec := data[loc[1]:end]
		title, rest, _ := bytes.Cut(sec, []byte("\n"))
		ttl := string(title)
		switch {
		case strings.HasPrefix(ttl, "request "):
			wf.exchanges = append(wf.exchanges, exchange{})
			cur = &wf.exchanges[len(wf.exchanges)-1]
			num, note, _ := strings.Cut(strings.TrimPrefix(ttl, "request "), ": ")
			cur.n, _ = strconv.Atoi(num)
			cur.note = note
			head, body := splitBlock(rest)
			lines := strings.Split(head, "\n")
			cur.method, cur.path, _ = strings.Cut(lines[0], " ")
			for _, l := range lines[1:] {
				k, v, _ := strings.Cut(l, ": ")
				cur.reqHeaders = append(cur.reqHeaders, [2]string{k, v})
			}
			cur.reqBody = body
			var msg struct {
				Method string `json:"method"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			if json.Unmarshal(body, &msg) == nil {
				cur.method2, cur.toolName = msg.Method, msg.Params.Name
			}
		case strings.HasPrefix(ttl, "response "):
			head, body := splitBlock(rest)
			lines := strings.Split(head, "\n")
			cur.status, _ = strconv.Atoi(lines[0])
			for _, l := range lines[1:] {
				if strings.HasPrefix(l, "(stream still open") {
					cur.open = true
					continue
				}
				k, v, _ := strings.Cut(l, ": ")
				cur.respHeaders = append(cur.respHeaders, [2]string{strings.ToLower(k), v})
			}
			cur.respBody = body
		case ttl == "end":
		default:
			wf.extra[ttl] = string(rest)
		}
	}
	return wf
}

func splitBlock(b []byte) (string, []byte) {
	head, body, _ := bytes.Cut(b, []byte("\n\n"))
	body = bytes.TrimSuffix(body, []byte("\n"))
	return string(head), body
}

func header(hs [][2]string, name string) (string, bool) {
	for _, h := range hs {
		if strings.EqualFold(h[0], name) {
			return h[1], true
		}
	}
	return "", false
}

// echoBackend mirrors the stub engine of the capture: banks gated, nonetools, failinstr, alias-b.
type echoBackend struct {
	mu    sync.Mutex
	calls []Call
}

type stubAuthError struct {
	apikey.AuthenticationError
	headers [][2]string
}

func (e *stubAuthError) AuthHeaders() [][2]string { return e.headers }
func (e *stubAuthError) Unwrap() error            { return &e.AuthenticationError }

var tenantStub bool

func (b *echoBackend) AuthenticateMCP(_ context.Context, rc *engine.RequestContext) (string, error) {
	if !tenantStub {
		return "public", nil
	}
	token := rc.APIKey
	switch {
	case token == nil:
		return "", &stubAuthError{apikey.AuthenticationError{Reason: "API key required"}, [][2]string{{"WWW-Authenticate", `Bearer realm="hindsight"`}}}
	case *token != "good":
		return "", &apikey.AuthenticationError{Reason: `invalid key "` + *token + `" — нет`}
	}
	return "public", nil
}

func (b *echoBackend) ResolveAlias(_ context.Context, _ *engine.RequestContext, bank string) (string, error) {
	if bank == "alias-b" {
		return "real-b", nil
	}
	return bank, nil
}

func (b *echoBackend) EnabledTools(_ context.Context, _ *engine.RequestContext, bank string) ([]string, error) {
	switch bank {
	case "gated":
		return []string{"recall", "get_knowledge_base_tree", "list_banks"}, nil
	case "nonetools":
		return []string{}, nil
	case "failinstr":
		return nil, errors.New("config lookup failed")
	}
	return nil, nil
}

// ServerInstructions is the capture's BANK_CONFIG (tools/mcpcapture/edge_cases.py).
func (b *echoBackend) ServerInstructions(_ context.Context, _ *engine.RequestContext, bank string) (any, error) {
	switch bank {
	case "withinstr":
		return "  Bank instr — для withinstr\n ", nil
	case "blankinstr":
		return "   \n", nil
	case "intinstr":
		return int64(123), nil
	case "failinstr":
		return nil, errors.New("bank config lookup failed")
	}
	return nil, nil
}

func (b *echoBackend) tool(_ context.Context, c *Call) (*Result, error) {
	b.mu.Lock()
	b.calls = append(b.calls, *c)
	b.mu.Unlock()
	return &Result{Text: "dispatched " + c.Tool + " bank=" + c.Bank}, nil
}

type recAudit struct {
	mu      sync.Mutex
	records []*audit.Record
}

func (a *recAudit) Now() time.Time                                  { return time.Unix(0, 0).UTC() }
func (a *recAudit) ActionAllowed(string) bool                       { return true }
func (a *recAudit) ShouldLog(context.Context, string, *string) bool { return true }
func (a *recAudit) DestructiveOp(context.Context, string, string, *string) func(bool) {
	return func(bool) {}
}
func (a *recAudit) Log(_ context.Context, r *audit.Record) {
	a.mu.Lock()
	a.records = append(a.records, r)
	a.mu.Unlock()
}

func optionsFor(server string, b *echoBackend, a Auditor) Options {
	o := Options{Version: version.API, Backend: b, Tools: b.tool, Audit: a,
		Next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"detail":"Not Found"}`)
		})}
	for _, part := range strings.Split(server, ", ") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch k {
		case "HINDSIGHT_API_MCP_AUTH_TOKEN":
			o.AuthToken = &v
		case "HINDSIGHT_API_MCP_STATELESS":
			o.Stateless = v == "true"
		}
	}
	if _, v, ok := strings.Cut(server, "HINDSIGHT_API_MCP_ENABLED_TOOLS="); ok {
		var l []string
		for p := range strings.SplitSeq(v, ",") {
			if s := strings.TrimSpace(p); s != "" {
				l = append(l, s)
			}
		}
		o.Catalog.EnabledTools = &l
	}
	return o
}

type replayer struct {
	t      *testing.T
	base   string
	client *http.Client
	sids   map[string]string
}

func (r *replayer) send(method, path string, hs [][2]string, body []byte, open bool) (int, http.Header, []byte) {
	// The server drops a closed GET stream asynchronously; until then a new GET on the session gets 409.
	// Up to 5 s: a loaded runner can take that long (06-session-lifecycle#4).
	for i := 0; open && method == http.MethodGet && i < 200; i++ {
		st, h, b := r.send1(method, path, hs, body, open)
		if st != http.StatusConflict {
			return st, h, b
		}
		time.Sleep(25 * time.Millisecond)
	}
	return r.send1(method, path, hs, body, open)
}

func (r *replayer) send1(method, path string, hs [][2]string, body []byte, open bool) (int, http.Header, []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, h := range hs {
		req.Header.Add(h[0], h[1])
	}
	if len(body) == 0 {
		req.Body = http.NoBody
	}
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if open {
		return resp.StatusCode, resp.Header, nil
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatalf("%s %s body: %v", method, path, err)
	}
	return resp.StatusCode, resp.Header, data
}

// session opens a session on path with the request's bank and auth headers.
func (r *replayer) session(path string, hs [][2]string) string {
	var keep [][2]string
	for _, h := range hs {
		if k := strings.ToLower(h[0]); k == "x-bank-id" || k == "authorization" {
			keep = append(keep, h)
		}
	}
	base := append([][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"}}, keep...)
	init := `{"jsonrpc":"2.0","id":1000,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"edge","version":"0"}}}`
	st, h, body := r.send("POST", path, base, []byte(init), false)
	if st != 200 {
		r.t.Fatalf("session setup on %s: %d %s", path, st, body)
	}
	sid := h.Get("Mcp-Session-Id")
	if sid != "" {
		hs2 := append(slices.Clone(base), [2]string{"Mcp-Session-Id", sid}, [2]string{"Mcp-Protocol-Version", "2025-06-18"})
		if st, _, b := r.send("POST", path, hs2, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), false); st != 202 {
			r.t.Fatalf("initialized on %s: %d %s", path, st, b)
		}
	}
	return sid
}

func sessionNotFound(e exchange) bool {
	return e.status == 404 && bytes.Contains(e.respBody, []byte("Session not found"))
}

// sseData is the JSON payloads of the data: lines of an SSE body.
func sseData(body []byte) []any {
	var out []any
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			var v any
			if err := json.Unmarshal([]byte(d), &v); err != nil {
				out = append(out, d)
				continue
			}
			out = append(out, v)
		}
	}
	return out
}

func parseBody(contentType string, body []byte) any {
	if strings.HasPrefix(contentType, "text/event-stream") {
		return sseData(body)
	}
	var v any
	if len(body) > 0 && json.Unmarshal(body, &v) == nil {
		return v
	}
	return string(body)
}

// classOf is the exchange class for -wire.only.
func classOf(e exchange) string {
	switch e.method2 {
	case "initialize", "notifications/initialized":
		return "initialize"
	case "tools/list":
		return "tools/list"
	case "tools/call":
		return "unknown"
	}
	return "transport"
}

// dispatched reports whether the recorded tools/call reached a tool body: a result that is not an
// unknown-tool refusal.
func dispatched(e exchange) (string, bool) {
	if e.method2 != "tools/call" {
		return "", false
	}
	msgs := sseData(e.respBody)
	if len(msgs) == 0 {
		return "", false
	}
	m, _ := msgs[0].(map[string]any)
	res, ok := m["result"].(map[string]any)
	if !ok {
		return "", false
	}
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		return "", false
	}
	text, _ := content[0].(map[string]any)["text"].(string)
	if strings.HasPrefix(text, "Unknown tool: ") {
		return "", false
	}
	return text, true
}

type diff struct {
	file string
	n    int
	what string
	// kind names a difference a deviation row may accept: "message" (only error.message
	// differs), "fresh-sid" (no new session id on a refusal), "head-body"; empty otherwise.
	kind string
}

func replayFile(t *testing.T, wf *wireFile, only map[string]bool) []diff {
	b := &echoBackend{}
	a := &recAudit{}
	tenantStub = strings.HasPrefix(wf.name, "19-")
	o := optionsFor(wf.server, b, a)
	o.KnowledgeOff = true // as the corpus was captured
	h := New(o)
	srv := httptest.NewServer(h)
	defer srv.Close()
	r := &replayer{t: t, base: srv.URL, client: srv.Client(), sids: map[string]string{}}
	var diffs []diff
	for _, e := range wf.exchanges {
		hs := slices.Clone(e.reqHeaders)
		for i, hd := range hs {
			if !strings.EqualFold(hd[0], "mcp-session-id") {
				continue
			}
			label := hd[1]
			real, ok := r.sids[label]
			if !ok {
				if sessionNotFound(e) || wf.extra["stateless"] != "" || strings.Contains(wf.server, "STATELESS=true") || e.status == 401 {
					real = "0123456789abcdef0123456789abcdef"
				} else {
					real = r.session(e.path, hs)
				}
				r.sids[label] = real
			}
			hs[i][1] = real
		}
		if len(only) > 0 && !only[classOf(e)] {
			continue
		}
		before := len(b.calls)
		st, gh, gb := r.send(e.method, e.path, hs, e.reqBody, e.open)
		add := func(format string, args ...any) {
			diffs = append(diffs, diff{wf.name, e.n, fmt.Sprintf(format, args...), ""})
		}
		addKind := func(kind, format string, args ...any) {
			diffs = append(diffs, diff{wf.name, e.n, fmt.Sprintf(format, args...), kind})
		}
		if st != e.status {
			add("status python %d go %d (go body %q)", e.status, st, trunc(gb))
			continue
		}
		pyCT, _ := header(e.respHeaders, "content-type")
		if goCT := gh.Get("Content-Type"); pyCT != goCT && (pyCT != "" || goCT != "text/plain; charset=utf-8") {
			add("content-type python %q go %q", pyCT, goCT)
		}
		for _, name := range []string{"allow", "www-authenticate", "cache-control", "x-accel-buffering"} {
			pv, _ := header(e.respHeaders, name)
			if gv := gh.Get(name); pv != gv {
				add("header %s python %q go %q", name, pv, gv)
			}
		}
		pySID, pyHas := header(e.respHeaders, "mcp-session-id")
		goSID := gh.Get("Mcp-Session-Id")
		switch {
		case pyHas && goSID == "":
			if e.status >= 400 {
				addKind("fresh-sid", "mcp-session-id missing in go (python %s)", pySID)
			} else {
				add("mcp-session-id missing in go (python %s)", pySID)
			}
		case !pyHas && goSID != "":
			add("mcp-session-id %s only in go", goSID)
		case pyHas:
			if real, ok := r.sids[pySID]; ok && real != goSID {
				add("mcp-session-id python %s go %s", pySID, goSID)
			} else if !ok {
				r.sids[pySID] = goSID
			}
		}
		if e.open {
			continue
		}
		if text, ok := dispatched(e); ok {
			got := sseData(gb)
			if len(b.calls) != before+1 {
				add("tool body not reached")
				continue
			}
			c := b.calls[before]
			if want := "dispatched " + c.Tool + " bank=" + c.Bank; len(got) != 1 || !strings.Contains(fmt.Sprint(got[0]), want) {
				add("tool result %v", got)
			}
			if strings.Contains(text, `engine`) && !catalog.MultiOnly[c.Tool] && !strings.Contains(text, c.Bank) {
				add("bank %q not in python echo %q", c.Bank, trunc([]byte(text)))
			}
			continue
		}
		pv, gv := parseBody(pyCT, e.respBody), parseBody(gh.Get("Content-Type"), gb)
		switch {
		case reflect.DeepEqual(pv, gv):
		case e.method == http.MethodHead && len(gb) == 0:
			addKind("head-body", "body python %s go none (HEAD)", trunc(e.respBody))
		case reflect.DeepEqual(withoutMessage(pv), withoutMessage(gv)):
			addKind("message", "error message python %s go %s", trunc(e.respBody), trunc(gb))
		default:
			add("body python %s go %s", trunc(e.respBody), trunc(gb))
		}
	}
	if list, ok := wf.extra["tools/list names per endpoint (bodies not kept: see ../*-tools-list.wire.json)"]; ok {
		diffs = append(diffs, checkNames(t, r, list)...)
	}
	if entries, ok := wf.extra["audit entries (AuditEntry fields; timestamps masked)"]; ok {
		diffs = append(diffs, checkAudit(wf.name, a, entries)...)
	}
	return diffs
}

// withoutMessage is a JSON-RPC error body with error.message removed.
func withoutMessage(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	e, ok := m["error"].(map[string]any)
	if !ok {
		return v
	}
	out := map[string]any{}
	for k, x := range m {
		out[k] = x
	}
	inner := map[string]any{}
	for k, x := range e {
		if k != "message" {
			inner[k] = x
		}
	}
	out["error"] = inner
	return out
}

func trunc(b []byte) string {
	s := string(b)
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return strconv.Quote(s)
}

var namesRE = regexp.MustCompile(`^(\S+) (\[.*\]): (\d+) (\[.*\])$`)

func checkNames(t *testing.T, r *replayer, list string) []diff {
	var diffs []diff
	for _, line := range strings.Split(strings.TrimSpace(list), "\n") {
		m := namesRE.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("names line %q", line)
		}
		var hs [][2]string
		if strings.Contains(m[2], "x-bank-id") {
			bank := strings.Trim(strings.Split(strings.Trim(m[2], "[]()"), ", ")[1], "'")
			hs = append(hs, [2]string{"X-Bank-Id", bank})
		}
		sid := r.session(m[1], hs)
		call := append([][2]string{{"Accept", "application/json, text/event-stream"}, {"Content-Type", "application/json"},
			{"Mcp-Session-Id", sid}, {"Mcp-Protocol-Version", "2025-06-18"}}, hs...)
		_, _, body := r.send("POST", m[1], call, []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), false)
		var got []string
		for _, p := range sseData(body) {
			tools, _ := p.(map[string]any)["result"].(map[string]any)["tools"].([]any)
			for _, tl := range tools {
				got = append(got, tl.(map[string]any)["name"].(string))
			}
		}
		want := strings.ReplaceAll(strings.Trim(m[4], "[]"), "'", "")
		if strings.Join(got, ", ") != want {
			diffs = append(diffs, diff{file: "10-tools-list-names.wire", what: fmt.Sprintf("%s %s: python [%s] go %v", m[1], m[2], want, got)})
		}
	}
	return diffs
}

func checkAudit(file string, a *recAudit, entries string) []diff {
	dec := json.NewDecoder(strings.NewReader(entries))
	var diffs []diff
	i := 0
	for dec.More() {
		var want struct {
			Action, Transport string
			BankID            *string `json:"bank_id"`
			Request           any
		}
		if err := dec.Decode(&want); err != nil {
			diffs = append(diffs, diff{file: file, what: "audit entries: " + err.Error()})
			break
		}
		if i >= len(a.records) {
			diffs = append(diffs, diff{file: file, what: "audit entry missing: " + want.Action})
			i++
			continue
		}
		got := a.records[i]
		gotReq, _ := audit.SafeJSON(got.Request).(string)
		wantReq, _ := json.Marshal(want.Request)
		var g, w any
		_ = json.Unmarshal([]byte(gotReq), &g)
		_ = json.Unmarshal(wantReq, &w)
		if got.Action != want.Action || got.Transport != want.Transport || pyStrOpt(got.BankID) != pyStrOpt(want.BankID) || !reflect.DeepEqual(g, w) {
			diffs = append(diffs, diff{file: file, what: fmt.Sprintf("audit %d: python %s/%s/%s/%v go %s/%s/%s/%v", i, want.Action, want.Transport, pyStrOpt(want.BankID), w, got.Action, got.Transport, pyStrOpt(got.BankID), g)})
		}
		if got.EndedAt == nil || got.ResponseJSON == nil {
			diffs = append(diffs, diff{file: file, what: fmt.Sprintf("audit %d: no end or response", i)})
		}
		i++
	}
	if i != len(a.records) {
		diffs = append(diffs, diff{file: file, what: fmt.Sprintf("audit: python %d rows go %d", i, len(a.records))})
	}
	return diffs
}

// wireFiles are the edge cases this package answers alone: argument decoding (13, 14) and the
// tool bodies (15) belong to the tool handlers.
var wireFiles = []string{
	"01-initialize", "02-protocol-versions", "03-protocol-header", "04-jsonrpc", "05-empty-lists",
	"06-session-lifecycle", "07-get-probe", "08-accept", "09-routing", "10-tools-list-names",
	"11-unknown-tools", "12-bank-gate", "16-instructions", "17-audit", "18-auth-legacy",
	"19-auth-tenant", "20-global-allowlist", "21-stateless",
}

func TestWireReplay(t *testing.T) {
	only := map[string]bool{}
	for c := range strings.SplitSeq(*wireOnly, ",") {
		if c = strings.TrimSpace(c); c != "" {
			only[c] = true
		}
	}
	var all []diff
	for _, name := range wireFiles {
		wf := parseWire(t, filepath.Join(edgeDir, name+".wire"))
		all = append(all, replayFile(t, wf, only)...)
	}
	accepted := map[string]bool{}
	for _, d := range all {
		key := fmt.Sprintf("%s#%d", strings.TrimSuffix(d.file, ".wire"), d.n)
		if dev, ok := knownDeviations[key]; ok && d.kind != "" && slices.Contains(dev.kinds, d.kind) {
			accepted[key] = true
			t.Logf("accepted (%s, %s) %s: %s", dev.row, d.kind, key, d.what)
			continue
		}
		t.Errorf("%s: %s", key, d.what)
	}
	if len(only) == 0 {
		for key, dev := range knownDeviations {
			if !accepted[key] {
				t.Errorf("%s listed under %s but matches python", key, dev.row)
			}
		}
	}
}

type acceptedDiff struct {
	row   string
	kinds []string
}

// knownDeviations are the exchanges answered differently, by deviation row and kind: parse and
// JSON-RPC validation texts, no fresh session id on a refused session-less request, no body on HEAD.
var knownDeviations = map[string]acceptedDiff{
	"04-jsonrpc#4":           {"P5-DV-9", []string{"message"}},
	"04-jsonrpc#5":           {"P5-DV-9", []string{"message"}},
	"04-jsonrpc#6":           {"P5-DV-9", []string{"message"}},
	"04-jsonrpc#11":          {"P5-DV-9", []string{"fresh-sid"}},
	"06-session-lifecycle#2": {"P5-DV-9", []string{"fresh-sid"}},
	"06-session-lifecycle#7": {"P5-DV-9", []string{"fresh-sid"}},
	"06-session-lifecycle#8": {"P5-DV-9", []string{"fresh-sid"}},
	"07-get-probe#7":         {"P5-DV-9", []string{"fresh-sid", "head-body"}},
	"07-get-probe#8":         {"P5-DV-9", []string{"fresh-sid"}},
	"08-accept#3":            {"P5-DV-9", []string{"fresh-sid"}},
}
