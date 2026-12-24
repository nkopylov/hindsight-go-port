package xaioauth

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

const okBody = `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`

// newLLM talks to h; connections counts the connections it opened.
func newLLM(t *testing.T, timeout float64, h http.HandlerFunc, env ...string) (l *LLM, connections *atomic.Int32) {
	t.Helper()
	store := filepath.Join(t.TempDir(), "xai.json")
	if err := os.WriteFile(store, []byte(`{"tokens":{"access_token":"t","refresh_token":"r"},"expires_at":9999999999}`), 0o600); err != nil {
		t.Fatal(err)
	}
	connections = &atomic.Int32{}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_PROVIDER=xai-oauth", "HINDSIGHT_API_XAI_OAUTH_BASE_URL=" + srv.URL,
		"HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH=" + store}, env...))
	if err != nil {
		t.Fatal(err)
	}
	if l, err = New(&cfg.Static, timeout, clock.Real{}); err != nil {
		t.Fatal(err)
	}
	l.Sleep = func(context.Context, time.Duration) error { return nil }
	return l, connections
}

func ask(l *LLM, retries int) error {
	_, err := l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, MaxRetries: retries})
	return err
}

func TestOnlyAServerErrorRenewsTheConnection(t *testing.T) {
	for status, want := range map[int]int32{502: 2, 429: 1} {
		first := true
		l, connections := newLLM(t, 10, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if first {
				first = false
				w.WriteHeader(status)
				return
			}
			_, _ = io.WriteString(w, okBody)
		})
		if err := ask(l, 1); err != nil {
			t.Errorf("%d: %v", status, err)
		}
		if n := connections.Load(); n != want {
			t.Errorf("after %d: %d connections, want %d", status, n, want)
		}
	}
}

func TestTricklingAnswerEndsAtTheDeadline(t *testing.T) {
	l, _ := newLLM(t, 0.5, func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			_, _ = io.WriteString(w, " ")
			_ = http.NewResponseController(w).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	done := make(chan error, 1)
	go func() { done <- ask(l, 0) }()
	select {
	case err := <-done:
		if llm.PyClassOf(err) != "TimeoutError" {
			t.Errorf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no deadline")
	}
}

func TestDebugHeaders(t *testing.T) {
	log := slog.Default()
	defer slog.SetDefault(log)
	for _, on := range []bool{false, true} {
		var logged bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
		env := []string{}
		if on {
			env = append(env, "HINDSIGHT_API_XAI_OAUTH_DEBUG_HEADERS=TRUE")
		}
		l, _ := newLLM(t, 10, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cf-Ray", "ray-1")
			w.Header().Set("Set-Cookie", "secret=1")
			w.WriteHeader(503)
		}, env...)
		_ = ask(l, 0)
		if got := logged.String(); strings.Contains(got, "ray-1") != on || strings.Contains(got, "secret") {
			t.Errorf("debug headers %v: %s", on, got)
		}
	}
}

func TestDevicePollKeepsTheIntervalRules(t *testing.T) {
	answers := []string{"authorization_pending", "slow_down", "authorization_pending", "slow_down", ""}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		code := answers[0]
		answers = answers[1:]
		if code == "" {
			_, _ = io.WriteString(w, `{"access_token":"a","refresh_token":"r"}`)
			return
		}
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":"`+code+`"}`)
	}))
	defer srv.Close()
	var waits []time.Duration
	device := llm.Object("device_code", "d", "expires_in", int64(600), "interval", int64(2))
	if _, err := pollDeviceToken(t.Context(), srv.Client(), srv.URL, "c", device, time.Second, func(_ context.Context, d time.Duration) error {
		waits = append(waits, d/time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(waits, []time.Duration{2, 7, 7, 12}) {
		t.Errorf("waits %v", waits)
	}
}
