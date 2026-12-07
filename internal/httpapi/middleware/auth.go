package middleware

import (
	"context"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

type apiKeyKey struct{}

// ParseAuthorization extracts the API key from an Authorization value: "Bearer <key>" (prefix
// case-insensitive) or the raw key, stripped; the header bytes are read as Latin-1. An empty value
// gives no key.
func ParseAuthorization(v string) (string, bool) {
	if v == "" {
		return "", false
	}
	runes := make([]rune, len(v))
	for i := 0; i < len(v); i++ {
		runes[i] = rune(v[i])
	}
	if len(v) >= 7 && strings.EqualFold(v[:7], "bearer ") {
		runes = runes[7:]
	}
	return pyfmt.Strip(string(runes)), true
}

// Authorization stores the request's API key (from the first Authorization header) for APIKey.
func Authorization(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if vals := r.Header.Values("Authorization"); len(vals) > 0 {
			if key, ok := ParseAuthorization(vals[0]); ok {
				r = r.WithContext(context.WithValue(r.Context(), apiKeyKey{}, key))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// APIKey is the API key of the request, if it sent one.
func APIKey(ctx context.Context) (string, bool) {
	k, ok := ctx.Value(apiKeyKey{}).(string)
	return k, ok
}
