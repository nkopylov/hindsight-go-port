package metrics

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const scope = `otel_scope_name="hindsight_api.metrics",otel_scope_schema_url="",otel_scope_version=""`

func TestHTTPRequestsAreExposed(t *testing.T) {
	r := New()
	end := r.Begin("GET", "/v1/default/banks/{bank_id}")
	end(context.Background(), 404)
	r.Begin("POST", "unmatched")(context.Background(), 500)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if ct := w.Header().Get("Content-Type"); ct != ContentType {
		t.Fatalf("content type %q", ct)
	}
	body := w.Body.String()
	for _, want := range []string{
		`hindsight_http_requests_total{endpoint="/v1/default/banks/{bank_id}",method="GET",` + scope + `,status_class="4xx",status_code="404"} 1`,
		`hindsight_http_requests_total{endpoint="unmatched",method="POST",` + scope + `,status_class="5xx",status_code="500"} 1`,
		`hindsight_http_duration_seconds_bucket{endpoint="/v1/default/banks/{bank_id}",method="GET",` + scope + `,status_class="4xx",status_code="404",le="0.005"}`,
		`hindsight_http_requests_in_progress_requests{endpoint="/v1/default/banks/{bank_id}",method="GET",` + scope + `} 0`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in\n%s", want, body)
		}
	}
}

func TestInProgress(t *testing.T) {
	r := New()
	end := r.Begin("GET", "/health")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `hindsight_http_requests_in_progress_requests{endpoint="/health",method="GET",`+scope+`} 1`) {
		t.Fatalf("in-progress gauge not raised:\n%s", w.Body.String())
	}
	end(context.Background(), 200)
}

func TestNilRegistryRecordsNothing(t *testing.T) {
	SetDefault(nil)
	var r *Registry
	ctx, done := WithRetain(context.Background())
	r.RecordOperation(ctx, Operation{})
	r.RecordLLMCall(ctx, LLMCall{})
	r.RecordRetainDocument(ctx, "b", 1)
	r.RecordRecallPhase(ctx, "p", time.Second, false)
	r.RecordConsolidationBatchFailure(ctx, "retry", "Exception")
	r.BeginAcquire()
	r.EndAcquire(ctx, time.Second, true)
	AddRetainPhase(ctx, "embed", time.Second)
	done(ctx)
}

func TestWorkerLabel(t *testing.T) {
	r := NewWith(Options{Service: ServiceAPI, WorkerLabel: true})
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	for l := range strings.Lines(string(text)) {
		if !strings.HasPrefix(l, "#") && !strings.Contains(l, `api_worker="0"`) {
			t.Errorf("no api_worker in %s", l)
		}
	}
}

func TestRecallPhaseSampling(t *testing.T) {
	r := NewWith(Options{PhaseSampleEvery: 4})
	for range 4000 {
		r.RecordRecallPhase(t.Context(), "p", time.Millisecond, false)
	}
	r.RecordRecallPhase(t.Context(), "d", time.Millisecond, true)
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(text), `phase="d"`) {
		t.Error("a diagnostic phase was recorded with diagnostic phases off")
	}
	var n float64
	for l := range strings.Lines(string(text)) {
		if v, ok := strings.CutPrefix(l, `hindsight_recall_phase_duration_seconds_count{diagnostic="false",`+scope+`,phase="p"} `); ok {
			if n, err = strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n < 800 || n > 1200 {
		t.Errorf("%v of 4000 recorded, want about 1000", n)
	}
}

func TestAcquireAndRetainPhases(t *testing.T) {
	r := New()
	SetDefault(r)
	defer SetDefault(nil)
	r.SetPool(func() PoolStat { return PoolStat{} })
	ctx, done := WithRetain(t.Context())
	r.BeginAcquire()
	if text, _ := r.Render(); !strings.Contains(string(text), "hindsight_db_pool_waiting{"+scope+"} 1\n") {
		t.Error("the waiting caller is not counted")
	}
	r.EndAcquire(ctx, 2*time.Second, true)
	r.BeginAcquire()
	r.EndAcquire(ctx, time.Second, false)
	AddRetainPhase(ctx, "pg.acquire", time.Second)
	done(ctx)
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"hindsight_db_pool_waiting{" + scope + "} 0\n",
		"hindsight_db_pool_acquire_wait_seconds_count{" + scope + "} 1\n",
		`hindsight_retain_phase_calls_total{` + scope + `,phase="pg.acquire",store="PostgresMemories"} 2`,
		`hindsight_retain_phase_duration_seconds_sum{` + scope + `,phase="pg.acquire",store="PostgresMemories"} 3`,
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("missing %s", want)
		}
	}
}

// BenchmarkRecall is what one recall request adds: the HTTP series, one operation, 25 phases and 4 acquires.
func BenchmarkRecall(b *testing.B) {
	r := New()
	ctx := context.Background()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			end := r.Begin("POST", "/v1/default/banks/{bank_id}/memories/recall")
			for range 25 {
				r.RecordRecallPhase(ctx, "parallel_retrieval", time.Millisecond, false)
			}
			for range 4 {
				r.BeginAcquire()
				r.EndAcquire(ctx, time.Microsecond, true)
			}
			r.RecordOperation(ctx, Operation{Name: "recall", Source: "api", BankID: "b", Budget: "mid", MaxTokens: 4096, Outcome: Success})
			end(context.Background(), 200)
		}
	})
}

func BenchmarkLLMCall(b *testing.B) {
	r := New()
	b.ReportAllocs()
	for b.Loop() {
		r.RecordLLMCall(context.Background(), LLMCall{Provider: "openai", Model: "m", Scope: "memory", Duration: time.Second,
			InputTokens: 1000, OutputTokens: 100, Success: true})
	}
}
