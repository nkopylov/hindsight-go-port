package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite golden files")

const extractSystem = "You extract facts from the conversation.\nRules:\n1. One fact per line.\n2. Keep dates as written.\n3. Use the speaker's names.\n4. Never invent facts.\n5. Answer in JSON."

func systemBody(system, user string) []byte {
	return []byte(`{"model":"openai/gpt-6-luna","messages":[{"role":"system","content":` + quote(system) + `},` +
		`{"role":"user","content":` + quote(user) + `}],"max_completion_tokens":16000}`)
}

func TestMissDiffGolden(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, &fakeUpstream{})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S12"})
	recorded := systemBody(extractSystem, "Alice moved to Berlin on "+u1+".\nBob stayed.")
	rec.chat(recorded)
	// Changed past the first 120 characters of the system prompt: same pipeline-step fingerprint.
	reqSystem := strings.Replace(extractSystem, "5. Answer in JSON.", "5. Answer in JSON only.", 1)
	// Closer by lines, but another fingerprint: must not be chosen.
	other := systemBody(strings.Replace(reqSystem, "from the conversation", "from the chat", 1), "Alice moved to Berlin on "+u1+".\nBob stayed home.")
	rec.chat(other)

	rep := newHarness(t, store, ModeReplay, nil)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S12"})
	rep.ctl("/_ctl/step", map[string]string{"name": "retain"})
	req := systemBody(reqSystem, "Alice moved to Berlin on "+v1+".\nBob stayed home.")
	status, out := rep.chat(req)
	if status != http.StatusForbidden {
		t.Fatalf("%d %s", status, out)
	}
	var body struct {
		Error struct {
			Type, Nearest, Diff string
			Distance            int
		}
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatal(err)
	}
	m := rep.p.Misses()
	if len(m) != 1 || body.Error.Type != MissReplay || body.Error.Nearest != mustKey(t, recorded).Key ||
		m[0].Nearest != body.Error.Nearest || m[0].Diff != body.Error.Diff || m[0].Distance != 4 || m[0].LabelMismatch {
		t.Fatalf("miss %+v / %+v", m, body.Error)
	}
	golden(t, "testdata/miss_diff.golden", body.Error.Diff)
}

func golden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("%s differs (go test -update to rewrite):\n%s", path, got)
	}
}

func TestMissLabelMismatch(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, &fakeUpstream{})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S20"})
	rec.chat(chatBody(u1+" and "+u1, ""))
	rep := newHarness(t, store, ModeReplay, nil)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S20"})
	if status, out := rep.chat(chatBody(v1+" and "+v2, "")); status != 403 || !strings.Contains(out, `"label_mismatch":true`) {
		t.Fatalf("%d %s", status, out)
	}
	if m := rep.p.Misses(); len(m) != 1 || !m[0].LabelMismatch || !strings.Contains(m[0].Diff, "\n+        \"content\": \"⟨U1⟩ and ⟨U2⟩\"\n") {
		t.Fatalf("%+v", m)
	}
}

// providerCall mirrors the status handling of openai_compatible_llm.py (1.3.0, call loop around :1630-1700):
// 401/403 fail fast, any other error status is retried until max_retries is spent.
func providerCall(t *testing.T, url string, body []byte, maxRetries int) (attempts, status int) {
	t.Helper()
	for attempt := 0; attempt <= maxRetries; attempt++ {
		resp, err := http.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		attempts, status = attempt+1, resp.StatusCode
		if status < 400 || status == 401 || status == 403 {
			return
		}
	}
	return
}

func TestMissIs403AndNotRetried(t *testing.T) {
	h := newHarness(t, Store{Root: t.TempDir(), Corpus: "synthetic"}, ModeReplay, nil)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	attempts, status := providerCall(t, h.srv.URL+"/v1/chat/completions", chatBody("never recorded", ""), 3)
	// the proxy logs the miss after the 403 is on the wire
	waitFor(t, func() bool { return h.p.Idle().InFlight == 0 && len(h.p.Log()) >= 1 })
	if attempts != 1 || status != http.StatusForbidden || len(h.p.Log()) != 1 || len(h.p.Misses()) != 1 {
		t.Fatalf("attempts %d status %d log %d", attempts, status, len(h.p.Log()))
	}
	// Control: the same client retries a 400, which is why misses are not 400.
	bad := newHarness(t, Store{Root: t.TempDir(), Corpus: "synthetic"}, ModeReplay, nil)
	if attempts, status := providerCall(t, bad.srv.URL+"/v1/chat/completions", []byte(`not json`), 3); attempts != 4 || status != 400 {
		t.Fatalf("control: attempts %d status %d", attempts, status)
	}
}

type ctxUpstream func(ctx context.Context) (*UpstreamResponse, error)

func (f ctxUpstream) Do(ctx context.Context, _ string, _ []byte) (*UpstreamResponse, error) {
	return f(ctx)
}

func TestRecordClientAbortBreaksRecording(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	answered := make(chan struct{})
	up := ctxUpstream(func(ctx context.Context) (*UpstreamResponse, error) {
		<-ctx.Done()
		close(answered)
		// An upstream that still answers after the client left: the answer must not be stored.
		return &UpstreamResponse{Status: 200, Body: []byte(`{"choices":[]}`)}, nil
	})
	h := newHarness(t, store, ModeRecord, up)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S13"})
	h.ctl("/_ctl/step", map[string]string{"name": "retain"})
	client := &http.Client{Timeout: 100 * time.Millisecond}
	if _, err := client.Post(h.srv.URL+"/v1/chat/completions", "application/json", bytes.NewReader(chatBody("slow", ""))); err == nil {
		t.Fatal("client did not time out")
	}
	<-answered
	waitFor(t, func() bool { return len(h.p.Misses()) == 1 && h.p.Idle().InFlight == 0 })
	if m := h.p.Misses()[0]; m.Type != MissClientAbort || m.Step != "retain" {
		t.Fatalf("%+v", m)
	}
	dir, _ := store.ScenarioDir("S13")
	if entries, _ := os.ReadDir(filepath.Join(dir, "chat")); len(entries) != 0 {
		t.Fatal("aborted answer was stored")
	}
	if _, err := os.Stat(filepath.Join(dir, brokenFile)); err != nil {
		t.Fatal("recording not marked broken")
	}
	rep, err := New(Options{Store: store, Mode: ModeReplay})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rep.Close() }()
	if err := rep.StartSession("S13", ""); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("replay of a broken recording: %v", err)
	}
	if err := h.p.StartSession("S13", ModeRecord); err != nil {
		t.Fatalf("re-recording must clear the mark: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, brokenFile)); err == nil {
		t.Fatal("broken mark survived a new recording")
	}
}

// arrive sends bodies concurrently in this exact arrival order and returns the answers in receipt order.
func arrive(t *testing.T, h *harness, bodies ...[]byte) []string {
	t.Helper()
	var mu sync.Mutex
	var got []string
	var wg sync.WaitGroup
	for i, b := range bodies {
		wg.Go(func() {
			resp, err := http.Post(h.srv.URL+"/v1/chat/completions", "application/json", bytes.NewReader(b))
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			var r struct {
				Choices []struct{ Message struct{ Content string } }
			}
			if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Choices) == 0 {
				t.Errorf("answer: %v", err)
				return
			}
			mu.Lock()
			got = append(got, r.Choices[0].Message.Content)
			mu.Unlock()
		})
		waitFor(t, func() bool { return h.p.Idle().InFlight == i+1 })
		// answers released a few ms apart could reach got in either order on a loaded 2-CPU host
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	return got
}

func recordThree(t *testing.T) (Store, [][]byte) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, upstreamFunc(func(body []byte) []byte {
		var r struct{ Messages []struct{ Content string } }
		_ = json.Unmarshal(body, &r)
		return []byte(`{"choices":[{"message":{"content":"` + r.Messages[1].Content + `"}}]}`)
	}))
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S14"})
	var bodies [][]byte
	for _, s := range []string{"1", "2", "3"} {
		b := chatBody(s, "")
		rec.chat(b)
		bodies = append(bodies, b)
	}
	return store, bodies
}

func TestReplyOrderReverse(t *testing.T) {
	store, bodies := recordThree(t)
	ro, _ := ParseReplyOrder("reverse")
	ro.Window = 300 * time.Millisecond
	h := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay, ReplyOrder: ro})
	h.ctl("/_ctl/session", map[string]string{"scenario": "S14"})
	if got := arrive(t, h, bodies...); !slices.Equal(got, []string{"3", "2", "1"}) {
		t.Fatalf("answer order %v, want 3 2 1", got)
	}
	// Control: without a reply order the answers come back in arrival order.
	plain := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay, ReplyDelay: 300 * time.Millisecond})
	plain.ctl("/_ctl/session", map[string]string{"scenario": "S14"})
	if got := arrive(t, plain, bodies...); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Fatalf("control order %v", got)
	}
}

func TestReplyOrderPerm(t *testing.T) {
	a, err := ParseReplyOrder("perm:42")
	if err != nil {
		t.Fatal(err)
	}
	p1, p2 := a.permutation(5), a.permutation(5)
	sorted := slices.Sorted(slices.Values(p1))
	if !slices.Equal(p1, p2) || !slices.Equal(sorted, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("perm %v %v", p1, p2)
	}
	if r, _ := ParseReplyOrder("reverse"); !slices.Equal(r.permutation(3), []int{2, 1, 0}) {
		t.Fatal("reverse")
	}
	for _, bad := range []string{"perm:", "perm:x", "random"} {
		if _, err := ParseReplyOrder(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestReplyDelayChatOnly(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord, Upstream: &embUpstream{}, ReplyDelay: 150 * time.Millisecond})
	h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	start := time.Now()
	if status, _ := h.post("/v1/embeddings", embBody("x")); status != 200 || time.Since(start) >= 150*time.Millisecond {
		t.Fatalf("embeddings delayed: %v", time.Since(start))
	}
	start = time.Now()
	if status, _ := h.chat(chatBody("x", "")); status != 403 && status != 502 && status != 200 {
		t.Fatalf("status %d", status)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatalf("chat answered after %v", time.Since(start))
	}
}

func TestChatDeny(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	h := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord, Upstream: &embUpstream{}, DenyChat: true})
	h.ctl("/_ctl/session", map[string]string{"scenario": "R01"})
	for range 2 {
		if status, out := h.chat(chatBody("x", "")); status != 403 || !strings.Contains(out, `"type":"chat_denied"`) {
			t.Fatalf("%d %s", status, out)
		}
	}
	if status, _ := h.post("/v1/embeddings", embBody("x")); status != 200 {
		t.Fatal("embeddings must still be served")
	}
	if st := h.p.Stats(); st.Misses[MissChatDenied] != 2 || st.Requests["embeddings"] != 1 {
		t.Fatalf("%+v", st)
	}
	dir, _ := store.ScenarioDir("R01")
	if entries, _ := os.ReadDir(filepath.Join(dir, "chat")); len(entries) != 0 {
		t.Fatal("denied chat was recorded")
	}
}

func TestCtlLogMissesIdleStats(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	usage := `"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"completion_tokens_details":{"reasoning_tokens":3},"cost":0.25}`
	both := &mixedUpstream{chat: upstreamFunc(func([]byte) []byte {
		return []byte(`{"choices":[{"message":{"content":"ok"}}],` + usage + `}`)
	}), emb: &embUpstream{}}
	h := newHarness(t, store, ModeRecord, both)
	h.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	h.ctl("/_ctl/step", map[string]string{"name": "retain"})
	h.chat(chatBody("a", ""))
	h.chat(chatBody("a", ""))
	h.post("/v1/embeddings", embBody("one two", "three"))

	st := h.p.Stats()
	if st.Requests["chat"] != 2 || st.Requests["embeddings"] != 2 {
		t.Fatalf("requests %+v", st.Requests)
	}
	if u := st.Usage["chat"]["upstream"]; u == nil || *u != (Usage{PromptTokens: 20, CompletionTokens: 10, TotalTokens: 30, ReasoningTokens: 6, Cost: 0.5}) {
		t.Fatalf("chat usage %+v", u)
	}
	if u := st.Usage["embeddings"]["upstream"]; u == nil || u.PromptTokens != 3 {
		t.Fatalf("embeddings usage %+v", u)
	}

	rep := newHarness(t, store, ModeReplay, nil)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "S01"})
	rep.ctl("/_ctl/step", map[string]string{"name": "retain"})
	rep.chat(chatBody("a", ""))
	rep.chat(chatBody("b", ""))
	if u := rep.p.Stats().Usage["chat"]["replay"]; u == nil || u.TotalTokens != 15 || rep.p.Stats().Usage["chat"]["upstream"] != nil {
		t.Fatalf("replay usage %+v", rep.p.Stats().Usage)
	}

	get := func(path string) string {
		resp, err := http.Get(rep.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		return b.String()
	}
	logLines := strings.Split(strings.TrimSpace(get("/_ctl/log?session=S01")), "\n")
	if len(logLines) != 2 || !strings.Contains(logLines[0], `"step":"retain"`) || !strings.Contains(logLines[0], `"usage":{"prompt_tokens":10`) ||
		!strings.Contains(logLines[0], `"t_start":"`) || !strings.Contains(logLines[1], `"source":"miss"`) {
		t.Fatalf("log %q", logLines)
	}
	if get("/_ctl/log?session=other") != "" {
		t.Fatal("session filter")
	}
	if misses := get("/_ctl/misses"); strings.Count(misses, "\n") != 1 || !strings.Contains(misses, `"type":"replay_miss"`) {
		t.Fatalf("misses %q", misses)
	}
	var idle Idle
	if err := json.Unmarshal([]byte(get("/_ctl/idle")), &idle); err != nil || idle.InFlight != 0 {
		t.Fatalf("idle %+v %v", idle, err)
	}
	var stats Stats
	if err := json.Unmarshal([]byte(get("/_ctl/stats")), &stats); err != nil || stats.Misses[MissReplay] != 1 {
		t.Fatalf("stats %+v %v", stats, err)
	}
}

type mixedUpstream struct{ chat, emb Upstream }

func (m *mixedUpstream) Do(ctx context.Context, path string, body []byte) (*UpstreamResponse, error) {
	if path == "/embeddings" {
		return m.emb.Do(ctx, path, body)
	}
	return m.chat.Do(ctx, path, body)
}

func TestUnifiedDiffHunks(t *testing.T) {
	a := strings.Split("a b c d e f g h i j k l m n o p", " ")
	b := slices.Clone(a)
	b[1] = "B"
	b = slices.Insert(b, 14, "X")
	b = b[:len(b)-1]
	got := unifiedDiff(a, b, "a", "b")
	want := "--- a\n+++ b\n@@ -1,5 +1,5 @@\n a\n-b\n+B\n c\n d\n e\n@@ -12,5 +12,5 @@\n l\n m\n n\n+X\n o\n-p\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if d := editDistance(interner{}.ids(a), interner{}.ids(a), 0); d != 0 {
		t.Fatal(d)
	}
	if got := unifiedDiff(nil, []string{"x"}, "a", "b"); got != "--- a\n+++ b\n@@ -0,0 +1 @@\n+x\n" {
		t.Fatalf("%q", got)
	}
}
