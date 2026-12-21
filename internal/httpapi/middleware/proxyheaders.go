package middleware

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// ProxyHeaders is uvicorn's ProxyHeadersMiddleware: a request from an address in allow ("*", or a comma-separated
// list of addresses and networks) gets its client address from X-Forwarded-For and its scheme (r.URL.Scheme) from
// X-Forwarded-Proto.
func ProxyHeaders(allow string, next http.Handler) http.Handler {
	t := parseTrusted(allow)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !t.contains(peer) {
			next.ServeHTTP(w, r)
			return
		}
		r2 := new(http.Request)
		*r2 = *r
		if v := r.Header["X-Forwarded-Proto"]; len(v) > 0 {
			if p := strings.TrimSpace(v[len(v)-1]); slices.Contains([]string{"http", "https", "ws", "wss"}, p) {
				u := *r.URL
				u.Scheme = p
				r2.URL = &u
			}
		}
		if v := r.Header["X-Forwarded-For"]; len(v) > 0 {
			if host, port := t.client(strings.Join(v, ", ")); host != "" {
				r2.RemoteAddr = net.JoinHostPort(host, strconv.Itoa(port))
			}
		}
		next.ServeHTTP(w, r2)
	})
}

type trusted struct {
	all      bool
	addrs    []netip.Addr
	networks []netip.Prefix
	literals []string
}

func splitHosts(s string) []string {
	out := strings.Split(s, ",")
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	return out
}

func parseTrusted(allow string) trusted {
	if allow == "*" {
		return trusted{all: true}
	}
	var t trusted
	for _, h := range splitHosts(allow) {
		if a, err := netip.ParseAddr(h); err == nil {
			t.addrs = append(t.addrs, a)
		} else if p, err := netip.ParsePrefix(h); err == nil && p == p.Masked() {
			t.networks = append(t.networks, p)
		} else {
			t.literals = append(t.literals, h)
		}
	}
	return t
}

func (t trusted) contains(host string) bool {
	if t.all {
		return true
	}
	if host == "" {
		return false
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return slices.Contains(t.literals, host)
	}
	return slices.Contains(t.addrs, a) || slices.ContainsFunc(t.networks, func(p netip.Prefix) bool { return p.Contains(a) })
}

// client is the last address of the header no trusted proxy has, or the first one when all are trusted.
func (t trusted) client(forwardedFor string) (string, int) {
	hosts := splitHosts(forwardedFor)
	if !t.all {
		for _, h := range slices.Backward(hosts) {
			if host, port := hostPort(h); !t.contains(host) {
				return host, port
			}
		}
	}
	return hostPort(hosts[0])
}

// hostPort splits "ip:port" and "[ip]:port"; anything else is a host without a port.
func hostPort(s string) (string, int) {
	if rest, ok := strings.CutPrefix(s, "["); ok {
		host, tail, closed := strings.Cut(rest, "]")
		if !closed || tail != "" && tail[0] != ':' {
			return s, 0
		}
		port, _ := strconv.Atoi(strings.TrimPrefix(tail, ":"))
		return host, port
	}
	if host, p, ok := strings.Cut(s, ":"); ok && !strings.Contains(p, ":") {
		if port, err := strconv.Atoi(p); err == nil {
			return host, port
		}
	}
	return s, 0
}
