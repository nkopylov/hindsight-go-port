package codex

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func call(t *testing.T, timeout float64, h http.HandlerFunc) (any, error) {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"t"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	l, err := New(Options{Model: "m", BaseURL: srv.URL, Home: home, Timeout: timeout}, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}})
	return res.Content, err
}

const chunk = "event: response.output_text.delta\ndata: {\"delta\": \""

func endless(delay time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := io.WriteString(w, chunk+strings.Repeat("x", 4000)+"\"}\n\n"); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			time.Sleep(delay)
		}
	}
}

func TestDeadlineBoundsAFlowingStream(t *testing.T) {
	start := time.Now() //nolint:forbidigo // wall time is what is tested
	_, err := call(t, 1, endless(100*time.Millisecond))
	var te *llm.TransportError
	if !errors.As(err, &te) || te.Class != "CodexRunawayStreamError" || !strings.Contains(err.Error(), "1s deadline") {
		t.Errorf("got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second { //nolint:forbidigo // see above
		t.Errorf("took %v", d)
	}
}

func TestOversizedReplyIsAbandoned(t *testing.T) {
	_, err := call(t, 60, endless(0))
	if llm.PyClassOf(err) != "CodexRunawayStreamError" || !strings.Contains(err.Error(), "exceeded 1000000 characters") {
		t.Errorf("got %v", err)
	}
}

func TestLongReplyInLargeEnvelopes(t *testing.T) {
	const n = 15_000
	event := "event: response.output_text.delta\ndata: {\"pad\": \"" + strings.Repeat("z", 300) + "\", \"delta\": \"ab\"}\n\n"
	got, err := call(t, 60, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat(event, n)+"data: [DONE]\n\n")
	})
	if err != nil || got != strings.Repeat("ab", n) {
		t.Errorf("%d characters, %v", len(got.(string)), err)
	}
}

func TestLinesSplitAcrossReads(t *testing.T) {
	want := "café " + strings.Repeat("x", 200_000)
	body := chunk + want + "\"}\r\n\r\ndata: [DONE]"
	for name, r := range map[string]io.Reader{"one byte": iotest.OneByteReader(strings.NewReader(chunk + "café\"}\n\n")), "halves": iotest.HalfReader(strings.NewReader(body))} {
		got, err := readStream(r)
		if err != nil || !strings.HasPrefix(want, got.text) || got.text == "" {
			t.Errorf("%s: %d characters, %v", name, len(got.text), err)
		}
	}
}
