// Package middleware is the HTTP stack around the router: panic recovery, request metrics and
// X-Ignored-Params, client-disconnect cancellation, gzip, and the Authorization header.
package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// Recorder records one request under its route template; Begin returns the call that ends it.
type Recorder interface {
	Begin(method, endpoint string) (end func(ctx context.Context, status int))
}

type ignoredKey struct{}

type ignored struct {
	names   string
	entered time.Time
	caller  context.Context
}

// WithCaller returns r with ctx, the authenticated caller's, which the request's metrics are recorded under too.
func WithCaller(ctx context.Context, r *http.Request) *http.Request {
	if ig, ok := ctx.Value(ignoredKey{}).(*ignored); ok {
		ig.caller = ctx
	}
	return r.WithContext(ctx)
}

// Entered is when the request reached Observability, the zero time outside it.
func Entered(ctx context.Context) time.Time {
	if ig, ok := ctx.Value(ignoredKey{}).(*ignored); ok {
		return ig.entered
	}
	return time.Time{}
}

// SetIgnoredParams stores the joined names of the query and body parameters the route ignored;
// the response then carries them in X-Ignored-Params.
func SetIgnoredParams(ctx context.Context, joined string) {
	if ig, ok := ctx.Value(ignoredKey{}).(*ignored); ok {
		ig.names = joined
	}
}

// headerSafe keeps printable ASCII and turns every other character into '?'; a lone surrogate
// (kept as its three-byte form by pyjson) counts as one character.
func headerSafe(v string) string {
	var b strings.Builder
	for i := 0; i < len(v); {
		c, n := utf8.DecodeRuneInString(v[i:])
		if c == utf8.RuneError && i+2 < len(v) && v[i] == 0xED && v[i+1] >= 0xA0 && v[i+1] <= 0xBF {
			n = 3
		}
		if c >= ' ' && c <= '~' {
			b.WriteRune(c)
		} else {
			b.WriteByte('?')
		}
		i += n
	}
	return b.String()
}

type statusWriter struct {
	http.ResponseWriter
	ig      *ignored
	status  int
	written bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.written {
		return
	}
	w.written, w.status = true, code
	if w.ig.names != "" {
		w.Header().Add("X-Ignored-Params", headerSafe(w.ig.names))
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Observability records each request under label(r) (the route template) with the status sent,
// 500 if none was, and adds X-Ignored-Params to every response that has ignored names.
func Observability(label func(*http.Request) string, rec Recorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ig := &ignored{entered: clock.MonoNow(), caller: r.Context()}
			sw := &statusWriter{ResponseWriter: w, ig: ig, status: http.StatusInternalServerError}
			if rec != nil {
				end := rec.Begin(r.Method, label(r))
				defer func() { end(ig.caller, sw.status) }()
			}
			next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), ignoredKey{}, ig)))
		})
	}
}
