package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
)

type abandonKey struct{}

// monitored reports whether a client disconnect cancels the request: recall, reflect, the graph
// read, the observation tree, knowledge-bank, page and mental-model search and the retain POST.
// path is the decoded path, base path included.
func monitored(method, path string) bool {
	switch {
	case strings.HasSuffix(path, "/memories/recall"), strings.HasSuffix(path, "/reflect"):
		return true
	case (strings.HasSuffix(path, "/graph") || strings.HasSuffix(path, "/observations/tree")) && method == http.MethodGet:
		return true
	case strings.HasPrefix(path, "/v1/default/knowledge-banks/") && strings.HasSuffix(path, "/search"):
		return true
	case method == http.MethodGet && (strings.HasSuffix(path, "/pages/search") ||
		strings.HasSuffix(path, "/knowledge-base/search") || strings.HasSuffix(path, "/mental-models/search")):
		return true
	}
	return strings.HasSuffix(path, "/memories") && method == http.MethodPost
}

// Disconnect lets a client disconnect cancel the request context only on monitored routes; every
// other request runs to completion.
func Disconnect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if monitored(r.Method, router.DecodedPath(r)) {
			ctx = context.WithValue(ctx, abandonKey{}, true)
		} else {
			ctx = context.WithoutCancel(ctx)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Abandonable reports whether a client disconnect cancels the request's context.
func Abandonable(ctx context.Context) bool {
	v, _ := ctx.Value(abandonKey{}).(bool)
	return v
}
