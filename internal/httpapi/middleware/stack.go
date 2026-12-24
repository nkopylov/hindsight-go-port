package middleware

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

// Recover answers a panic with a plain 500, outside the observability layer; once the response
// has started, or for http.ErrAbortHandler, the connection is aborted instead. Handlers answer
// errors themselves (errmap.Write, errmap.WriteEscaped).
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &trackWriter{ResponseWriter: w}
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler || tw.started {
				panic(http.ErrAbortHandler)
			}
			slog.Error(fmt.Sprintf("panic serving %s %s: %v", r.Method, r.URL.Path, v))
			errmap.WriteBody(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
		}()
		next.ServeHTTP(tw, r)
	})
}

type trackWriter struct {
	http.ResponseWriter
	started bool
}

func (w *trackWriter) WriteHeader(code int) {
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *trackWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

func (w *trackWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Stack wraps rt in the reference order, outermost first: recovery, observability, disconnect
// cancellation, gzip (gzipMinSize < 0 leaves it out), Authorization, then inner.
func Stack(rt *router.Router, gzipMinSize int, rec Recorder, inner ...func(http.Handler) http.Handler) http.Handler {
	var h http.Handler = rt
	for _, wrap := range inner {
		h = wrap(h)
	}
	h = Authorization(h)
	h = GZip(gzipMinSize)(h)
	h = Disconnect(h)
	h = Observability(rt.Label, rec)(h)
	return Recover(h)
}
