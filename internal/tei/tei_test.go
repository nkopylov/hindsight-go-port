package tei

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func noSleep(context.Context, time.Duration) error { return nil }

// Ported from test_tei_embeddings.py test_truncated_body_retries_then_succeeds: a body cut short
// is an interruption (ClientPayloadError), retried.
func TestTruncatedBodyRetries(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(200)
			_, _ = io.WriteString(w, "[0.1]")
			w.(http.Flusher).Flush()
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		_, _ = io.WriteString(w, "[[0.1, 0.2]]")
	}))
	defer srv.Close()
	c := New(srv.URL, 5*time.Second)
	c.Sleep = noSleep
	got, err := c.Do(context.Background(), http.MethodPost, "/embed", []byte(`{"inputs": ["text"]}`), nil)
	if err != nil || string(got) != "[[0.1, 0.2]]" || attempts.Load() != 2 {
		t.Fatalf("got %q, %v after %d attempts", got, err, attempts.Load())
	}
}

type failingTransport struct {
	errno syscall.Errno
	calls atomic.Int32
	next  http.RoundTripper
}

func (f *failingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.calls.Add(1) == 1 {
		return nil, &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", f.errno)}
	}
	return f.next.RoundTrip(r)
}

// The reranker retries a socket error (ClientOSError) only for the errnos of tei_retry; the
// embeddings client retries every aiohttp connection error, as RemoteTEIEmbeddings does.
func TestOSErrorRetries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "[]")
	}))
	defer srv.Close()
	for _, c := range []struct {
		errno     syscall.Errno
		strict    bool
		wantCalls int32
		wantErr   bool
	}{
		{syscall.EBADF, true, 2, false},
		{syscall.EACCES, true, 1, true},
		{syscall.EACCES, false, 2, false},
	} {
		cl := New(srv.URL, 5*time.Second)
		ft := &failingTransport{errno: c.errno, next: cl.HTTP.Transport}
		cl.HTTP.Transport, cl.StrictOSErrors, cl.Sleep = ft, c.strict, noSleep
		_, err := cl.Do(context.Background(), http.MethodPost, "/rerank", []byte("{}"), nil)
		if (err != nil) != c.wantErr || ft.calls.Load() != c.wantCalls {
			t.Errorf("%v strict=%v: err %v after %d calls", c.errno, c.strict, err, ft.calls.Load())
		}
		if err != nil && !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("error %q does not carry the OS reason", err)
		}
	}
}

// aiohttp sends an idempotent request again, once, when the connection breaks before an answer.
func TestGetResentOnceOnDisconnect(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) <= 2 {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
			return
		}
		_, _ = io.WriteString(w, `{"model_id": "m"}`)
	}))
	defer srv.Close()
	c := New(srv.URL, 5*time.Second)
	c.MaxRetries = 0
	_, err := c.Do(context.Background(), http.MethodGet, "/info", nil, nil)
	if err == nil || attempts.Load() != 2 {
		t.Fatalf("err %v after %d attempts, want a failure after 2", err, attempts.Load())
	}
	if !IsTransient(err) {
		t.Errorf("%v is not transient", err)
	}
}

func TestStatusErrorsKeepTheBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error": "invalid input"}`)
	}))
	defer srv.Close()
	c := New(srv.URL, 5*time.Second)
	_, err := c.Do(context.Background(), http.MethodPost, "/embed", []byte("{}"), nil)
	var sc interface{ StatusCode() int }
	if err == nil || !errors.As(err, &sc) || sc.StatusCode() != 400 || !strings.Contains(err.Error(), "invalid input") || IsTransient(err) {
		t.Fatalf("err %v", err)
	}
}
