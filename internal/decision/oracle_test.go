//go:build oracle

package decision

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func pick[T any](r *rand.Rand, l ...T) T { return l[r.IntN(len(l))] }

// endpoint answers from the request's own content, so that parallel requests get the same answers in any order.
type endpoint struct {
	mu     sync.Mutex
	model  string // late requests of an earlier case name another one
	seen   []string
	tries  map[string]int
	limit  int    // the longest body it takes, 0 for any
	fail   int    // how often each request fails first
	status int    // of those failures
	broken string // answers every request when set
	plugin bool
}

func hash(s string) uint64 {
	h := fnv.New64a()
	_, _ = io.WriteString(h, s)
	x := h.Sum64()
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	return x ^ x>>33
}

func unit(s string) float64 { return float64(hash(s)%1001) / 1000 }

func (e *endpoint) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	b, _ := io.ReadAll(q.Body)
	body := string(b)
	var req struct{ Model string }
	_ = json.Unmarshal(b, &req)
	e.mu.Lock()
	if req.Model != e.model {
		e.mu.Unlock()
		return
	}
	e.seen = append(e.seen, fmt.Sprintf("%s auth=%q goog=%q bank=%q images=%q type=%q %s", q.URL.Path, q.Header.Get("Authorization"), q.Header.Get("X-Goog-Api-Key"),
		q.Header.Get("X-Hindsight-Bank-Id"), q.Header.Get("TypeSafe-Danger-Zone-Images"), q.Header.Get("Content-Type"), body))
	try := e.tries[body]
	e.tries[body]++
	e.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if e.plugin {
		w.Header().Set("X-Hindsight-Decision-Model", "1")
	}
	switch {
	case try < e.fail:
		w.WriteHeader(e.status)
		_, _ = io.WriteString(w, `{"error":"занят"}`)
		return
	case e.limit > 0 && len(body) > e.limit:
		w.WriteHeader([]int{400, 422}[e.limit/100%2])
		_, _ = io.WriteString(w, []string{`{"error":{"type":"max_tokens_exceeded"}}`, `over the context limit`}[e.limit/100%2])
		return
	case e.broken != "":
		_, _ = io.WriteString(w, e.broken)
		return
	}
	_, _ = io.WriteString(w, answer(q.URL.Path, b))
}

func answer(path string, body []byte) string {
	var req struct {
		Questions json.RawMessage `json:"questions"`
	}
	_ = json.Unmarshal(body, &req)
	dump := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if strings.HasSuffix(path, "/v1/decisions") {
		var qs []struct {
			Name, Type, Instructions string
			Choices                  []struct{ Value string }
		}
		_ = json.Unmarshal(req.Questions, &qs)
		var l []any
		for _, q := range qs {
			a := map[string]any{"name": q.Name, "type": q.Type, "confidence": 0.5}
			switch q.Type {
			case "predicate":
				a["probability"] = unit(q.Instructions)
			case "choice":
				var ps []any
				best, top := "", -1.0
				for _, c := range q.Choices {
					p := unit(q.Instructions + c.Value)
					if p > top {
						best, top = c.Value, p
					}
					ps = append(ps, map[string]any{"value": c.Value, "probability": p})
				}
				a["choice"], a["probabilities"] = best, ps
			case "score":
				a["score"] = unit(q.Instructions+string(body[:min(len(body), 400)])) * 5
			}
			l = append(l, a)
		}
		return dump(map[string]any{"answers": l, "usage": map[string]any{"input_tokens": len(body)}})
	}
	var qs map[string]struct {
		Type         string
		Instructions json.RawMessage
		Criteria     json.RawMessage
	}
	_ = json.Unmarshal(req.Questions, &qs)
	answers := map[string]any{}
	for key, q := range qs {
		in := string(q.Instructions)
		a := map[string]any{}
		switch q.Type {
		case "noul":
			a["noul"] = unit(in)
		case "choice":
			var c map[string]any
			_ = json.Unmarshal(q.Criteria, &c)
			ps := map[string]any{}
			for k := range c {
				ps[k] = float64(int(unit(in+k)*20)) / 20
			}
			a["probabilities"], a["choice"] = ps, nil
		case "score":
			v := unit(in + string(body[max(0, len(body)-300):]))
			a["score"] = v * 5
			if hash(string(body))%2 == 0 {
				a["probabilities"] = map[string]any{"0": v, "1": 0.4, "2": 1 - v}
			}
		}
		answers[key] = a
	}
	usage := "input_tokens"
	if strings.HasSuffix(path, "/v1beta/decisions") {
		usage = "total_input_tokens"
	}
	s := map[string]any{"answers": answers, "usage": map[string]any{usage: len(body)}}
	if strings.Contains(path, "/@cf/") {
		return dump(map[string]any{"result": s, "success": true})
	}
	return dump(s)
}

type traced struct {
	mu    sync.Mutex
	calls []string
}

func (t *traced) RecordDecisionCall(_ context.Context, c llm.CallRecord, request any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	response, class := "null", any(nil)
	if c.Err != nil {
		class = pyerrors.Class(c.Err)
	} else {
		response = dumps(c.ResponseContent, true)
	}
	b, _ := json.Marshal([]any{c.Provider, c.Model, c.Scope, dumps(request, true), response, c.Usage.InputTokens, class})
	t.calls = append(t.calls, string(b))
}

var words = strings.Fields("Anna moved to Berlin in March and works on a payment service that uses Postgres 14 Привет мир 🔑 東京 \"quoted\" back\\slash naïve \u2028 the release slipped")

func text(r *rand.Rand, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = pick(r, words...)
	}
	return strings.Join(out, " ")
}

type result struct {
	Value any      `json:"value"`
	Error []string `json:"error"`
}

// Requests, traces, waits, errors and choices equal the original's.
func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	r := oracletest.Rand(t)
	e := &endpoint{}
	srv := httptest.NewServer(e)
	defer srv.Close()
	n, wrong := oracletest.Cases(t), 0
	outcomes := map[string]int{}
	for i := range n {
		provider := pick(r, "hindsight", "typesafe", "cloudflare", "openai", "gemini")
		c := &config.DecisionModel{Provider: provider, APIKey: "key", Model: fmt.Sprintf("%s-%d-", pick(r, "jev", "модель"), i), BaseURL: srv.URL + pick(r, "", "", "/x/"), Timeout: 20, MaxConcurrent: 4,
			Tokenizer: pick(r, "", "jev", "qwen3.5", "hs-decide-1-flash"), Vision: r.IntN(2) == 0}
		args := map[string]any{"provider": provider, "model": c.Model, "url": c.BaseURL, "vision": c.Vision}
		if c.Tokenizer != "" {
			args["tokenizer"] = c.Tokenizer
		}
		if r.IntN(3) != 0 {
			c.MaxRequestTokens = new(pick(r, 120, 300, 1000, 5000, 26000))
			args["max_tokens"] = *c.MaxRequestTokens
		}
		if r.IntN(3) == 0 {
			c.MaxQuestions = new(1 + r.IntN(8))
			args["max_questions"] = *c.MaxQuestions
		}
		retries := r.IntN(3)
		args["retries"] = retries
		script := endpoint{plugin: r.IntN(12) != 0}
		switch r.IntN(8) {
		case 0:
			script.fail, script.status = 1+r.IntN(3), pick(r, 400, 401, 403, 408, 429, 500, 503)
		case 1, 2:
			script.limit = pick(r, 400, 1500, 6000, 20100)
		case 3:
			script.broken = pick(r, `{"answers":{}}`, `{"answers":[],"usage":{"input_tokens":3}}`, `{"answers":[{"name":"rank","type":"refusal"}]}`,
				`{"prompt_feedback":{"block_reason":"SAFETY"}}`, `{"result":{"answers":{}}}`, `{"answers":{"sufficient":{"score":2.5},"impact":{"choice":"no"},"depth":{"score":"3"}}}`)
		}
		reset := func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.model, e.seen, e.tries, e.limit, e.fail, e.status, e.broken, e.plugin = c.Model, nil, map[string]int{}, script.limit, script.fail, script.status, script.broken, script.plugin
		}
		take := func() []string {
			e.mu.Lock()
			defer e.mu.Unlock()
			slices.Sort(e.seen)
			return e.seen
		}

		query := text(r, 1+r.IntN(12))
		if r.IntN(10) == 0 {
			query = text(r, 2500)
		}
		docs := make([]string, r.IntN(14))
		if r.IntN(12) == 0 {
			docs = make([]string, 260+r.IntN(300))
		}
		for i := range docs {
			docs[i] = pick(r, "", "", "[Date: May 3, 2026 (2026-05-03)] ", "[Date: June 1, 2026 (2026-06-01)] ") + text(r, 1+r.IntN(30))
			if r.IntN(30) == 0 {
				docs[i] += text(r, 3000)
			}
		}
		args["query"], args["docs"] = query, docs
		times := 1 + r.IntN(2)
		if script.fail > 0 {
			times = 1
		}
		args["times"] = times
		op := pick(r, "rank", "recall", "recall", "sufficient", "impact")
		args["op"] = op
		var run func(m *Model) (any, error)
		ctx := context.Background()
		switch op {
		case "rank":
			o := RankOptions{Prune: r.IntN(3) != 0, MinKeep: r.IntN(5)}
			args["prune"], args["min_keep"] = o.Prune, o.MinKeep
			if r.IntN(2) == 0 {
				o.Shortlist = 1 + r.IntN(25)
				args["shortlist"] = o.Shortlist
			}
			run = func(m *Model) (any, error) { return m.Rank(ctx, query, docs, o) }
		case "recall":
			o := RecallOptions{Prune: r.IntN(2) == 0, Dedup: r.IntN(2) == 0}
			args["prune"], args["dedup"] = o.Prune, o.Dedup
			if r.IntN(2) == 0 {
				o.SharedContext = text(r, pick(r, 5, 5, 5, 5000))
				args["shared"] = o.SharedContext
			}
			if r.IntN(2) == 0 {
				o.Kinds = make([]string, len(docs))
				for i := range docs {
					o.Kinds[i] = pick(r, "world", "observation")
				}
				args["kinds"] = o.Kinds
			}
			if r.IntN(2) == 0 {
				vectors := make([][]float32, len(docs))
				for i := range docs {
					if r.IntN(5) != 0 {
						vectors[i] = []float32{r.Float32(), r.Float32(), r.Float32() - 0.5}
					}
				}
				o.Vectors = func() [][]float32 { return vectors }
				args["vectors"] = vectors
			}
			run = func(m *Model) (any, error) {
				if len(docs) == 0 {
					return []float64{}, nil
				}
				return m.RankRecall(ctx, query, docs, o)
			}
		default:
			evidence := text(r, pick(r, 0, 20, 400, 8000))
			memory := text(r, 1+r.IntN(20))
			args["evidence"], args["memory"] = evidence, memory
			run = func(m *Model) (any, error) { return m.CouldChangePage(ctx, query, evidence, memory) }
			if op == "sufficient" {
				var pictures []Picture
				var sent []any
				for i := range r.IntN(4) {
					p := Picture{Label: fmt.Sprintf("image %d", i), MediaType: pick(r, "image/png", "image/jpeg", "image/webp"), Data: testImage(r)}
					pictures = append(pictures, p)
					sent = append(sent, map[string]any{"label": p.Label, "media_type": p.MediaType, "data": p.Data})
				}
				args["pictures"] = sent
				run = func(m *Model) (any, error) { return m.Sufficient(ctx, query, evidence, pictures) }
			}
		}

		reset()
		raw, err := pool.Call(ctx, "decision.run", args)
		if err != nil {
			t.Fatal(err)
		}
		var py struct {
			Results []result
			Sleeps  []float64
			Calls   []json.RawMessage
		}
		if err := json.Unmarshal(raw, &py); err != nil {
			t.Fatal(err)
		}
		pySeen := take()
		var pyCalls []string
		for _, c := range py.Calls {
			var v any
			_ = json.Unmarshal(c, &v)
			b, _ := json.Marshal(v)
			pyCalls = append(pyCalls, string(b))
		}
		slices.Sort(pyCalls)

		reset()
		m, err := New(&config.StaticConfig{TokenizerEncoding: "o200k_base"}, c)
		if err != nil {
			t.Fatal(err)
		}
		rec := &traced{}
		m.Recorder = rec
		var mu sync.Mutex
		sleeps := []float64{}
		m.retry.MaxRetries, m.retry.BudgetSeconds = retries, 1e9
		m.retry.Jitter = func() float64 { return 1 }
		m.retry.Sleep = func(_ context.Context, d time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			sleeps = append(sleeps, d.Round(time.Microsecond).Seconds())
			return nil
		}
		var results []result
		failed := false
		for range times {
			v, err := run(m)
			if err != nil {
				failed = true
				results = append(results, result{Error: []string{pyerrors.Class(err), pyerrors.Str(err)}})
				outcomes[pyerrors.Class(err)]++
				continue
			}
			outcomes[op]++
			b, _ := json.Marshal(v)
			var x any
			_ = json.Unmarshal(b, &x)
			results = append(results, result{Value: x})
		}
		slices.Sort(sleeps)
		slices.Sort(rec.calls)
		for i := range min(len(py.Results), len(results)) { // the text of a malformed answer's error is pydantic's
			p, g := py.Results[i].Error, results[i].Error
			if len(p) > 0 && len(g) > 0 && p[0] == "ValidationError" && g[0] == p[0] {
				g[1] = p[1]
			}
		}
		same := reflect.DeepEqual(py.Results, results)
		// A failure, also one that is asked again smaller, ends its parallel requests at any point.
		if goSeen := take(); !failed && (op != "rank" || script.limit == 0) {
			same = same && slices.Equal(pySeen, goSeen) && slices.Equal(py.Sleeps, sleeps) && slices.Equal(pyCalls, rec.calls)
		}
		if !same {
			for i := range min(len(pySeen), len(e.seen)) {
				if a, b := pySeen[i], e.seen[i]; a != b {
					at := 0
					for at < min(len(a), len(b)) && a[at] == b[at] {
						at++
					}
					t.Logf("request %d differs at %d of %d and %d:\n%q\n%q", i, at, len(a), len(b), a[max(0, at-80):min(len(a), at+80)], b[max(0, at-80):min(len(b), at+80)])
					break
				}
			}
			cut := func(v any) string { s := fmt.Sprintf("%+v", v); return s[:min(len(s), 500)] }
			t.Errorf("case %d %s %s config %+v tokens %v script %+v\npython %s\ngo     %s\nsleeps %v %v\nrequests %d %d\n%s\n%s\ncalls\n%s\n%s", i, provider, op, c, args["max_tokens"], cut(&script),
				cut(py.Results), cut(results), py.Sleeps, sleeps, len(pySeen), len(e.seen), cut(pySeen), cut(e.seen), cut(pyCalls), cut(rec.calls))
			if wrong++; wrong > 3 {
				t.FailNow()
			}
		}
	}
	t.Logf("%d cases, %d mismatches, outcomes %v", n, wrong, outcomes)
}
