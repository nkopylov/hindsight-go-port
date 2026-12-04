package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeUpstream answers "answer <n> about <first id in the request>".
type fakeUpstream struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeUpstream) Do(_ context.Context, path string, body []byte) (*UpstreamResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	id := idPattern.Find(body)
	content := fmt.Sprintf("answer %d about %s", f.calls, id)
	out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": content}}}})
	return &UpstreamResponse{Status: 200, Headers: map[string]string{"content-type": "application/json"}, Body: out}, nil
}

func (f *fakeUpstream) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type harness struct {
	t   *testing.T
	p   *Proxy
	srv *httptest.Server
}

func newHarness(t *testing.T, store Store, mode Mode, up Upstream) *harness {
	t.Helper()
	opts := Options{Store: store, Mode: mode, RunDir: t.TempDir()}
	if up != nil {
		opts.Upstream = up
	}
	return newHarnessOpts(t, opts)
}

func newHarnessOpts(t *testing.T, opts Options) *harness {
	t.Helper()
	p, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(func() {
		srv.Close()
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return &harness{t: t, p: p, srv: srv}
}

func (h *harness) post(path string, body []byte) (int, string) {
	h.t.Helper()
	resp, err := http.Post(h.srv.URL+path, "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func (h *harness) ctl(path string, v any) {
	h.t.Helper()
	body, _ := json.Marshal(v)
	if status, out := h.post(path, body); status != 200 {
		h.t.Fatalf("%s: %d %s", path, status, out)
	}
}

func (h *harness) chat(body []byte) (int, string) {
	h.t.Helper()
	return h.post("/v1/chat/completions", body)
}

func content(t *testing.T, body string) string {
	t.Helper()
	var r struct {
		Choices []struct {
			Message struct{ Content string }
		}
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || len(r.Choices) == 0 {
		t.Fatalf("not a chat response: %s", body)
	}
	return r.Choices[0].Message.Content
}

func TestOccurrenceRecordThenReplay(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &fakeUpstream{}
	rec := newHarness(t, store, ModeRecord, up)
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	rec.ctl("/_ctl/step", map[string]string{"name": "retain"})
	for i := 1; i <= 3; i++ {
		status, out := rec.chat(chatBody("about "+u1, ""))
		if status != 200 || content(t, out) != fmt.Sprintf("answer %d about %s", i, u1) {
			t.Fatalf("record %d: %d %s", i, status, out)
		}
	}
	if up.count() != 3 {
		t.Fatalf("upstream calls %d", up.count())
	}
	dir, _ := store.ScenarioDir("S01")
	raw, err := os.ReadFile(filepath.Join(dir, "chat", mustKey(t, chatBody("about "+u1, "")).Key+".json"))
	if err != nil || strings.Contains(string(raw), u1) || !strings.Contains(string(raw), "⟨U1⟩") {
		t.Fatalf("fixture must hold labels, not live ids: %v\n%s", err, raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "session.jsonl")); err != nil {
		t.Fatal(err)
	}

	rep := newHarness(t, store, ModeReplay, nil)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	rep.ctl("/_ctl/step", map[string]string{"name": "retain"})
	for i := 1; i <= 3; i++ {
		status, out := rep.chat(chatBody("about "+v1, ""))
		if status != 200 || content(t, out) != fmt.Sprintf("answer %d about %s", i, v1) {
			t.Fatalf("replay %d: %d %s", i, status, out)
		}
	}
	status, out := rep.chat(chatBody("about "+v1, ""))
	if status != http.StatusForbidden || !strings.Contains(out, `"type":"extra_call"`) {
		t.Fatalf("4th occurrence: %d %s", status, out)
	}
	status, out = rep.chat(chatBody("never recorded", ""))
	if status != http.StatusForbidden || !strings.Contains(out, `"type":"replay_miss"`) {
		t.Fatalf("unknown key: %d %s", status, out)
	}
	misses := rep.p.Misses()
	if len(misses) != 2 || misses[0].Type != MissExtraCall || misses[0].Occurrence != 4 || misses[0].Recorded != 3 ||
		misses[1].Type != MissReplay || misses[1].Step != "retain" {
		t.Fatalf("misses %+v", misses)
	}
	if up.count() != 3 {
		t.Fatal("replay reached the upstream")
	}

	// A new session restarts occurrence counting.
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	if status, out := rep.chat(chatBody("about "+v2, "")); status != 200 || content(t, out) != "answer 1 about "+v2 {
		t.Fatalf("new session: %d %s", status, out)
	}
}

func TestOccurrenceConcurrentRecordKeepsArrivalSlots(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarness(t, store, ModeRecord, &fakeUpstream{})
	h.ctl("/_ctl/session", map[string]string{"scenario": "S02"})
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if status, _ := h.chat(chatBody("same", "")); status != 200 {
				t.Errorf("status %d", status)
			}
		})
	}
	wg.Wait()
	dir, _ := store.ScenarioDir("S02")
	rec, err := LoadChat(dir, mustKey(t, chatBody("same", "")).Key)
	if err != nil || len(rec.Responses) != 5 {
		t.Fatalf("%v %+v", err, rec)
	}
	for i, r := range rec.Responses {
		if r == nil {
			t.Fatalf("slot %d empty", i+1)
		}
	}
}

func TestOccurrenceReplayOrRecord(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &fakeUpstream{}
	h := newHarness(t, store, ModeRecord, up)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S03"})
	h.chat(chatBody("a", ""))

	h.ctl("/_ctl/session", map[string]string{"scenario": "S03", "mode": "replay-or-record"})
	if h.p.Rerecorded() {
		t.Fatal("fresh session marked re-recorded")
	}
	if status, out := h.chat(chatBody("a", "")); status != 200 || content(t, out) != "answer 1 about " {
		t.Fatalf("%d %s", status, out)
	}
	if up.count() != 1 || h.p.Rerecorded() {
		t.Fatal("recorded answer was not replayed")
	}
	if status, out := h.chat(chatBody("a", "")); status != 200 || content(t, out) != "answer 2 about " {
		t.Fatalf("%d %s", status, out)
	}
	if up.count() != 2 || !h.p.Rerecorded() {
		t.Fatal("extra occurrence was not recorded")
	}

	// record wipes the scenario's previous chat fixtures.
	h.ctl("/_ctl/session", map[string]string{"scenario": "S03", "mode": "record"})
	dir, _ := store.ScenarioDir("S03")
	if entries, _ := os.ReadDir(filepath.Join(dir, "chat")); len(entries) != 0 {
		t.Fatalf("record kept %d old fixtures", len(entries))
	}
}

func TestOccurrenceHallucinatedIDs(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarness(t, store, ModeRecord, upstreamFunc(func(body []byte) []byte {
		return []byte(`{"choices":[{"message":{"content":"` + v2 + `"}}]}`)
	}))
	h.ctl("/_ctl/session", map[string]string{"scenario": "S04"})
	if status, out := h.chat(chatBody(u1, "")); status != 200 || !strings.Contains(out, v2) {
		t.Fatalf("%d %s", status, out)
	}
	if h.p.HallucinatedIDs() != 1 || h.p.Log()[0].HallucinatedIDs != 1 {
		t.Fatalf("hallucinated %d", h.p.HallucinatedIDs())
	}
}

type upstreamFunc func(body []byte) []byte

func (f upstreamFunc) Do(_ context.Context, _ string, body []byte) (*UpstreamResponse, error) {
	return &UpstreamResponse{Status: 200, Body: f(body)}, nil
}

func probeBody() []byte {
	return []byte(`{"model":"openai/gpt-6-luna","messages":[{"role":"user","content":"Say 'ok'"}],"max_completion_tokens":100}`)
}

func TestStartupPseudoStep(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}

	// Record the probe once; a second server start is served from _startup.
	up := &fakeUpstream{}
	rec := newHarness(t, store, ModeRecord, up)
	rec.chat(probeBody())
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S05"})
	rec.ctl("/_ctl/step", map[string]string{"name": "s1"})
	rec.chat(chatBody("work", ""))
	rec.ctl("/_ctl/server-start", nil)
	rec.chat(probeBody())
	rec.ctl("/_ctl/step", map[string]string{"name": "s2"})
	if up.count() != 2 {
		t.Fatalf("upstream calls %d, want probe once + one scenario call", up.count())
	}
	startupDir, _ := store.ScenarioDir(StartupScenario)
	if _, err := os.Stat(filepath.Join(startupDir, "chat", mustKey(t, probeBody()).Key+".json")); err != nil {
		t.Fatal(err)
	}

	// Replay: probe before any session, then after two restarts mid-scenario.
	h := newHarness(t, store, ModeReplay, nil)
	probe := func() {
		t.Helper()
		if status, out := h.chat(probeBody()); status != 200 || content(t, out) != "answer 1 about " {
			t.Fatalf("probe: %d %s", status, out)
		}
	}
	probe()
	h.ctl("/_ctl/session", map[string]string{"scenario": "S05"})
	h.ctl("/_ctl/step", map[string]string{"name": "s1"})
	if status, _ := h.chat(chatBody("work", "")); status != 200 {
		t.Fatal("scenario call missed")
	}
	h.ctl("/_ctl/server-start", nil)
	probe()
	h.ctl("/_ctl/step", map[string]string{"name": "s2"})
	h.ctl("/_ctl/server-start", nil)
	probe()
	h.ctl("/_ctl/step", map[string]string{"name": "s3"})
	if m := h.p.Misses(); len(m) != 0 {
		t.Fatalf("misses %+v", m)
	}
	var steps []string
	for _, e := range h.p.Log() {
		steps = append(steps, fmt.Sprintf("%s:%s#%d", e.Session, e.Step, e.Occurrence))
	}
	if got, want := strings.Join(steps, " "), ":startup#1 S05:s1#1 S05:startup#1 S05:startup#1"; got != want {
		t.Fatalf("log steps %q, want %q", got, want)
	}

	// A probe outside a startup window is an ordinary scenario request, hence a miss here.
	if status, out := h.chat(probeBody()); status != http.StatusForbidden || !strings.Contains(out, "replay_miss") {
		t.Fatalf("probe in step s3: %d %s", status, out)
	}
	// So is a startup miss, although a server only logs it.
	h.ctl("/_ctl/server-start", nil)
	h.chat(probeBody())
	if status, _ := h.chat(probeBody()); status != http.StatusForbidden {
		t.Fatal("second probe in one startup must be an extra call")
	}
	if m := h.p.Misses(); len(m) != 2 || m[1].Step != StepStartup || m[1].Type != MissExtraCall {
		t.Fatalf("misses %+v", m)
	}
}

// Work a restarted server's worker claims before the harness ends the startup window belongs to the
// step, so record and replay agree whichever side of the window it lands on (S15b).
func TestStartupWindowWork(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	restart := func(h *harness) {
		h.ctl("/_ctl/step", map[string]string{"name": "06-restart"})
		h.ctl("/_ctl/server-start", nil)
	}
	steps := func(h *harness) string {
		var out []string
		for _, e := range h.p.Log() {
			out = append(out, fmt.Sprintf("%s:%s:%s", e.Endpoint, e.Step, e.Key[:4]))
		}
		return strings.Join(out, " ")
	}

	rec := newHarness(t, store, ModeRecord, &embUpstream{})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S15b"})
	restart(rec)
	rec.post("/v1/embeddings", embBody("test"))
	rec.post("/v1/embeddings", embBody("queued work"))
	rec.ctl("/_ctl/step", map[string]string{"name": "06-restart"})

	h := newHarness(t, store, ModeReplay, nil)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S15b"})
	restart(h)
	h.post("/v1/embeddings", embBody("test"))
	h.ctl("/_ctl/step", map[string]string{"name": "06-restart"})
	h.post("/v1/embeddings", embBody("queued work"))
	if m := h.p.Misses(); len(m) != 0 {
		t.Fatalf("misses %+v", m)
	}
	if a, b := steps(rec), steps(h); a != b || strings.Count(a, ":"+StepStartup+":") != 1 {
		t.Fatalf("record %q, replay %q: want equal, probe alone in startup", a, b)
	}
}
