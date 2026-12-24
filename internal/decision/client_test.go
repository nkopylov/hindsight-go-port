package decision

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

func client(t *testing.T, c config.DecisionModel, h http.HandlerFunc) *Model {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c.BaseURL, c.Timeout = srv.URL, 20
	if c.Provider == "" {
		c.Provider, c.Model, c.APIKey = "typesafe", "jev", "key"
	}
	if c.MaxConcurrent == 0 {
		c.MaxConcurrent = 16
	}
	m, err := New(&config.StaticConfig{TokenizerEncoding: "o200k_base", LLMSendBankAsUser: true}, &c)
	if err != nil {
		t.Fatal(err)
	}
	m.retry.Sleep = func(context.Context, time.Duration) error { return nil }
	return m
}

func nouls(n int) []Question {
	out := make([]Question, n)
	for i := range out {
		out[i] = Question{Key: "m" + strconv.Itoa(i), Type: Noul, Instructions: "?"}
	}
	return out
}

// The request that found the endpoint down names the failure, not one refused because of it.
func TestOutageIsReportedByTheRequestThatFailed(t *testing.T) {
	for range 200 {
		m := client(t, config.DecisionModel{MaxQuestions: new(1)}, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
		m.retry.MaxRetries = 1
		_, err := m.AskAll(context.Background(), "s", "state", nouls(12))
		var se *remote.StatusError
		if !errors.As(err, &se) {
			t.Fatalf("got %v", err)
		}
	}
}

func TestEndpointDownIsNotAskedDuringTheCooldown(t *testing.T) {
	for _, status := range []int{503, 429, 400} {
		var asked atomic.Int32
		m := client(t, config.DecisionModel{}, func(w http.ResponseWriter, _ *http.Request) { asked.Add(1); w.WriteHeader(status) })
		m.retry.MaxRetries = 1
		for range 2 {
			_, _ = m.Ask(context.Background(), "s", "state", nouls(1))
		}
		_, err := m.Ask(context.Background(), "s", "state", nouls(1))
		var down *UnavailableError
		want := map[int]int32{503: 2, 429: 6, 400: 3}[status]
		if errors.As(err, &down) != (status == 503) || asked.Load() != want {
			t.Errorf("%d: %d requests, %v", status, asked.Load(), err)
		}
	}
}

func TestRequestCarriesTheBankAndIsBoundedByTheSlots(t *testing.T) {
	var mu sync.Mutex
	open, most := 0, 0
	m := client(t, config.DecisionModel{MaxQuestions: new(1), MaxConcurrent: 2}, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		open++
		most = max(most, open)
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		open--
		mu.Unlock()
		if got := r.Header.Get("X-Hindsight-Bank-Id"); got != "b1" {
			t.Errorf("bank %q", got)
		}
		_, _ = io.WriteString(w, `{"answers":{}}`)
	})
	bank := "b1"
	ctx := llm.WithTraceContext(context.Background(), &llm.TraceContext{BankID: &bank})
	if _, err := m.AskAll(ctx, "s", "state", nouls(8)); err != nil || most != 2 {
		t.Errorf("%d at once, %v", most, err)
	}
}

func TestPlainVLLMIsRefused(t *testing.T) {
	m := client(t, config.DecisionModel{Provider: "hindsight", Model: "m"}, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"answers":{}}`) })
	_, err := m.Ask(context.Background(), "s", "state", nouls(1))
	if err == nil || !strings.Contains(err.Error(), "is not served by hs-decide-1-flash's plugin") {
		t.Errorf("got %v", err)
	}
}
