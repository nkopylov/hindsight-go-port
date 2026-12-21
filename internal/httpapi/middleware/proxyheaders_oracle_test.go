//go:build oracle

package middleware

import (
	"context"
	"math/rand/v2"
	"net"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

func TestOracleProxyHeaders(t *testing.T) {
	p, err := oracle.Start(oracle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r := rand.New(rand.NewPCG(3, 4))
	addrs := []string{"127.0.0.1", "10.1.2.3", "10.9.9.9", "203.0.113.9", "::1", "fd00::5", "FD00:0::5", "unix", "", "bad ip", "010.1.2.3",
		"::ffff:127.0.0.1", "[fd00::5]:80", "[::1]", "[::1", "[::1]x", "[::1]:x", "10.1.2.3:4711", "10.1.2.3:x", "a:b:c"}
	allows := []string{"*", "127.0.0.1", "127.0.0.1,::1", "10.0.0.0/8, 127.0.0.1", "10.1.0.0/8,127.0.0.1", "fd00::/16,unix,127.0.0.1", "", "*,127.0.0.1"}
	peers := []string{"127.0.0.1", "10.1.2.3", "::1", "203.0.113.9"}
	pick := func(l []string) string { return l[r.IntN(len(l))] }
	for i := range 3000 {
		var headers [][2]string
		for range r.IntN(3) {
			n := 1 + r.IntN(4)
			l := make([]string, n)
			for j := range l {
				l[j] = pick(addrs)
			}
			headers = append(headers, [2]string{"X-Forwarded-For", strings.Join(l, pick([]string{",", ", "}))})
		}
		for range r.IntN(3) {
			headers = append(headers, [2]string{"X-Forwarded-Proto", pick([]string{"https", "http", " wss ", "HTTPS", "ftp", ""})})
		}
		allow, peer := pick(allows), pick(peers)
		pairs := make([][]string, len(headers))
		for j, h := range headers {
			pairs[j] = h[:]
		}
		var want struct {
			Client []any
			Scheme string
		}
		if err := p.CallInto(context.Background(), "routing.proxy_headers", map[string]any{"allow": allow, "peer": peer, "headers": pairs}, &want); err != nil {
			t.Fatal(err)
		}
		remote, scheme := throughProxy(allow, net.JoinHostPort(peer, "5000"), headers)
		if scheme == "" {
			scheme = "http"
		}
		wantRemote := net.JoinHostPort(want.Client[0].(string), strconv.Itoa(int(want.Client[1].(float64))))
		if remote != wantRemote || scheme != want.Scheme {
			t.Fatalf("case %d allow %q peer %q %q: Go %s %s, Python %s %s", i, allow, peer, headers, remote, scheme, wantRemote, want.Scheme)
		}
	}
}
