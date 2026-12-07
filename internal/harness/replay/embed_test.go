package replay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// embUpstream returns an 8-float vector per text; with noise the vector also depends on the call
// number, like a real upstream whose last bits vary, so only the store can make answers repeatable.
type embUpstream struct {
	mu      sync.Mutex
	calls   int
	noise   bool
	decimal string // if set, the embedding is this JSON array instead of base64
}

func (u *embUpstream) Do(_ context.Context, path string, body []byte) (*UpstreamResponse, error) {
	if path != "/embeddings" {
		return nil, fmt.Errorf("unexpected path %s", path)
	}
	var req struct {
		Input []string `json:"input"`
		Model string   `json:"model"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	if len(req.Input) != 1 {
		return nil, fmt.Errorf("upstream got %d texts in one request, want 1", len(req.Input))
	}
	u.mu.Lock()
	u.calls++
	salt := 0
	if u.noise {
		salt = u.calls
	}
	u.mu.Unlock()
	var emb any = fakeVectorB64(req.Input[0], salt)
	if u.decimal != "" {
		emb = json.RawMessage(u.decimal)
	}
	n := len(strings.Fields(req.Input[0]))
	out, _ := json.Marshal(map[string]any{
		"object": "list", "model": "text-embedding-3-small",
		"data":  []any{map[string]any{"object": "embedding", "index": 0, "embedding": emb}},
		"usage": map[string]int{"prompt_tokens": n, "total_tokens": n},
	})
	return &UpstreamResponse{Status: 200, Headers: map[string]string{"content-type": "application/json"}, Body: out}, nil
}

func (u *embUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

func fakeVectorB64(text string, salt int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d\x00%s", salt, text))
	buf := make([]byte, 0, 32)
	for i := range 8 {
		f := math.Float32frombits(binary.BigEndian.Uint32(sum[4*i:])&0x3fffffff | 0x00800000) // finite, normal
		buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(f))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func embBody(texts ...string) []byte {
	b, _ := json.Marshal(map[string]any{"model": "openai/text-embedding-3-small", "input": texts, "encoding_format": "base64"})
	return b
}

// embeddings posts texts and returns the raw embedding JSON of each.
func embeddings(t testing.TB, h http.Handler, texts ...string) []string {
	t.Helper()
	status, out := serveDirect(h, "/v1/embeddings", embBody(texts...))
	if status != 200 {
		t.Fatalf("embeddings %q: %d %s", texts, status, out)
	}
	var r struct {
		Data []struct {
			Index     int             `json:"index"`
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &r); err != nil || len(r.Data) != len(texts) {
		t.Fatalf("embeddings answer %s: %v", out, err)
	}
	res := make([]string, len(texts))
	for i, d := range r.Data {
		if d.Index != i {
			t.Fatalf("index %d at position %d", d.Index, i)
		}
		res[i] = string(d.Embedding)
	}
	return res
}

func serveDirect(h http.Handler, path string, body []byte) (int, []byte) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	return rec.Code, rec.Body.Bytes()
}

func newProxy(t testing.TB, opts Options) *Proxy {
	t.Helper()
	p, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func session(t testing.TB, p *Proxy, scenario string) {
	t.Helper()
	if err := p.StartSession(scenario, ""); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddingRecordReplay(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &embUpstream{noise: true}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
	session(t, rec, "S10")
	got := embeddings(t, rec.Handler(), "Мария переехала", "Jürgen zog um", "Мария переехала")
	if up.count() != 2 || got[0] != got[2] {
		t.Fatalf("upstream calls %d, duplicate text vectors %s / %s", up.count(), got[0], got[2])
	}
	status, out := serveDirect(rec.Handler(), "/v1/embeddings", embBody("a b c", "d"))
	if status != 200 || !strings.Contains(string(out), `"usage":{"prompt_tokens":4,"total_tokens":4}`) ||
		!strings.HasPrefix(string(out), `{"object":"list","data":[{"object":"embedding","index":0,"embedding":"`) {
		t.Fatalf("answer shape: %s", out)
	}

	dir, _ := store.ScenarioDir("S10")
	k := mustEmbKey(t, "Jürgen zog um")
	er, err := LoadEmb(dir, k)
	if err != nil || er == nil || er.Text == nil || *er.Text != "Jürgen zog um" || er.Model != "text-embedding-3-small" ||
		string(er.Params) != `{"encoding_format":"base64","model":"openai/text-embedding-3-small"}` {
		t.Fatalf("emb record %+v %v", er, err)
	}

	rep := newProxy(t, Options{Store: store, Mode: ModeReplay})
	session(t, rep, "S10")
	again := embeddings(t, rep.Handler(), "Jürgen zog um")
	again = append(again, embeddings(t, rep.Handler(), "Мария переехала", "Мария переехала")...)
	if again[0] != got[1] || again[1] != got[0] || again[2] != got[0] {
		t.Fatalf("replay differs: %q vs %q", again, got)
	}
	// A single string input is the same text as a one-element list.
	single, _ := json.Marshal(map[string]any{"model": "openai/text-embedding-3-small", "input": "Jürgen zog um", "encoding_format": "base64"})
	if status, out := serveDirect(rep.Handler(), "/v1/embeddings", single); status != 200 || !strings.Contains(string(out), got[1]) {
		t.Fatalf("string input: %d %s", status, out)
	}

	// record wipes the scenario's previous emb fixtures.
	session(t, rec, "S10")
	if entries, _ := os.ReadDir(filepath.Join(dir, "emb")); len(entries) != 0 {
		t.Fatalf("record kept %d old emb fixtures", len(entries))
	}
}

func mustEmbKey(t *testing.T, text string) string {
	t.Helper()
	r, err := parseEmbRequest(embBody(text))
	if err != nil {
		t.Fatal(err)
	}
	return r.keys[0]
}

func TestEmbeddingKeyIndependentOfBatchAndOrder(t *testing.T) {
	a, _ := parseEmbRequest(embBody("x", "y"))
	b, _ := parseEmbRequest([]byte(`{"encoding_format":"base64","input":["y","z","x"],"model":"openai/text-embedding-3-small"}`))
	if a.keys[0] != b.keys[2] || a.keys[1] != b.keys[0] {
		t.Fatal("per-text keys depend on batching")
	}
	c, _ := parseEmbRequest([]byte(`{"model":"openai/text-embedding-3-small","input":["x"],"encoding_format":"base64","dimensions":1536}`))
	if c.keys[0] == a.keys[0] {
		t.Fatal("dimensions must be part of the key")
	}
	for _, bad := range []string{`{"input":[1,2]}`, `{"input":[]}`, `{"model":"m"}`, `{"input":["x"],"text":"y"}`, `[]`} {
		if _, err := parseEmbRequest([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestEmbeddingBase64Passthrough(t *testing.T) {
	// -0, the smallest subnormal, a quiet NaN with payload, +Inf: any float32 bit pattern survives.
	var buf []byte
	for _, bits := range []uint32{0x80000000, 0x00000001, 0x7fc01234, 0x7f800000} {
		buf = binary.LittleEndian.AppendUint32(buf, bits)
	}
	b64 := base64.StdEncoding.EncodeToString(buf)
	up := upstreamFunc(func([]byte) []byte {
		return []byte(`{"data":[{"embedding":"` + b64 + `","index":0,"object":"embedding"}],"model":"m","object":"list","usage":{"prompt_tokens":1,"total_tokens":1}}`)
	})
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
	session(t, rec, "S01")
	rep := newProxy(t, Options{Store: store, Mode: ModeReplay})
	for _, p := range []*Proxy{rec, rep} {
		if p == rep {
			session(t, rep, "S01")
		}
		if got := embeddings(t, p.Handler(), "t"); got[0] != `"`+b64+`"` {
			t.Fatalf("embedding %s, want %q", got[0], b64)
		}
	}
	if st := rec.Stats(); st.DecimalEmbeddings != 0 {
		t.Fatal("base64 answer flagged as decimal")
	}
}

func TestEmbeddingDecimalFlagged(t *testing.T) {
	const arr = `[0.1,1e-45,-0.0,3.4028234663852886e+38]`
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: &embUpstream{decimal: arr}})
	session(t, rec, "S01")
	if got := embeddings(t, rec.Handler(), "t"); got[0] != arr {
		t.Fatalf("decimal embedding %s, want verbatim %s", got[0], arr)
	}
	if st := rec.Stats(); st.DecimalEmbeddings != 1 || !rec.Log()[0].Decimal {
		t.Fatalf("decimal answer not flagged: %+v", st)
	}
	rep := newProxy(t, Options{Store: store, Mode: ModeReplay})
	session(t, rep, "S01")
	if got := embeddings(t, rep.Handler(), "t"); got[0] != arr || !rep.Log()[0].Decimal {
		t.Fatalf("replayed decimal embedding %s", got[0])
	}
}

func TestEmbeddingPrivateCorpusOmitsText(t *testing.T) {
	const secret = "Тайный текст семьи"
	store := Store{Root: t.TempDir(), Corpus: "private/family"}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: &embUpstream{}})
	session(t, rec, "S01")
	embeddings(t, rec.Handler(), secret)
	dir, _ := store.ScenarioDir("S01")
	raw, err := os.ReadFile(embPath(dir, mustEmbKey(t, secret)))
	if err != nil || strings.Contains(string(raw), secret) || strings.Contains(string(raw), `"text"`) ||
		!strings.Contains(string(raw), `"text_sha256"`) {
		t.Fatalf("private emb record leaks text or lacks its hash: %v\n%s", err, raw)
	}
	rep := newProxy(t, Options{Store: store, Mode: ModeReplay})
	session(t, rep, "S01")
	if status, out := serveDirect(rep.Handler(), "/v1/embeddings", embBody(secret+"!")); status != 403 || strings.Contains(string(out), secret) {
		t.Fatalf("private miss: %d %s", status, out)
	}
}

func TestEmbeddingMissIs403WithNearest(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: &embUpstream{}})
	session(t, rec, "S12")
	embeddings(t, rec.Handler(), "Alice moved to Berlin in May", "Bob likes tea")

	runDir := t.TempDir()
	rep := newProxy(t, Options{Store: store, Mode: ModeReplay, RunDir: runDir})
	session(t, rep, "S12")
	rep.SetStep("recall")
	status, out := serveDirect(rep.Handler(), "/v1/embeddings", embBody("Bob likes tea", "Alice moved to Paris in May"))
	if status != http.StatusForbidden || !strings.Contains(string(out), `"type":"replay_miss"`) {
		t.Fatalf("%d %s", status, out)
	}
	m := rep.Misses()
	if len(m) != 1 || m[0].Endpoint != "embeddings" || m[0].Step != "recall" || m[0].Nearest != mustEmbKey(t, "Alice moved to Berlin in May") ||
		m[0].Distance != 2 || !strings.Contains(m[0].Diff, "-Berlin\n+Paris\n") {
		t.Fatalf("misses %+v", m)
	}
	lines, err := os.ReadFile(filepath.Join(runDir, "misses.jsonl"))
	if err != nil || strings.Count(string(lines), "\n") != 1 || !strings.Contains(string(lines), `"nearest":"`+m[0].Nearest) {
		t.Fatalf("misses.jsonl: %v %s", err, lines)
	}
}

func TestEmbeddingConcurrentSameTextRecordedOnce(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	gate := make(chan struct{})
	up := &blockingEmb{embUpstream: embUpstream{noise: true}, gate: gate}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
	session(t, rec, "S01")
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Go(func() {
			status, out := serveDirect(rec.Handler(), "/v1/embeddings", embBody("same text"))
			if status != 200 {
				t.Errorf("%d %s", status, out)
			}
			got[i] = string(out)
		})
	}
	waitFor(t, func() bool { return rec.Idle().InFlight == len(got) })
	close(gate)
	wg.Wait()
	for _, g := range got {
		if g != got[0] {
			t.Fatalf("concurrent answers differ: %q", got)
		}
	}
	if up.count() != 1 {
		t.Fatalf("upstream calls %d, want 1", up.count())
	}
}

type blockingEmb struct {
	embUpstream
	gate chan struct{}
}

func (b *blockingEmb) Do(ctx context.Context, path string, body []byte) (*UpstreamResponse, error) {
	<-b.gate
	return b.embUpstream.Do(ctx, path, body)
}

func waitFor(t testing.TB, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in 5s")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// partition splits texts into consecutive batches of 1..4 texts chosen by cuts.
func partition(texts []string, cuts []byte) [][]string {
	var out [][]string
	for i := 0; len(texts) > 0; i++ {
		n := len(texts)
		if i < len(cuts) {
			n = min(n, 1+int(cuts[i]%4))
		}
		out = append(out, texts[:n])
		texts = texts[n:]
	}
	return out
}

// FuzzEmbeddingRebatch: any split of the same texts into requests yields bit-identical per-text vectors.
func FuzzEmbeddingRebatch(f *testing.F) {
	f.Add([]byte("alpha\x00beta\x00gamma\x00alpha"), []byte{1, 2, 3}, []byte{3})
	f.Add([]byte("Мария\x00Jürgen Müller\x00\x00x"), []byte{0}, []byte{1, 1, 1})
	f.Add([]byte("one"), []byte{}, []byte{7})
	f.Fuzz(func(t *testing.T, raw, cutsA, cutsB []byte) {
		texts := strings.Split(strings.ToValidUTF8(string(raw), "�"), "\x00")
		if len(texts) > 24 {
			texts = texts[:24]
		}
		store := Store{Root: t.TempDir(), Corpus: "synthetic"}
		up := &embUpstream{noise: true}
		rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
		session(t, rec, "F")
		want := map[string]string{}
		for _, batch := range partition(texts, cutsA) {
			for i, e := range embeddings(t, rec.Handler(), batch...) {
				if prev, ok := want[batch[i]]; ok && prev != e {
					t.Fatalf("text %q got two vectors in one recording", batch[i])
				}
				want[batch[i]] = e
			}
		}
		calls := up.count()
		for _, mode := range []Mode{ModeReplay, ModeReplayOrRecord} {
			p := newProxy(t, Options{Store: store, Mode: mode, Upstream: up})
			if err := p.StartSession("F", mode); err != nil {
				t.Fatal(err)
			}
			for _, batch := range partition(texts, cutsB) {
				for i, e := range embeddings(t, p.Handler(), batch...) {
					if e != want[batch[i]] {
						t.Fatalf("%s: text %q: %s, recorded %s", mode, batch[i], e, want[batch[i]])
					}
				}
			}
		}
		if up.count() != calls {
			t.Fatal("re-batched replay reached the upstream")
		}
	})
}

// TestDevstubThroughProxy records harness/devstub through the proxy and replays it.
func TestDevstubThroughProxy(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	script, _ := filepath.Abs("../../../harness/devstub/devstub.py")
	cmd := exec.Command(py, "-I", script, "--port", "0")
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	base, ok := strings.CutPrefix(strings.TrimSpace(line), "devstub listening on ")
	if err != nil || !ok {
		t.Fatalf("devstub start: %q %v", line, err)
	}
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &HTTPUpstream{BaseURL: base, Client: &http.Client{Timeout: 10 * time.Second}, MaxAttempts: 1}
	rec := newProxy(t, Options{Store: store, Mode: ModeRecord, Upstream: up})
	session(t, rec, "S10")
	texts := []string{"Позавчера Мария переехала в Берлин.", "Letzten Dienstag ist Jürgen nach München gezogen."}
	got := embeddings(t, rec.Handler(), texts...)
	if got[0] == got[1] {
		t.Fatal("ru and de texts embed equally")
	}
	var s string
	if err := json.Unmarshal([]byte(got[0]), &s); err != nil {
		t.Fatalf("devstub did not answer base64: %.80s", got[0])
	}
	if raw, _ := base64.StdEncoding.DecodeString(s); len(raw) != 1536*4 {
		t.Fatalf("width %d bytes", len(raw))
	}
	_ = cmd.Process.Kill()
	rep := newProxy(t, Options{Store: store, Mode: ModeReplay})
	session(t, rep, "S10")
	again := embeddings(t, rep.Handler(), texts[1])
	if again[0] != got[1] {
		t.Fatal("replay differs from devstub recording")
	}
}
