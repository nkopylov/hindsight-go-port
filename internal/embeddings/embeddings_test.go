package embeddings

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func vec(vals ...float32) string {
	b := make([]byte, 4*len(vals))
	for i, v := range vals {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(v))
	}
	return base64.StdEncoding.EncodeToString(b)
}

type handler func(body []byte, n int) (int, string)

type stubRT struct {
	mu       sync.Mutex
	n        int
	bodies   []string
	inFlight atomic.Int32
	peak     atomic.Int32
	delay    time.Duration
	h        handler
}

func (s *stubRT) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	n := s.n
	s.n++
	s.bodies = append(s.bodies, string(b))
	s.mu.Unlock()
	cur := s.inFlight.Add(1)
	for {
		p := s.peak.Load()
		if cur <= p || s.peak.CompareAndSwap(p, cur) {
			break
		}
	}
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	s.inFlight.Add(-1)
	code, out := s.h(b, n)
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out)), Request: req}, nil
}

// echo answers each text with [len(text), index-in-batch], in reverse index order.
func echo(dim int) handler {
	return func(body []byte, _ int) (int, string) {
		var in struct{ Input []string }
		_ = json.Unmarshal(body, &in)
		var parts []string
		for i := len(in.Input) - 1; i >= 0; i-- {
			v := make([]float32, dim)
			v[0] = float32(len(in.Input[i]))
			if dim > 1 {
				v[1] = float32(i)
			}
			parts = append(parts, fmt.Sprintf(`{"index":%d,"embedding":"%s"}`, i, vec(v...)))
		}
		return 200, `{"data":[` + strings.Join(parts, ",") + `],"usage":{"prompt_tokens":` + fmt.Sprint(len(in.Input)) + `,"total_tokens":99}}`
	}
}

type rec struct {
	mu   sync.Mutex
	recs []CallRecord
}

func (r *rec) RecordEmbeddingCall(_ context.Context, c CallRecord) {
	r.mu.Lock()
	r.recs = append(r.recs, c)
	r.mu.Unlock()
}

func newClient(t *testing.T, s *stubRT, dim int, env ...string) *Client {
	t.Helper()
	base := []string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=k",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=m", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://up/v1",
		fmt.Sprintf("HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=%d", dim), "HINDSIGHT_API_EMBEDDINGS_MAX_RETRIES=0"}
	cfg, err := config.Load(append(base, env...))
	if err != nil {
		t.Fatal(err)
	}
	c, err := Open(context.Background(), &cfg.Static, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.Backend.Client = &http.Client{Transport: s}
	c.Backend.Sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

func TestBatchingOrderAndConcurrency(t *testing.T) {
	s := &stubRT{h: echo(2), delay: 20 * time.Millisecond}
	c := newClient(t, s, 2, "HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=3", "HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS=2")
	r := &rec{}
	c.Recorder = r
	texts := make([]string, 10)
	for i := range texts {
		texts[i] = strings.Repeat("x", i+1)
	}
	got, err := c.Embed(context.Background(), texts, Document)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range got {
		if v[0] != float64(i+1) || v[1] != float64(i%3) {
			t.Errorf("vector %d = %v", i, v)
		}
	}
	if s.n != 4 {
		t.Errorf("%d requests, want 4", s.n)
	}
	if p := s.peak.Load(); p != 2 {
		t.Errorf("peak in flight %d, want 2", p)
	}
	if len(r.recs) != 1 || r.recs[0].Scope != "embedding_document" || r.recs[0].InputCount != 10 || r.recs[0].InputTokens != 10 ||
		r.recs[0].Provider != "openai" || r.recs[0].Model != "m" || r.recs[0].Err != nil {
		t.Errorf("trace %+v", r.recs)
	}
}

func TestSharedBoundAcrossCallers(t *testing.T) {
	s := &stubRT{h: echo(1), delay: 20 * time.Millisecond}
	c := newClient(t, s, 1, "HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=1", "HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS=3")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Embed(context.Background(), []string{"a", "b", "c"}, Query); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if p := s.peak.Load(); p > 3 {
		t.Errorf("peak in flight %d over the bound 3", p)
	}
}

func TestBodyFields(t *testing.T) {
	s := &stubRT{h: echo(4)}
	c := newClient(t, s, 4, "HINDSIGHT_API_LLM_SEND_BANK_AS_USER=true",
		`HINDSIGHT_API_EMBEDDINGS_OPENAI_EXTRA_BODY={"provider": {"order": ["openai"]}, "user": "x", "encoding_format": "float"}`)
	c.BankID = func(context.Context) string { return "bank-1" }
	body, err := c.RequestBody(context.Background(), []string{"ü"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"model":"m","input":["ü"],"user":"x","dimensions":4,"encoding_format":"float","provider":{"order":["openai"]}}`; string(body) != want {
		t.Errorf("body %s\nwant %s", body, want)
	}
	c.Backend.ExtraBody = nil
	body, _ = c.RequestBody(context.Background(), []string{"a"})
	if want := `{"model":"m","input":["a"],"user":"bank-1","dimensions":4,"encoding_format":"base64"}`; string(body) != want {
		t.Errorf("body %s\nwant %s", body, want)
	}
	c.SendBankAsUser = false
	body, _ = c.RequestBody(context.Background(), []string{"a"})
	if want := `{"model":"m","input":["a"],"dimensions":4,"encoding_format":"base64"}`; string(body) != want {
		t.Errorf("body %s\nwant %s", body, want)
	}
}

func TestDecimalAnswer(t *testing.T) {
	s := &stubRT{h: func([]byte, int) (int, string) {
		return 200, `{"data":[{"index":1,"embedding":[0.1,2]},{"index":0,"embedding":[1e-320,-3.5]}]}`
	}}
	c := newClient(t, s, 2)
	got, err := c.Embed(context.Background(), []string{"a", "b"}, Document)
	if err != nil {
		t.Fatal(err)
	}
	if got[0][0] != 1e-320 || got[0][1] != -3.5 || got[1][0] != 0.1 || got[1][1] != 2 {
		t.Errorf("vectors %v", got)
	}
}

func TestPrefixesAndTruncation(t *testing.T) {
	s := &stubRT{h: echo(1)}
	c := newClient(t, s, 1, "HINDSIGHT_API_EMBEDDINGS_MAX_INPUT_TOKENS=5", "HINDSIGHT_API_EMBEDDINGS_QUERY_PREFIX=query: ",
		"HINDSIGHT_API_EMBEDDINGS_PASSAGE_PREFIX=passage: ")
	r := &rec{}
	c.Recorder = r
	text := "one two three four five six seven"
	if _, err := c.Embed(context.Background(), []string{text}, Query); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{text}, Document); err != nil {
		t.Fatal(err)
	}
	if want := `{"model":"m","input":["query: one two"],"dimensions":1,"encoding_format":"base64"}`; s.bodies[0] != want {
		t.Errorf("query body %s", s.bodies[0])
	}
	if want := `{"model":"m","input":["passage: one"],"dimensions":1,"encoding_format":"base64"}`; s.bodies[1] != want {
		t.Errorf("passage body %s", s.bodies[1])
	}
	if r.recs[0].Scope != "embedding_query" || r.recs[0].Texts[0] != "one two" {
		t.Errorf("trace %+v", r.recs[0])
	}
}

func TestEmptyInput(t *testing.T) {
	s := &stubRT{h: echo(1)}
	c := newClient(t, s, 1)
	r := &rec{}
	c.Recorder = r
	got, err := c.Embed(context.Background(), nil, Document)
	if err != nil || len(got) != 0 || s.n != 0 || len(r.recs) != 1 || r.recs[0].InputCount != 0 {
		t.Errorf("got %v %v, %d requests, trace %+v", got, err, s.n, r.recs)
	}
}

func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		name, answer, want string
	}{
		{"count", `{"data":[{"index":0,"embedding":"` + vec(1, 2) + `"}]}`, "Embeddings backend returned 1 vectors for 2 input texts; expected exact 1:1 alignment"},
		{"dimension", `{"data":[{"index":0,"embedding":"` + vec(1, 2) + `"},{"index":1,"embedding":"` + vec(1, 2, 3) + `"}]}`, "embedding 1 has dimension 3; expected 2"},
		{"zero", `{"data":[{"index":0,"embedding":""},{"index":1,"embedding":"` + vec(1, 2) + `"}]}`, "embedding 0 has dimension 0; expected 2"},
		{"nan", `{"data":[{"index":0,"embedding":"` + vec(1, 2) + `"},{"index":1,"embedding":"` + vec(float32(math.NaN()), float32(math.Inf(-1))) + `"}]}`,
			"embedding 1 contains 2 non-finite value(s) (NaN/Inf) of 2; the embedding backend produced an unusable vector"},
		{"no data", `{"data":[]}`, "Failed to generate batch embeddings: No embedding data received"},
		{"odd bytes", `{"data":[{"index":0,"embedding":"AAAA"}]}`, "Failed to generate batch embeddings: bytes length not a multiple of item size"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stubRT{h: func([]byte, int) (int, string) { return 200, tc.answer }}
			c := newClient(t, s, 2)
			_, err := c.Embed(context.Background(), []string{"a", "b"}, Document)
			if err == nil || err.Error() != tc.want {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			if c.Down() {
				t.Error("health note set by a non-transient failure")
			}
		})
	}
}

func TestEarliestFailingBatchWins(t *testing.T) {
	s := &stubRT{h: func(body []byte, _ int) (int, string) {
		var in struct{ Input []string }
		_ = json.Unmarshal(body, &in)
		switch in.Input[0] {
		case "b":
			time.Sleep(30 * time.Millisecond)
			return 400, `{"error":{"message":"first"}}`
		case "c":
			return 401, `{"error":{"message":"second"}}`
		}
		return echo(1)(body, 0)
	}}
	c := newClient(t, s, 1, "HINDSIGHT_API_EMBEDDINGS_OPENAI_BATCH_SIZE=1", "HINDSIGHT_API_EMBEDDINGS_MAX_CONCURRENT_REQUESTS=4")
	_, err := c.Embed(context.Background(), []string{"a", "b", "c", "d"}, Document)
	if err == nil || err.Error() != "Failed to generate batch embeddings: Error code: 400 - first" {
		t.Errorf("error %v", err)
	}
}

func TestHealthNote(t *testing.T) {
	var fail atomic.Bool
	s := &stubRT{h: func(body []byte, n int) (int, string) {
		if fail.Load() {
			return 503, `{"error":{"message":"down"}}`
		}
		return echo(1)(body, n)
	}}
	c := newClient(t, s, 1)
	ctx := context.Background()
	if err := c.EnsureReachable(ctx); err != nil || s.n != 0 {
		t.Fatalf("healthy check: %v, %d requests", err, s.n)
	}
	fail.Store(true)
	_, err := c.Embed(ctx, []string{"a"}, Document)
	if err == nil || err.Error() != "Failed to generate batch embeddings: Error code: 503 - down" || !c.Down() {
		t.Fatalf("error %v, down %t", err, c.Down())
	}
	before := len(s.bodies)
	err = c.EnsureReachable(ctx)
	var ue *UnavailableError
	if !errors.As(err, &ue) || err.Error() != "embeddings backend is unreachable: Failed to generate batch embeddings: Error code: 503 - down" {
		t.Fatalf("probe error %v", err)
	}
	if s.bodies[before] != `{"model":"m","input":["ping"],"dimensions":1,"encoding_format":"base64"}` {
		t.Errorf("probe body %s", s.bodies[before])
	}
	fail.Store(false)
	if err := c.EnsureReachable(ctx); err != nil || c.Down() {
		t.Fatalf("recovered check: %v, down %t", err, c.Down())
	}
	n := s.n
	if err := c.EnsureReachable(ctx); err != nil || s.n != n {
		t.Errorf("cleared note still probes")
	}
}

func TestHealthNotePermanentProbeFailure(t *testing.T) {
	var code atomic.Int32
	code.Store(502)
	s := &stubRT{h: func([]byte, int) (int, string) { return int(code.Load()), `{}` }}
	c := newClient(t, s, 1)
	_, _ = c.Embed(context.Background(), []string{"a"}, Document)
	if !c.Down() {
		t.Fatal("502 did not set the note")
	}
	code.Store(401)
	if err := c.EnsureReachable(context.Background()); err != nil || c.Down() {
		t.Errorf("401 probe: %v, down %t", err, c.Down())
	}
}

func TestInsufficientQuota(t *testing.T) {
	s := &stubRT{h: func([]byte, int) (int, string) {
		return 429, `{"error":{"message":"You exceeded your current quota","code":"insufficient_quota"}}`
	}}
	c := newClient(t, s, 1)
	c.Clock = clock.NewFixed(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	_, err := c.Embed(context.Background(), []string{"a"}, Document)
	var rl *llm.RateLimitResetError
	if !errors.As(err, &rl) || !rl.RetryAt.Equal(time.Date(2026, 12, 7, 10, 15, 0, 0, time.UTC)) {
		t.Fatalf("error %#v", err)
	}
	if want := "Embeddings quota exhausted (openai/m); retry at 2026-12-07T10:15:00+00:00: Error code: 429 - You exceeded your current quota"; err.Error() != want {
		t.Errorf("message %q\nwant %q", err.Error(), want)
	}
	if c.Down() {
		t.Error("quota exhaustion set the health note")
	}
	c.down.Store(true)
	var ue *UnavailableError
	if err := c.EnsureReachable(context.Background()); !errors.As(err, &ue) {
		t.Errorf("probe on exhausted quota: %v", err)
	}

	s.h = func([]byte, int) (int, string) { return 429, `{"error":{"message":"slow down","code":"rate_limit"}}` }
	c.down.Store(false)
	_, err = c.Embed(context.Background(), []string{"a"}, Document)
	if err == nil || err.Error() != "Failed to generate batch embeddings: Error code: 429 - slow down" || !c.Down() {
		t.Errorf("plain 429: %v, down %t", err, c.Down())
	}
}

func TestCanceled(t *testing.T) {
	s := &stubRT{h: echo(1)}
	c := newClient(t, s, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Embed(ctx, []string{"a"}, Document)
	if !errors.Is(err, context.Canceled) || c.Down() {
		t.Errorf("error %v, down %t", err, c.Down())
	}
}

func TestEncodingChoice(t *testing.T) {
	for _, tc := range []struct{ model, enc, want string }{
		{"text-embedding-3-small", "o200k_base", "cl100k_base"},
		{"openai/text-embedding-3-small", "o200k_base", "o200k_base"},
		{"other", "cl100k_base", "cl100k_base"},
	} {
		cfg, err := config.Load([]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k",
			"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=" + tc.model, "HINDSIGHT_API_TOKENIZER_ENCODING=" + tc.enc})
		if err != nil {
			t.Fatal(err)
		}
		c, err := FromConfig(&cfg.Static, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.Encoding.Name() != tc.want {
			t.Errorf("%s/%s: %s, want %s", tc.model, tc.enc, c.Encoding.Name(), tc.want)
		}
	}
}

func TestNotInitialized(t *testing.T) {
	cfg, err := config.Load([]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := FromConfig(&cfg.Static, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Embed(context.Background(), []string{"a"}, Document); err == nil {
		t.Error("embed before initialize succeeded")
	}
}
