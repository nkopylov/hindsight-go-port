package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func throughProxy(allow, peer string, headers [][2]string) (remote, scheme string) {
	h := ProxyHeaders(allow, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { remote, scheme = r.RemoteAddr, r.URL.Scheme }))
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = peer
	for _, kv := range headers {
		r.Header.Add(kv[0], kv[1])
	}
	h.ServeHTTP(httptest.NewRecorder(), r)
	return remote, scheme
}

func TestProxyHeaders(t *testing.T) {
	h := [][2]string{{"X-Forwarded-Proto", "https"}, {"X-Forwarded-For", "203.0.113.9:77, 10.1.2.3"}}
	for _, c := range []struct{ allow, peer, remote, scheme string }{
		{"127.0.0.1,::1", "127.0.0.1:5000", "10.1.2.3:0", "https"},
		{"127.0.0.1,10.0.0.0/8", "127.0.0.1:5000", "203.0.113.9:77", "https"},
		{"*", "192.0.2.1:5000", "203.0.113.9:77", "https"},
		{"127.0.0.1", "192.0.2.1:5000", "192.0.2.1:5000", ""},
	} {
		if remote, scheme := throughProxy(c.allow, c.peer, h); remote != c.remote || scheme != c.scheme {
			t.Errorf("%s from %s: %s %q, want %s %q", c.allow, c.peer, remote, scheme, c.remote, c.scheme)
		}
	}
}
