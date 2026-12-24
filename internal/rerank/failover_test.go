package rerank

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

func chain(t *testing.T, environ ...string) *CrossEncoder {
	t.Helper()
	cfg, err := config.Parse(environ)
	if err != nil {
		t.Fatal(err)
	}
	ce, err := FromConfig(&cfg.Static, true)
	if err != nil {
		t.Fatal(err)
	}
	return ce
}

func TestFailoverConcurrentCallsNameTheirOwnMember(t *testing.T) {
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1)%2 == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"results": [{"index": 0, "relevance_score": 0.9}]}`))
	}))
	defer srv.Close()
	ce := chain(t, "HINDSIGHT_API_RERANKER_PROVIDER=siliconflow", "HINDSIGHT_API_RERANKER_SILICONFLOW_API_KEY=k",
		"HINDSIGHT_API_RERANKER_SILICONFLOW_BASE_URL="+srv.URL, "HINDSIGHT_API_RERANKER_1_PROVIDER=rrf")
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			r, err := ce.Rerank(context.Background(), "q", candidates(1), Options{})
			if err != nil {
				t.Error(err)
				return
			}
			want := map[string]float64{"siliconflow": 0.9, "rrf": 0.5}[r.Provider]
			if r.Results[0].CrossEncoderScore != want {
				t.Errorf("%s scored %v", r.Provider, r.Results[0].CrossEncoderScore)
			}
		})
	}
	wg.Wait()
}

func TestCancelledRerankNeitherRetriesNorFailsOver(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ce := chain(t, "HINDSIGHT_API_RERANKER_PROVIDER=cohere", "HINDSIGHT_API_RERANKER_COHERE_API_KEY=k",
		"HINDSIGHT_API_RERANKER_COHERE_BASE_URL="+srv.URL, "HINDSIGHT_API_RERANKER_1_PROVIDER=rrf")
	if _, err := ce.Rerank(ctx, "q", candidates(2), Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if calls.Load() != 1 || !ce.Model.(*Failover).until[0].IsZero() {
		t.Errorf("%d calls, cooldown %v", calls.Load(), ce.Model.(*Failover).until[0])
	}
}

func TestCohereCapsRequestsInFlight(t *testing.T) {
	var now, peak atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); c > p && !peak.CompareAndSwap(p, c); p = peak.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write([]byte(`{"results": []}`))
	}))
	defer srv.Close()
	ce := chain(t, "HINDSIGHT_API_RERANKER_PROVIDER=cohere", "HINDSIGHT_API_RERANKER_COHERE_API_KEY=k",
		"HINDSIGHT_API_RERANKER_COHERE_BASE_URL="+srv.URL, "HINDSIGHT_API_RERANKER_COHERE_MAX_CONCURRENT=3")
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if _, err := ce.Rerank(context.Background(), "q", candidates(1), Options{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if p := peak.Load(); p != 3 {
		t.Errorf("%d requests in flight, want 3", p)
	}
}
