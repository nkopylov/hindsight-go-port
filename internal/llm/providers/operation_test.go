package providers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	consolidationrt "github.com/nkopylov/hindsight-go-port/internal/consolidation/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	retainrt "github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

type modelLog struct {
	mu     sync.Mutex
	models []string
}

func (m *modelLog) last(t *testing.T) string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.models) == 0 {
		t.Fatal("upstream saw no request")
	}
	return m.models[len(m.models)-1]
}

func upstream(t *testing.T) (*httptest.Server, *modelLog) {
	log := &modelLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		log.mu.Lock()
		log.models = append(log.models, body.Model)
		log.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1,"model":"` + body.Model +
			`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, log
}

// TestOperationModelsReachUpstream: with HINDSIGHT_API_{RETAIN,REFLECT,CONSOLIDATION,MENTAL_MODEL_REFRESH}_LLM_MODEL
// set, each operation's LLM sends its own model to the upstream (D-5).
func TestOperationModelsReachUpstream(t *testing.T) {
	srv, log := upstream(t)
	c, err := config.Load([]string{
		"HINDSIGHT_API_LLM_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_LLM_BASE_URL=" + srv.URL + "/v1",
		"HINDSIGHT_API_LLM_MODEL=global-model", "HINDSIGHT_API_RETAIN_LLM_MODEL=retain-model",
		"HINDSIGHT_API_REFLECT_LLM_MODEL=reflect-model", "HINDSIGHT_API_CONSOLIDATION_LLM_MODEL=consolidation-model",
		"HINDSIGHT_API_MENTAL_MODEL_REFRESH_LLM_MODEL=refresh-model",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=k",
		"HINDSIGHT_API_RERANKER_PROVIDER=rrf",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.Real{}
	e := &engine.Engine{Config: c, Clock: clk}
	off := c.Static
	off.LLMTraceEnabled = false
	rec := llmtrace.NewRecorder(&off, nil, fq.Names{}, clk)
	req := llm.Request{Messages: []llm.Message{{Role: "user", Content: "hi"}}}
	ctx := context.Background()

	retainImpl, _, retainModel, err := retainrt.LLMImpl(e, clk, rec)
	if err != nil {
		t.Fatal(err)
	}
	refl, err := reflect.NewLLM(c, clk, rec)
	if err != nil {
		t.Fatal(err)
	}
	cons, err := consolidationrt.LLM(e, clk, rec)
	if err != nil {
		t.Fatal(err)
	}
	refreshImpl, _, refreshModel, err := providers.New(providers.ForOperation(c, providers.MentalModelRefresh), nil, clk, rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		op, want, model string
		call            func() error
	}{
		{"retain", "retain-model", retainModel, func() error { _, err := retainImpl.Call(ctx, llm.CallParams{Messages: req.Messages}); return err }},
		{"reflect", "reflect-model", refl.Model, func() error { _, err := refl.Call(ctx, req); return err }},
		{"consolidation", "consolidation-model", cons.Model, func() error { _, err := cons.Call(ctx, req); return err }},
		{"mental_model_refresh", "refresh-model", refreshModel, func() error {
			_, err := refreshImpl.Call(ctx, llm.CallParams{Messages: req.Messages})
			return err
		}},
	} {
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", tc.op, err)
		}
		if got := log.last(t); got != tc.want || tc.model != tc.want {
			t.Errorf("%s: upstream saw model %q, provider reports %q; want %q", tc.op, got, tc.model, tc.want)
		}
	}
}
