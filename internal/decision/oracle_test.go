//go:build oracle

package decision

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/decision/decisiontest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

func pick[T any](r *rand.Rand, l ...T) T { return l[r.IntN(len(l))] }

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

// subset reports whether every request of a, counting repeats, is one of b; both are sorted.
func subset(a, b []string) bool {
	for _, s := range a {
		i, ok := slices.BinarySearch(b, s)
		if !ok {
			return false
		}
		b = b[i+1:]
	}
	return true
}

type result struct {
	Value any      `json:"value"`
	Error []string `json:"error"`
}

// Requests, traces, waits, errors and choices equal the original's.
func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	r := oracletest.Rand(t)
	e := &decisiontest.Endpoint{}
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
		script := decisiontest.Script{Plain: r.IntN(12) == 0}
		switch r.IntN(8) {
		case 0:
			script.Fail, script.Status = 1+r.IntN(3), pick(r, 400, 401, 403, 408, 429, 500, 503)
		case 1, 2:
			script.Limit = pick(r, 400, 1500, 6000, 20100)
		case 3:
			script.Broken = pick(r, `{"answers":{}}`, `{"answers":[],"usage":{"input_tokens":3}}`, `{"answers":[{"name":"rank","type":"refusal"}]}`,
				`{"prompt_feedback":{"block_reason":"SAFETY"}}`, `{"result":{"answers":{}}}`, `{"answers":{"sufficient":{"score":2.5},"impact":{"choice":"no"},"depth":{"score":"3"}}}`)
		}
		query := decisiontest.Text(r, 1+r.IntN(12))
		if r.IntN(10) == 0 {
			query = decisiontest.Text(r, 2500)
		}
		docs := make([]string, r.IntN(14))
		if r.IntN(12) == 0 {
			docs = make([]string, 260+r.IntN(300))
		}
		for i := range docs {
			docs[i] = pick(r, "", "", "[Date: May 3, 2026 (2026-05-03)] ", "[Date: June 1, 2026 (2026-06-01)] ") + decisiontest.Text(r, 1+r.IntN(30))
			if r.IntN(30) == 0 {
				docs[i] += decisiontest.Text(r, 3000)
			}
		}
		args["query"], args["docs"] = query, docs
		times := 1 + r.IntN(2)
		if script.Fail > 0 {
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
				o.SharedContext = decisiontest.Text(r, pick(r, 5, 5, 5, 5000))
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
			evidence := decisiontest.Text(r, pick(r, 0, 20, 400, 8000))
			memory := decisiontest.Text(r, 1+r.IntN(20))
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

		e.Start(c.Model, script)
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
		pySeen := e.Seen()
		var pyCalls []string
		for _, c := range py.Calls {
			var v any
			_ = json.Unmarshal(c, &v)
			b, _ := json.Marshal(v)
			pyCalls = append(pyCalls, string(b))
		}
		slices.Sort(pyCalls)

		e.Start(c.Model, script)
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
		goSeen := e.Seen()
		// A request that fails, or is asked again smaller, ends its parallel ones here, which Python lets run (DV-DM3).
		if failed || op == "rank" && script.Limit > 0 {
			// Which requests an outage's cooldown still lets out is a matter of timing.
			same = same && (script.Fail > 0 || subset(goSeen, pySeen))
		} else {
			same = same && slices.Equal(pySeen, goSeen) && slices.Equal(py.Sleeps, sleeps) && slices.Equal(pyCalls, rec.calls)
		}
		if !same {
			for i := range min(len(pySeen), len(goSeen)) {
				if a, b := pySeen[i], goSeen[i]; a != b {
					at := 0
					for at < min(len(a), len(b)) && a[at] == b[at] {
						at++
					}
					t.Logf("request %d differs at %d of %d and %d:\n%q\n%q", i, at, len(a), len(b), a[max(0, at-80):min(len(a), at+80)], b[max(0, at-80):min(len(b), at+80)])
					break
				}
			}
			cut := func(v any) string { s := fmt.Sprintf("%+v", v); return s[:min(len(s), 500)] }
			t.Errorf("case %d %s %s config %+v tokens %v script %+v\npython %s\ngo     %s\nsleeps %v %v\nrequests %d %d\n%s\n%s\ncalls\n%s\n%s", i, provider, op, c, args["max_tokens"], cut(script),
				cut(py.Results), cut(results), py.Sleeps, sleeps, len(pySeen), len(goSeen), cut(pySeen), cut(goSeen), cut(pyCalls), cut(rec.calls))
			if wrong++; wrong > 3 {
				t.FailNow()
			}
		}
	}
	t.Logf("%d cases, %d mismatches, outcomes %v", n, wrong, outcomes)
}
