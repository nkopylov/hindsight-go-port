package cohere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func TestOutageIsTransientRemoteError(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
	}
	hijack := func(reply string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_, _ = c.Write([]byte(reply))
			_ = c.Close()
		}
	}
	hang := make(chan struct{})
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		want    bool
	}{
		{"503", status(503), true},
		{"429", status(429), true},
		{"401", status(401), false},
		{"400", status(400), false},
		{"closed", hijack(""), true},
		{"cut body", hijack("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n{"), true},
		{"silent", func(http.ResponseWriter, *http.Request) { <-hang }, true},
		{"not json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("oops")) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(c.handler)
			defer srv.Close()
			if c.name == "silent" {
				defer close(hang)
			}
			_, err := New("k", "m", srv.URL, 200*time.Millisecond, false).Predict(context.Background(), [][2]string{{"q", "d"}})
			if err == nil {
				t.Fatal("no error")
			}
			if got := llm.IsTransientRemoteError(err); got != c.want {
				t.Errorf("transient %v, want %v: %T %v", got, c.want, err, err)
			}
		})
	}
	_, err := New("k", "m", "http://127.0.0.1:1", time.Second, false).Predict(context.Background(), [][2]string{{"q", "d"}})
	if !llm.IsTransientRemoteError(err) {
		t.Errorf("refused connection is not transient: %T %v", err, err)
	}
}
