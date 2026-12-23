//go:build oracle

package reranker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type outcome struct {
	None   bool      `json:"none"`
	Scores []float64 `json:"scores"`
	Error  []string  `json:"error"`
	Sleeps []float64 `json:"sleeps"`
}

type reply struct {
	status  int
	body    string
	ctype   string
	hangUp  bool
	backoff string // Retry-After
}

func pick[T any](r *rand.Rand, l ...T) T { return l[r.IntN(len(l))] }

func genReply(r *rand.Rand, docs int) reply {
	switch r.IntN(6) {
	case 0, 1:
		return reply{status: pick(r, 400, 401, 404, 408, 425, 429, 500, 502, 503), body: pick(r, `{"detail": "ошибка"}`, "busy", "", strings.Repeat("ж", 900)),
			ctype: "application/json", backoff: pick(r, "", "", "2", "0.5", "x")}
	case 2:
		return reply{hangUp: true}
	case 3:
		return reply{status: 200, ctype: "application/json", body: pick(r, `{}`, `[]`, `5`, `{"results": []}`, `{"results": 5}`, `{"results": [{}]}`,
			`{"results": [{"index": 0}]}`, `{"results": null}`)}
	}
	var out []string
	for _, i := range r.Perm(docs) {
		if r.IntN(5) != 0 {
			b, _ := json.Marshal(r.Float64()*2 - 0.5)
			out = append(out, fmt.Sprintf(`{"index": %d, "relevance_score": %s}`, i, b))
		}
	}
	return reply{status: 200, ctype: pick(r, "application/json", "application/json", "application/json", "text/plain"), body: `{"results": [` + strings.Join(out, ", ") + "]}"}
}

// Requests, scores, waits and errors equal the original's with and without pictures.
func TestOracleRerank(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Procs: 3})
	r := oracletest.Rand(t)
	var mu sync.Mutex
	var script []reply
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		mu.Lock()
		p := script[min(len(seen), len(script)-1)]
		seen = append(seen, fmt.Sprintf("%s auth=%q bank=%q type=%q %s", q.URL.Path, q.Header.Get("Authorization"), q.Header.Get("X-Hindsight-Bank-Id"), q.Header.Get("Content-Type"), b))
		mu.Unlock()
		if p.hangUp {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		w.Header().Set("Content-Type", p.ctype)
		if p.backoff != "" {
			w.Header().Set("Retry-After", p.backoff)
		}
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, p.body)
	}))
	defer srv.Close()
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
	failed, wrong := 0, 0
	n := max(oracletest.N(), 1)
	for i := range n {
		env := map[string]string{"HINDSIGHT_API_LLM_API_KEY": "k", "HINDSIGHT_API_KB_RERANKER_URL": srv.URL + pick(r, "", "/v1/rerank", "/v2/"),
			"HINDSIGHT_API_KB_RERANKER_MODEL": pick(r, "m", "модель")}
		for name, values := range map[string][]string{"KB_RERANKER_API_KEY": {"key"}, "RERANKER_MAX_RETRIES": {"0", "1", "5"}, "RERANKER_INITIAL_BACKOFF": {"0.1", "3"},
			"RERANKER_MAX_BACKOFF": {"1", "8"}, "RERANKER_RETRY_BUDGET": {"1", "30"}, "RERANKER_SEND_BANK_AS_HEADER": {"true"}} {
			if r.IntN(3) == 0 {
				env["HINDSIGHT_API_"+name] = pick(r, values...)
			}
		}
		text := func() string { return pick(r, "", "red car", "Ключи 🔑", "a \"b\"\n<c> \u2028") }
		query := Item{Text: text()}
		if r.IntN(3) == 0 {
			query.JPEG = []byte{0xff, 0xd8, byte(r.UintN(256))}
		}
		docs := make([]Item, 1+r.IntN(6))
		for i := range docs {
			docs[i].Text = text()
			if r.IntN(3) == 0 {
				docs[i].JPEG = []byte{0xff, 0xd8, byte(r.UintN(256)), 1}
			}
		}
		pyItem := func(it Item, keepEmpty bool) any {
			if it.JPEG == nil {
				return it.Text
			}
			m := map[string]any{"type": "image", "b64": it.JPEG}
			if it.Text != "" || keepEmpty {
				m["text"] = it.Text
			}
			return m
		}
		pyDocs := make([]any, len(docs))
		for i, d := range docs {
			pyDocs[i] = pyItem(d, true)
		}
		script = script[:0]
		for range 1 + r.IntN(4) {
			script = append(script, genReply(r, len(docs)))
		}
		raw, err := pool.Call(context.Background(), "knowledge.rerank", map[string]any{"env": env, "query": pyItem(query, false), "docs": pyDocs})
		if err != nil {
			t.Fatal(err)
		}
		var py, g outcome
		if err := json.Unmarshal(raw, &py); err != nil {
			t.Fatal(err)
		}
		pySeen := take()

		var settings []string
		for k, v := range env {
			settings = append(settings, strings.TrimPrefix(k, "HINDSIGHT_API_")+"="+v)
		}
		rr := open(t, settings...)
		rr.retry.Jitter = func() float64 { return 1 }
		rr.retry.Now = func() time.Time { return time.Time{} }
		rr.retry.Sleep = func(_ context.Context, d time.Duration) error {
			g.Sleeps = append(g.Sleeps, d.Round(time.Microsecond).Seconds())
			return nil
		}
		scores, err := rr.Scores(context.Background(), query, docs)
		if g.Scores = scores; err != nil {
			failed++
			class := pyerrors.Class(err)
			if _, ok := err.(*UnavailableError); ok {
				class = "KnowledgeBankError"
			}
			g.Scores, g.Error = nil, []string{class, pyerrors.Str(err)}
		}
		if len(py.Sleeps) == 0 {
			py.Sleeps = nil
		}
		if goSeen := take(); !reflect.DeepEqual(py, g) || !reflect.DeepEqual(pySeen, goSeen) {
			t.Errorf("case %d env %v script %+v\npython %+v\ngo     %+v\npython %q\ngo     %q", i, env, script, py, g, pySeen, goSeen)
			if wrong++; wrong > 5 {
				t.FailNow()
			}
		}
	}
	t.Logf("%d cases, %d failed, %d mismatches", n, failed, wrong)
}
