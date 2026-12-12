package webhooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

type fakeDNS struct {
	mu      sync.Mutex
	table   map[string][]string
	lookups []string
}

func (f *fakeDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups = append(f.lookups, host)
	ips, ok := f.table[host]
	if !ok {
		return nil, errors.New("[Errno 8] not found")
	}
	out := make([]netip.Addr, len(ips))
	for i, s := range ips {
		out[i] = netip.MustParseAddr(s)
	}
	return out, nil
}

func (f *fakeDNS) set(host string, ips ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.table[host] = ips
}

func (f *fakeDNS) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.lookups)
}

func newFakeDNS(table map[string][]string) *fakeDNS { return &fakeDNS{table: table} }

func mustURLError(t *testing.T, err error, contains string) {
	t.Helper()
	var ue *URLError
	if !errors.As(err, &ue) {
		t.Fatalf("want *URLError, got %T %v", err, err)
	}
	if !strings.Contains(ue.Msg, contains) {
		t.Fatalf("URLError %q does not contain %q", ue.Msg, contains)
	}
}

func echoHost(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	fmt.Fprintf(w, "INTERNAL_SECRET host=%s method=%s query=%s body=%s", r.Host, r.Method, r.URL.RawQuery, body)
}

func stubServer(t *testing.T, h http.HandlerFunc) (string, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL, srv.URL[strings.LastIndex(srv.URL, ":")+1:]
}

func send(t *testing.T, c *Client, method, url string, params []Param, body []byte) (*Response, error) {
	t.Helper()
	defer c.Close()
	return c.Request(context.Background(), method, url, http.Header{}, params, body, 5e9)
}

func TestIPClassification(t *testing.T) {
	t.Run("test_blocked_ranges", func(t *testing.T) {
		for _, ip := range []string{"169.254.169.254", "127.0.0.1", "10.0.0.5", "172.16.9.9", "192.168.1.1",
			"100.64.0.1", "0.0.0.0", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1"} {
			a, ok := ParseIP(ip)
			if !ok || !IPIsBlocked(a) {
				t.Errorf("%s: parsed %v, blocked %v", ip, ok, ok && IPIsBlocked(a))
			}
		}
	})
	t.Run("test_public_allowed", func(t *testing.T) {
		for _, ip := range []string{"8.8.8.8", "1.1.1.1", "93.184.216.34", "2606:2800:220:1::1"} {
			if a, ok := ParseIP(ip); !ok || IPIsBlocked(a) {
				t.Errorf("%s: want public", ip)
			}
		}
	})
}

func TestValidateURLSyntax(t *testing.T) {
	none := ParseAllowlist(nil)
	rejects := func(t *testing.T, urls ...string) {
		t.Helper()
		for _, u := range urls {
			mustURLError(t, ValidateURLSyntax(u, none), "")
		}
	}
	t.Run("test_rejects_non_http_scheme", func(t *testing.T) {
		rejects(t, "file:///etc/passwd", "gopher://x/y", "ftp://host/f")
	})
	t.Run("test_rejects_missing_host", func(t *testing.T) {
		rejects(t, "http:///nohost", "http://", "example.com/hook", "")
	})
	t.Run("test_rejects_malformed", func(t *testing.T) {
		rejects(t, "http://h:abc/", "http://[::1/", "http://h\n.com/")
	})
	t.Run("test_rejects_internal_ip_literal", func(t *testing.T) {
		rejects(t, "http://127.0.0.1/x", "http://169.254.169.254/latest/meta-data/", "https://10.1.2.3/hook",
			"http://[::1]/x", "http://[::ffff:127.0.0.1]/x", "http://2130706433/x", "http://127.1/x")
	})
	t.Run("test_allows_public_dns_name", func(t *testing.T) {
		for _, u := range []string{"https://example.com/hook", "HTTPS://Example.COM:8443/hook?x=1"} {
			if err := ValidateURLSyntax(u, none); err != nil {
				t.Errorf("%s: %v", u, err)
			}
		}
	})
	t.Run("test_allowlist_permits_internal_ip_literal", func(t *testing.T) {
		if err := ValidateURLSyntax("http://127.0.0.1:8080/x", ParseAllowlist([]string{"127.0.0.1"})); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("test_allowlist_cidr_permits_range", func(t *testing.T) {
		if err := ValidateURLSyntax("http://10.1.2.3/x", ParseAllowlist([]string{"10.0.0.0/8"})); err != nil {
			t.Fatal(err)
		}
	})
}

func TestResolveAndValidate(t *testing.T) {
	ctx := context.Background()
	none := ParseAllowlist(nil)
	t.Run("test_literal_loopback_blocked", func(t *testing.T) {
		_, err := ResolveAndValidate(ctx, newFakeDNS(nil), "127.0.0.1", none)
		mustURLError(t, err, "")
	})
	t.Run("test_literal_loopback_allowlisted", func(t *testing.T) {
		got, err := ResolveAndValidate(ctx, newFakeDNS(nil), "127.0.0.1", ParseAllowlist([]string{"127.0.0.1"}))
		if err != nil || !slices.Equal(got, []string{"127.0.0.1"}) {
			t.Fatalf("got %v, %v", got, err)
		}
	})
	t.Run("test_dns_name_resolving_to_loopback_blocked", func(t *testing.T) {
		_, err := ResolveAndValidate(ctx, net.DefaultResolver, "localhost", none)
		mustURLError(t, err, "")
	})
	t.Run("test_dns_name_allowlisted_by_name", func(t *testing.T) {
		ips, err := ResolveAndValidate(ctx, net.DefaultResolver, "localhost", ParseAllowlist([]string{"localhost"}))
		if err != nil || len(ips) == 0 {
			t.Fatalf("got %v, %v", ips, err)
		}
		for _, s := range ips {
			if !netip.MustParseAddr(s).IsLoopback() {
				t.Errorf("%s is not loopback", s)
			}
		}
	})
	t.Run("test_any_blocked_address_rejects_the_whole_answer", func(t *testing.T) {
		dns := newFakeDNS(map[string][]string{"rebind.test": {"93.184.216.34", "169.254.169.254"}})
		_, err := ResolveAndValidate(ctx, dns, "rebind.test", none)
		mustURLError(t, err, "169.254.169.254")
	})
	t.Run("test_resolution_failure_is_a_url_error", func(t *testing.T) {
		_, err := ResolveAndValidate(ctx, newFakeDNS(map[string][]string{}), "nowhere.test", none)
		mustURLError(t, err, "did not resolve")
	})
}

func TestGuardedResolver(t *testing.T) {
	ctx := context.Background()
	t.Run("test_returns_only_validated_addresses_with_families", func(t *testing.T) {
		dns := newFakeDNS(map[string][]string{"hook.test": {"93.184.216.34", "2606:2800:220:1::1"}})
		got, err := resolveValidated(ctx, dns, "hook.test", ParseAllowlist(nil))
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].String() != "93.184.216.34" || !got[0].Is4() ||
			got[1].String() != "2606:2800:220:1::1" || !got[1].Is6() {
			t.Fatalf("got %v", got)
		}
	})
	t.Run("test_rejects_private_answer", func(t *testing.T) {
		dns := newFakeDNS(map[string][]string{"internal.test": {"10.0.0.7"}})
		_, err := resolveValidated(ctx, dns, "internal.test", ParseAllowlist(nil))
		mustURLError(t, err, "")
	})
}

func TestGuardedWebhookClient(t *testing.T) {
	none := ParseAllowlist(nil)
	loop := ParseAllowlist([]string{"127.0.0.1"})
	t.Run("test_blocks_loopback_literal_by_default", func(t *testing.T) {
		base, _ := stubServer(t, echoHost)
		_, err := send(t, NewClient(none, nil), "GET", base+"/internal", nil, nil)
		mustURLError(t, err, "")
	})
	t.Run("test_blocks_legacy_numeric_loopback", func(t *testing.T) {
		_, port := stubServer(t, echoHost)
		_, err := send(t, NewClient(none, nil), "GET", "http://2130706433:"+port+"/internal", nil, nil)
		mustURLError(t, err, "")
	})
	t.Run("test_hostname_resolving_to_private_ip_refused_at_connect", func(t *testing.T) {
		var seen []string
		_, port := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			io.WriteString(w, "INTERNAL_SECRET")
		})
		url := "http://innocent.test:" + port + "/internal"
		if err := ValidateURLSyntax(url, none); err != nil {
			t.Fatal(err)
		}
		dns := newFakeDNS(map[string][]string{"innocent.test": {"127.0.0.1"}})
		_, err := send(t, NewClient(none, dns), "GET", url, nil, nil)
		mustURLError(t, err, "disallowed address 127.0.0.1")
		if got := dns.seen(); !slices.Equal(got, []string{"innocent.test"}) || len(seen) != 0 {
			t.Fatalf("lookups %v, seen %v", got, seen)
		}
	})
	t.Run("test_rebinding_is_rechecked_on_every_connection", func(t *testing.T) {
		_, port := stubServer(t, echoHost)
		dns := newFakeDNS(map[string][]string{"rebind.test": {"127.0.0.1"}})
		c := NewClient(ParseAllowlist([]string{"127.0.0.0/8"}), dns)
		defer c.Close()
		url := "http://rebind.test:" + port + "/x"
		first, err := c.Request(context.Background(), "GET", url, http.Header{"Connection": {"close"}}, nil, nil, 5e9)
		if err != nil || first.StatusCode != 200 {
			t.Fatalf("first: %v %v", first, err)
		}
		dns.set("rebind.test", "169.254.169.254")
		_, err = c.Request(context.Background(), "GET", url, http.Header{}, nil, nil, 5e9)
		mustURLError(t, err, "")
		if got := dns.seen(); !slices.Equal(got, []string{"rebind.test", "rebind.test"}) {
			t.Fatalf("lookups %v", got)
		}
	})
	t.Run("test_allowlisted_loopback_succeeds_and_preserves_host", func(t *testing.T) {
		base, port := stubServer(t, echoHost)
		resp, err := send(t, NewClient(loop, nil), "GET", base+"/internal", nil, nil)
		if err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Body, "host=127.0.0.1:"+port) {
			t.Fatalf("%v %v", resp, err)
		}
	})
	t.Run("test_ignores_the_proxy_env_vars", func(t *testing.T) {
		var proxied []string
		base, _ := stubServer(t, echoHost)
		proxy, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
			proxied = append(proxied, r.URL.String())
			io.WriteString(w, "via proxy")
		})
		t.Setenv("HTTP_PROXY", proxy)
		t.Setenv("NO_PROXY", "")
		t.Setenv("no_proxy", "")
		resp, err := send(t, NewClient(loop, nil), "GET", base+"/internal", nil, nil)
		if err != nil || resp.StatusCode != 200 || len(proxied) != 0 {
			t.Fatalf("%v %v proxied=%v", resp, err, proxied)
		}
	})
	t.Run("test_pins_dns_name_and_falls_back_across_addresses", func(t *testing.T) {
		_, port := stubServer(t, echoHost)
		dns := newFakeDNS(map[string][]string{"dual.test": {"::1", "127.0.0.1"}})
		resp, err := send(t, NewClient(ParseAllowlist([]string{"127.0.0.1", "::1"}), dns), "GET",
			"http://dual.test:"+port+"/internal", nil, nil)
		if err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Body, "host=dual.test:"+port) {
			t.Fatalf("%v %v", resp, err)
		}
	})
	t.Run("test_localhost_allowlisted_by_name", func(t *testing.T) {
		_, port := stubServer(t, echoHost)
		resp, err := send(t, NewClient(ParseAllowlist([]string{"localhost"}), nil), "GET",
			"http://localhost:"+port+"/i", nil, nil)
		if err != nil || !strings.Contains(resp.Body, "host=localhost:"+port) {
			t.Fatalf("%v %v", resp, err)
		}
	})
	t.Run("test_post_sends_raw_body_and_params", func(t *testing.T) {
		base, _ := stubServer(t, echoHost)
		resp, err := send(t, NewClient(loop, nil), "POST", base, []Param{{"k", "v"}}, []byte(`{"a":1}`))
		if err != nil || !strings.Contains(resp.Body, `method=POST query=k=v body={"a":1}`) {
			t.Fatalf("%v %v", resp, err)
		}
	})
	t.Run("test_redirect_is_not_followed", func(t *testing.T) {
		base, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		})
		_, err := send(t, NewClient(loop, nil), "GET", base, nil, nil)
		var ue *UpstreamHTTPError
		if !errors.As(err, &ue) || ue.StatusCode != 302 {
			t.Fatalf("got %T %v", err, err)
		}
	})
	t.Run("test_non_2xx_carries_status_and_body", func(t *testing.T) {
		base, _ := stubServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(503)
			io.WriteString(w, "try later")
		})
		_, err := send(t, NewClient(loop, nil), "GET", base, nil, nil)
		var ue *UpstreamHTTPError
		if !errors.As(err, &ue) || ue.StatusCode != 503 || ue.Body != "try later" {
			t.Fatalf("got %T %v", err, err)
		}
	})
	t.Run("test_rejects_non_http_scheme", func(t *testing.T) {
		_, err := send(t, NewClient(none, nil), "GET", "ftp://example.com/x", nil, nil)
		mustURLError(t, err, "")
	})
	t.Run("test_connector_has_guarded_resolver_and_no_dns_cache", func(t *testing.T) {
		c := NewClient(none, nil)
		defer c.Close()
		if c.transport.Proxy != nil || c.transport.DialContext == nil || c.http.CheckRedirect == nil ||
			c.dialer.Resolver != net.DefaultResolver {
			t.Fatal("client is not guarded")
		}
		if err := c.http.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("CheckRedirect = %v", err)
		}
	})
}

func TestDeliveryResponseBodyGating(t *testing.T) {
	t.Run("test_body_withheld_by_default", func(t *testing.T) {
		t.Skip("needs-later-task P4.16: WebhookDeliveryResponse is built by the deliveries route")
	})
	t.Run("test_body_returned_when_opted_in", func(t *testing.T) {
		t.Skip("needs-later-task P4.16: WebhookDeliveryResponse is built by the deliveries route")
	})
}

func TestExposeResponseBodyIsStaticNotBankConfigurable(t *testing.T) {
	for _, f := range config.Fields {
		if (f.Name == "webhook_expose_response_body" || f.Name == "webhook_allowed_hosts") && f.Configurable {
			t.Errorf("%s is bank-configurable", f.Name)
		}
	}
}

func TestParseAllowlistSplitsHostsAndNetworks(t *testing.T) {
	al := ParseAllowlist([]string{"127.0.0.1", "internal.svc", "10.0.0.0/8", "  ", ""})
	ip := netip.MustParseAddr
	if !al.AllowsHost("internal.svc") || !al.AllowsHost("INTERNAL.SVC") || !al.AllowsIP(ip("10.5.5.5")) ||
		!al.AllowsIP(ip("127.0.0.1")) || al.AllowsIP(ip("192.168.0.1")) {
		t.Fatalf("allowlist %v %v", al.Hostnames(), al.Networks())
	}
}
