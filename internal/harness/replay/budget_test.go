package replay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCallCost(t *testing.T) {
	chat := chatBody("hi", "")
	emb := embBody("hello")
	cases := []struct {
		name      string
		req       []byte
		status    int
		body      string
		usd       float64
		estimated bool
		charged   bool
	}{
		{"usage.cost", chat, 200, `{"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.0123}}`, 0.0123, false, true},
		{"zero cost is not estimated", chat, 200, `{"usage":{"prompt_tokens":10,"cost":0}}`, 0, false, true},
		{"chat tokens, no cost", chat, 200, `{"usage":{"prompt_tokens":1000000,"completion_tokens":2000000}}`, 0.10 + 2*0.50, true, true},
		{"embedding tokens, no cost", emb, 200, `{"usage":{"prompt_tokens":1000000,"total_tokens":1000000}}`, 0.02, true, true},
		{"unknown model priced high", []byte(`{"model":"x/new-model"}`), 200, `{"usage":{"prompt_tokens":1000000,"completion_tokens":1000000}}`, 50, true, true},
		{"no usage: body sizes", []byte(`{"model":"x/new","p":"` + strings.Repeat("a", 176) + `"}`), 200, `{"choices":[]}`, 100*10e-6 + 7*40e-6, true, true},
		{"error without usage is free", chat, 400, `{"error":{"message":"bad"}}`, 0, false, false},
		{"error with cost is charged", chat, 400, `{"error":{},"usage":{"cost":0.5}}`, 0.5, false, true},
	}
	for _, c := range cases {
		usd, est, charged := CallCost(c.req, &UpstreamResponse{Status: c.status, Body: []byte(c.body)})
		if !near(usd, c.usd) || est != c.estimated || charged != c.charged {
			t.Errorf("%s: got %v %v %v, want %v %v %v", c.name, usd, est, charged, c.usd, c.estimated, c.charged)
		}
	}
}

const ledgerHelperEnv = "HSREPLAY_LEDGER_HELPER"

// TestLedgerHelper is the child process of TestLedgerConcurrentProcesses.
func TestLedgerHelper(t *testing.T) {
	path := os.Getenv(ledgerHelperEnv)
	if path == "" {
		t.Skip("helper process only")
	}
	l := &Ledger{Path: path}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for range 25 {
				if err := l.Charge(fmt.Sprintf("run-%d", g), 0.01, g == 0); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}

func TestLedgerConcurrentProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cfg", "spend.json")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLedgerHelper$")
			cmd.Env = append(os.Environ(), ledgerHelperEnv+"="+path)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("helper: %v\n%s", err, out)
			}
		})
	}
	wg.Wait()
	d, err := (&Ledger{Path: path}).Read()
	if err != nil {
		t.Fatal(err)
	}
	if d.Calls != 300 || !near(d.TotalUSD, 3.0) || len(d.Runs) != 4 {
		t.Fatalf("ledger calls=%d total=%v runs=%d", d.Calls, d.TotalUSD, len(d.Runs))
	}
	if r := d.Runs["run-0"]; r.Calls != 75 || r.EstimatedCalls != 75 || !near(r.EstimatedUSD, 0.75) {
		t.Fatalf("run-0 %+v", r)
	}
	for _, p := range []string{path, path + ".lock"} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", p, st.Mode(), err)
		}
	}
	if st, _ := os.Stat(filepath.Dir(path)); st.Mode().Perm() != 0o700 {
		t.Fatalf("ledger dir mode %v", st.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".spend-*")); len(left) > 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestLedgerCorruptFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	b := &BudgetUpstream{Inner: upstreamFunc(func([]byte) []byte { calls.Add(1); return []byte(`{"usage":{"cost":1}}`) }), CapUSD: 10, Ledger: &Ledger{Path: path}, Run: "r", Logf: t.Logf}
	if _, err := b.Do(t.Context(), "/chat/completions", chatBody("x", "")); err == nil || calls.Load() != 0 {
		t.Fatalf("corrupt ledger: err=%v calls=%d", err, calls.Load())
	}
	b.CapUSD = 0
	if _, err := b.Do(t.Context(), "/chat/completions", chatBody("x", "")); err == nil {
		t.Fatal("no cap must refuse")
	}
}

// costUpstream is a fake OpenRouter over HTTP: every answer costs 0.4 USD.
func costUpstream(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		usage := map[string]any{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12, "cost": 0.4}
		var out any
		if strings.HasSuffix(r.URL.Path, "/embeddings") {
			out = map[string]any{"object": "list", "model": "text-embedding-3-small", "usage": usage,
				"data": []any{map[string]any{"object": "embedding", "index": 0, "embedding": fakeVectorB64("x", 0)}}}
		} else {
			out = map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant",
				"content": fmt.Sprintf("answer %d", calls.Load())}}}, "usage": usage}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestBudgetCapTripsMidRun(t *testing.T) {
	srv, calls := costUpstream(t)
	ledgerPath := filepath.Join(t.TempDir(), "spend.json")
	ledger := &Ledger{Path: ledgerPath}
	var logs bytes.Buffer
	var logMu sync.Mutex
	up := &BudgetUpstream{Inner: &HTTPUpstream{BaseURL: srv.URL + "/api/v1", APIKey: "dummy"}, CapUSD: 1, Ledger: ledger,
		Run: "test-run", Logf: func(f string, a ...any) { logMu.Lock(); fmt.Fprintf(&logs, f+"\n", a...); logMu.Unlock() }}
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarness(t, store, ModeRecord, up)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})

	// 0, 0.4 and 0.8 are below the cap; the third answer brings the ledger to 1.2.
	for i := 1; i <= 3; i++ {
		if status, out := h.chat(chatBody("q"+strconv.Itoa(i), "")); status != 200 {
			t.Fatalf("call %d: %d %s", i, status, out)
		}
	}
	status, out := h.chat(chatBody("q4", ""))
	if status != http.StatusPaymentRequired || !strings.Contains(out, `"budget_exceeded"`) {
		t.Fatalf("over the cap: %d %s", status, out)
	}
	if status, out := h.post("/v1/embeddings", embBody("new text")); status != http.StatusPaymentRequired {
		t.Fatalf("embeddings over the cap: %d %s", status, out)
	}
	if calls.Load() != 3 {
		t.Fatalf("upstream calls %d, want 3", calls.Load())
	}
	if !strings.Contains(logs.String(), "BUDGET EXCEEDED: refusing /chat/completions") {
		t.Fatalf("no refusal log line: %q", logs.String())
	}
	d, err := ledger.Read()
	if err != nil {
		t.Fatal(err)
	}
	if r := d.Runs["test-run"]; !near(d.TotalUSD, 1.2) || d.Calls != 3 || r.Refused != 2 || r.EstimatedCalls != 0 {
		t.Fatalf("ledger %+v run %+v", d, r)
	}
	dir, _ := store.ScenarioDir("S01")
	if _, err := os.Stat(filepath.Join(dir, "chat", mustKey(t, chatBody("q4", "")).Key+".json")); !os.IsNotExist(err) {
		t.Fatalf("refused answer was stored: %v", err)
	}
	var refused LogEntry
	for _, e := range h.p.Log() {
		if e.Status == http.StatusPaymentRequired && e.Endpoint == "chat" {
			refused = e
		}
	}
	if refused.Source != "error" {
		t.Fatalf("refused call logged as %+v", refused)
	}

	// Replay never touches the ledger, even over the cap.
	before, _ := os.ReadFile(ledgerPath)
	rep := newHarness(t, store, ModeReplay, up)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	for i := 1; i <= 3; i++ {
		if status, out := rep.chat(chatBody("q"+strconv.Itoa(i), "")); status != 200 {
			t.Fatalf("replay %d: %d %s", i, status, out)
		}
	}
	if after, _ := os.ReadFile(ledgerPath); !bytes.Equal(before, after) || calls.Load() != 3 {
		t.Fatal("replay changed the ledger or reached the upstream")
	}
}

// A second proxy process sharing the ledger stops at the cap the first one reached.
func TestBudgetSharedAcrossProxies(t *testing.T) {
	srv, calls := costUpstream(t)
	ledger := &Ledger{Path: filepath.Join(t.TempDir(), "spend.json")}
	mk := func(run string) *harness {
		up := &BudgetUpstream{Inner: &HTTPUpstream{BaseURL: srv.URL}, CapUSD: 0.8, Ledger: ledger, Run: run, Logf: t.Logf}
		h := newHarness(t, Store{Root: t.TempDir(), Corpus: "synthetic"}, ModeRecord, up)
		h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
		return h
	}
	a, b := mk("a"), mk("b")
	if status, _ := a.chat(chatBody("1", "")); status != 200 {
		t.Fatal(status)
	}
	if status, _ := b.chat(chatBody("2", "")); status != 200 {
		t.Fatal(status)
	}
	if status, _ := a.chat(chatBody("3", "")); status != http.StatusPaymentRequired {
		t.Fatalf("a after 0.8: %d", status)
	}
	if status, _ := b.chat(chatBody("4", "")); status != http.StatusPaymentRequired {
		t.Fatalf("b after 0.8: %d", status)
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls %d", calls.Load())
	}
}

func TestIsLoopbackURL(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:8080/v1": true, "http://localhost:1/v1": true, "http://[::1]:5/v1": true,
		"https://openrouter.ai/api/v1": false, "http://127.0.0.1.evil.com/v1": false,
	} {
		if IsLoopbackURL(u) != want {
			t.Errorf("%s: want %v", u, want)
		}
	}
}
