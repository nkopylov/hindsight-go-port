package replay

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const faultsYAML = `
faults:
  - name: rate
    step: 02-fail
    scope: llm
    times: 2
    response:
      status: 429
      headers: {x-ratelimit-reset: "1772355660000", retry-after: "1"}
  - name: boom
    step: 02-fail
    scope: embeddings
    times: 1
    response: {status: 500}
  - name: auth
    step: 03-kinds
    scope: llm
    match: "unauthorized"
    response: {status: 401}
  - name: forbid
    step: 03-kinds
    scope: llm
    match: "forbidden"
    response: {status: 403}
  - name: badjson
    step: 03-kinds
    scope: llm
    match: "badjson"
    response: {status: 200, body: "{not json"}
  - name: truncated
    step: 03-kinds
    scope: llm
    match: "truncated"
    response:
      status: 200
      body:
        choices:
          - index: 0
            finish_reason: length
            message: {role: assistant, content: '{"facts": [{"what": "cut'}
`

func parseTestFaults(t *testing.T, doc string) []FaultRule {
	t.Helper()
	rules, err := ParseFaults([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

// TestFaultKindsFireExactlyTimes: every kind of fault answers exactly its first `times` matching
// requests, in record and in replay over the same recording, and each answer is logged with the rule.
func TestFaultKindsFireExactlyTimes(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rules := parseTestFaults(t, faultsYAML)
	play := func(h *harness) []int {
		if err := h.p.SetFaults(rules); err != nil {
			t.Fatal(err)
		}
		var codes []int
		add := func(s int, _ string) { codes = append(codes, s) }
		h.p.SetStep("01-ok")
		add(h.chat(chatBody("question", "")))
		h.p.SetStep("02-fail")
		for range 3 {
			add(h.chat(chatBody("question", "")))
		}
		for range 2 {
			add(h.post("/v1/embeddings", embBody("text")))
		}
		h.p.SetStep("03-kinds")
		for _, m := range []string{"unauthorized", "forbidden", "badjson", "truncated", "unauthorized"} {
			add(h.chat(chatBody(m, "")))
		}
		return codes
	}
	want := []int{200, 429, 429, 200, 500, 200, 401, 403, 200, 200, 200}
	rec := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord,
		Upstream: &mixedUpstream{chat: &fakeUpstream{}, emb: &embUpstream{}}})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "F01"})
	if got := play(rec); !slices.Equal(got, want) {
		t.Fatalf("record %v, want %v", got, want)
	}
	rep := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay})
	rep.ctl("/_ctl/session", map[string]string{"scenario": "F01"})
	if got := play(rep); !slices.Equal(got, want) {
		t.Fatalf("replay %v, want %v", got, want)
	}
	if m := rep.p.Misses(); len(m) != 0 {
		t.Fatalf("faults must not consume recorded occurrences: misses %+v", m)
	}
	for _, h := range []*harness{rec, rep} {
		fired := map[string]int{}
		for _, e := range h.p.Log() {
			if e.Fault != "" {
				fired[e.Fault]++
				if e.Source != "fault" {
					t.Errorf("fault entry %+v: source %q", e, e.Source)
				}
			}
		}
		wantFired := map[string]int{"rate": 2, "boom": 1, "auth": 1, "forbid": 1, "badjson": 1, "truncated": 1}
		if !equalCounts(fired, wantFired) {
			t.Errorf("fired %v, want %v", fired, wantFired)
		}
		if st := h.p.Stats(); !equalCounts(st.Faults, wantFired) {
			t.Errorf("stats faults %v", st.Faults)
		}
	}
}

func equalCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestFaultResponseBytes: status, headers and body of a fault are served as written; a body given
// as YAML is JSON with the key order of the file; an error status without a body gets an
// OpenAI-shaped error.
func TestFaultResponseBytes(t *testing.T) {
	rules := parseTestFaults(t, faultsYAML)
	h := newHarnessOpts(t, Options{Store: Store{Root: t.TempDir(), Corpus: "synthetic"}, Mode: ModeReplay})
	h.ctl("/_ctl/session", map[string]string{"scenario": "F02"})
	if err := h.p.SetFaults(rules); err != nil {
		t.Fatal(err)
	}
	h.p.SetStep("02-fail")
	resp, err := http.Post(h.srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(string(chatBody("q", ""))))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("X-Ratelimit-Reset") != "1772355660000" || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("429: %d %v", resp.StatusCode, resp.Header)
	}
	if s, out := h.post("/v1/embeddings", embBody("x")); s != 500 || !strings.Contains(out, `"type":"fault"`) || !strings.Contains(out, "boom") {
		t.Fatalf("500 default body: %d %s", s, out)
	}
	h.p.SetStep("03-kinds")
	if s, out := h.chat(chatBody("badjson", "")); s != 200 || out != "{not json" {
		t.Fatalf("raw body: %d %q", s, out)
	}
	s, out := h.chat(chatBody("truncated", ""))
	want := `{"choices":[{"index":0,"finish_reason":"length","message":{"role":"assistant","content":"{\"facts\": [{\"what\": \"cut"}}]}`
	if s != 200 || out != want {
		t.Fatalf("truncated body: %d\n%s\nwant\n%s", s, out, want)
	}
}

// TestFaultStartupProbeUntouched: the startup window is never faulted.
func TestFaultStartupProbeUntouched(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord, Upstream: &fakeUpstream{}})
	h.ctl("/_ctl/session", map[string]string{"scenario": "F03"})
	if err := h.p.SetFaults([]FaultRule{{Name: "all", Scope: "llm", Times: 5, Response: &FaultResponse{Status: 500}}}); err != nil {
		t.Fatal(err)
	}
	h.p.ServerStart()
	probe := []byte(`{"model":"m","messages":[{"role":"user","content":"Say 'ok'"}]}`)
	if s, out := h.chat(probe); s != 200 {
		t.Fatalf("probe faulted: %d %s", s, out)
	}
}

// TestFaultValidation rejects rules that cannot fire or are ambiguous.
func TestFaultValidation(t *testing.T) {
	for name, doc := range map[string]string{
		"scope":     "faults: [{scope: chat, response: {status: 500}}]",
		"nothing":   "faults: [{scope: llm}]",
		"status":    "faults: [{scope: llm, response: {status: 0}}]",
		"times":     "faults: [{scope: llm, times: -1, response: {status: 500}}]",
		"dup":       "faults: [{name: a, scope: llm, response: {status: 500}}, {name: a, scope: llm, response: {status: 500}}]",
		"key":       "faults: [{scope: llm, delay: 1s, response: {status: 500}}]",
		"respkey":   "faults: [{scope: llm, response: {status: 500, delay: 1}}]",
		"hold name": "faults: [{scope: llm, hold: 'a b'}]",
	} {
		if _, err := ParseFaults([]byte(doc)); err == nil {
			t.Errorf("%s: accepted %s", name, doc)
		}
	}
	rules := parseTestFaults(t, "faults: [{scope: llm, response: {status: 500}}, {scope: embeddings, hold: b1}]")
	if rules[0].Name != "fault-1" || rules[0].Times != 1 || rules[1].Name != "fault-2" || rules[1].Times != 1 {
		t.Fatalf("defaults %+v", rules)
	}
}

// TestBarrierHoldsUntilRelease: a held request is not answered before release; wait_held sees it
// arrive; the proxy counts it in flight and held; after release it is served from the store like
// any other request, and the log names the barrier.
func TestBarrierHoldsUntilRelease(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &fakeUpstream{}
	h := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
	h.ctl("/_ctl/session", map[string]string{"scenario": "B01"})
	if err := h.p.SetFaults(parseTestFaults(t, "faults: [{scope: llm, match: consolidate, hold: cons}]")); err != nil {
		t.Fatal(err)
	}
	h.p.SetStep("01-x")
	type result struct {
		status int
		body   string
	}
	done := make(chan result, 1)
	go func() {
		s, out := h.chat(chatBody("consolidate this", ""))
		done <- result{s, out}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.p.WaitHeld(ctx, "cons", 1); err != nil {
		t.Fatal(err)
	}
	if s, _ := h.chat(chatBody("other request", "")); s != 200 {
		t.Fatalf("an unmatched request is not held: %d", s)
	}
	select {
	case r := <-done:
		t.Fatalf("answered before release: %+v", r)
	case <-time.After(300 * time.Millisecond):
	}
	if idle := h.p.Idle(); idle.InFlight != 1 || idle.Held != 1 {
		t.Fatalf("idle %+v, want one held in flight", idle)
	}
	if up.count() != 1 {
		t.Fatalf("held request reached the upstream: %d calls", up.count())
	}
	if err := h.p.Release("cons"); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.status != 200 || content(t, r.body) != "answer 2 about " {
		t.Fatalf("after release: %+v", r)
	}
	if idle := h.p.Idle(); idle.InFlight != 0 || idle.Held != 0 {
		t.Fatalf("idle after release %+v", idle)
	}
	var held []LogEntry
	for _, e := range h.p.Log() {
		if e.Held != "" {
			held = append(held, e)
		}
	}
	if len(held) != 1 || held[0].Held != "cons" || held[0].Source != "upstream" {
		t.Fatalf("log %+v", held)
	}
	// times: 1 — the next matching request passes
	if s, _ := h.chat(chatBody("consolidate again", "")); s != 200 {
		t.Fatalf("second match: %d", s)
	}
	if err := h.p.Release("nope"); err == nil {
		t.Fatal("release of an undeclared barrier accepted")
	}
}

// TestBarrierWithFaultAndCtl: a barrier rule with a response answers with it after release; the
// control endpoints set rules, report the barrier and release it.
func TestBarrierWithFaultAndCtl(t *testing.T) {
	h := newHarnessOpts(t, Options{Store: Store{Root: t.TempDir(), Corpus: "synthetic"}, Mode: ModeReplay})
	h.ctl("/_ctl/session", map[string]string{"scenario": "B02"})
	h.ctl("/_ctl/faults", map[string]any{"rules": []map[string]any{{"name": "gone", "scope": "embeddings", "hold": "del",
		"response": map[string]any{"status": 503, "body": `{"error":"later"}`}}}})
	var wg sync.WaitGroup
	var status int
	var body string
	wg.Go(func() { status, body = h.post("/v1/embeddings", embBody("t")) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(h.srv.URL + "/_ctl/held?name=del")
		if err != nil {
			t.Fatal(err)
		}
		var st BarrierState
		_ = json.NewDecoder(resp.Body).Decode(&st)
		_ = resp.Body.Close()
		if st.Arrived == 1 && st.Waiting == 1 && !st.Released {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("barrier state %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.ctl("/_ctl/release", map[string]string{"name": "del"})
	wg.Wait()
	if status != 503 || body != `{"error":"later"}` {
		t.Fatalf("%d %s", status, body)
	}
	log := h.p.Log()
	if len(log) != 1 || log[0].Fault != "gone" || log[0].Held != "del" || log[0].Status != 503 {
		t.Fatalf("log %+v", log)
	}
}

// TestBarrierSessionChangeReleases: a new session frees requests still held by the old one.
func TestBarrierSessionChangeReleases(t *testing.T) {
	h := newHarnessOpts(t, Options{Store: Store{Root: t.TempDir(), Corpus: "synthetic"}, Mode: ModeReplay})
	h.ctl("/_ctl/session", map[string]string{"scenario": "B03"})
	if err := h.p.SetFaults([]FaultRule{{Scope: "llm", Hold: "x"}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() { s, _ := h.chat(chatBody("q", "")); done <- s }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.p.WaitHeld(ctx, "x", 1); err != nil {
		t.Fatal(err)
	}
	h.ctl("/_ctl/session", map[string]string{"scenario": "B04"})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("held request not freed by the session change")
	}
}

// TestReleasedBarrierIsNotHeld: a request let go by Release stops counting as held at once, before its
// goroutine wakes and leaves the barrier, so a quiescence wait right after a release step does not see it.
func TestReleasedBarrierIsNotHeld(t *testing.T) {
	h := newHarnessOpts(t, Options{Store: Store{Root: t.TempDir(), Corpus: "synthetic"}, Mode: ModeRecord, Upstream: &fakeUpstream{}})
	h.ctl("/_ctl/session", map[string]string{"scenario": "B04"})
	if err := h.p.SetFaults(parseTestFaults(t, "faults: [{scope: llm, match: consolidate, hold: cons}]")); err != nil {
		t.Fatal(err)
	}
	h.p.SetStep("01-x")
	done := make(chan int, 1)
	go func() {
		s, _ := h.chat(chatBody("consolidate this", ""))
		done <- s
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.p.WaitHeld(ctx, "cons", 1); err != nil {
		t.Fatal(err)
	}
	h.p.mu.Lock()
	b := h.p.flt.barriers["cons"]
	b.Released = true
	close(b.ch)
	held := h.p.heldCount()
	h.p.mu.Unlock()
	if held != 0 {
		t.Fatalf("held %d right after release, want 0", held)
	}
	if s := <-done; s != 200 {
		t.Fatalf("released request: %d", s)
	}
}
