// Package webhooks guards and delivers outbound webhook requests.
package webhooks

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// URLError is a webhook destination that is malformed or targets a disallowed address; Msg is
// the client-facing text.
type URLError struct{ Msg string }

func (e *URLError) Error() string { return e.Msg }

func urlErrorf(format string, a ...any) *URLError { return &URLError{Msg: fmt.Sprintf(format, a...)} }

// Python 3.12.11 ipaddress tables; blocked = is_private|is_loopback|is_link_local|is_reserved|
// is_multicast|is_unspecified, plus extraBlocked, judged on the embedded IPv4 of a mapped address.
var (
	extraBlocked = mustNets("100.64.0.0/10")
	v4Private    = mustNets("0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.0.170/31", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32")
	v4PrivateExcept = mustNets("192.0.0.9/32", "192.0.0.10/32")
	v4Special       = mustNets("127.0.0.0/8", "169.254.0.0/16", "240.0.0.0/4", "224.0.0.0/4")
	v6Private       = mustNets("::1/128", "::/128", "::ffff:0:0/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "fc00::/7", "fe80::/10")
	v6PrivateExcept = mustNets("2001:1::1/128", "2001:1::2/128", "2001:3::/32", "2001:4:112::/48", "2001:20::/28",
		"2001:30::/28")
	v6Special = mustNets("fe80::/10", "::/8", "100::/8", "200::/7", "400::/6", "800::/5", "1000::/4",
		"4000::/3", "6000::/3", "8000::/3", "a000::/3", "c000::/3", "e000::/4", "f000::/5", "f800::/6",
		"fe00::/9", "ff00::/8")
)

func mustNets(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

func inAny(nets []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(nets, func(p netip.Prefix) bool { return p.Contains(a) })
}

// IPIsBlocked reports whether ip is in a range unsafe for caller-supplied fetches.
func IPIsBlocked(ip netip.Addr) bool {
	ip = ip.WithZone("")
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	if ip.Is4() {
		return inAny(extraBlocked, ip) || inAny(v4Private, ip) && !inAny(v4PrivateExcept, ip) || inAny(v4Special, ip) || ip.IsUnspecified()
	}
	return inAny(v6Private, ip) && !inAny(v6PrivateExcept, ip) || inAny(v6Special, ip) || ip == netip.IPv6Loopback() || ip.IsUnspecified()
}

// Allowlist is the operator's exceptions to the block: exact hostnames (lowercased) and IP
// networks.
type Allowlist struct {
	hostnames map[string]struct{}
	networks  []pyNet
}

// ParseAllowlist splits entries into networks (anything ip_network(strict=False) accepts) and
// hostnames; blank entries are ignored.
func ParseAllowlist(entries []string) Allowlist {
	al := Allowlist{hostnames: map[string]struct{}{}}
	for _, raw := range entries {
		entry := pyfmt.Strip(raw)
		if entry == "" {
			continue
		}
		if n, ok := parsePyNetwork(entry); ok {
			al.networks = append(al.networks, n)
			continue
		}
		al.hostnames[pyfmt.Lower(entry)] = struct{}{}
	}
	return al
}

// AllowsHost reports an exact, case-insensitive hostname match.
func (a Allowlist) AllowsHost(host string) bool {
	_, ok := a.hostnames[pyfmt.Lower(host)]
	return ok
}

// AllowsIP reports membership of ip in an allowlisted network of the same IP version.
func (a Allowlist) AllowsIP(ip netip.Addr) bool {
	return slices.ContainsFunc(a.networks, func(n pyNet) bool { return n.contains(ip) })
}

// Hostnames returns the allowlisted hostnames, sorted.
func (a Allowlist) Hostnames() []string {
	out := make([]string, 0, len(a.hostnames))
	for h := range a.hostnames {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// Networks returns the allowlisted networks as Python prints them, in entry order.
func (a Allowlist) Networks() []string {
	out := make([]string, len(a.networks))
	for i, n := range a.networks {
		out[i] = n.String()
	}
	return out
}

func asIP(host string) (netip.Addr, bool) { return ParseIP(strings.Trim(host, "[]")) }

func checkHostLiteral(host string, al Allowlist) error {
	if al.AllowsHost(host) {
		return nil
	}
	literal, ok := asIP(host)
	if !ok {
		v4, ok := inetAton(host)
		if !ok {
			return nil
		}
		literal = netip.AddrFrom4(v4)
	}
	if IPIsBlocked(literal) && !al.AllowsIP(literal) {
		return urlErrorf("Webhook URL host '%s' targets a private/loopback/link-local address, "+
			"which is not an allowed destination", host)
	}
	return nil
}

// ValidateURLSyntax is the registration-time check (no DNS): http(s) scheme, a host, and no
// IP-literal host (legacy numeric IPv4 spellings included) in a blocked range. A non-*URLError
// error is an exception Python lets escape (a 500).
func ValidateURLSyntax(rawURL string, al Allowlist) error {
	t, err := parseTarget(rawURL)
	if err != nil {
		return err
	}
	return checkHostLiteral(t.host, al)
}

// Resolver answers a DNS name with its addresses in resolver order (getaddrinfo, SOCK_STREAM).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func resolve(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, urlErrorf("Webhook host '%s' did not resolve: %v", host, err)
	}
	var out []netip.Addr
	for _, a := range addrs {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return nil, urlErrorf("Webhook host '%s' did not resolve to any address", host)
	}
	return out, nil
}

func resolveValidated(ctx context.Context, r Resolver, host string, al Allowlist) ([]netip.Addr, error) {
	addrs, err := resolve(ctx, r, host)
	if err != nil || al.AllowsHost(host) {
		return addrs, err
	}
	for _, a := range addrs {
		if IPIsBlocked(a) && !al.AllowsIP(a) {
			return nil, urlErrorf("Webhook host '%s' resolved to disallowed address %s", host, a)
		}
	}
	return addrs, nil
}

// ResolveAndValidate returns the addresses a connection to host may use: the literal itself, or
// every resolved address when none of them is blocked (one blocked address rejects the answer).
func ResolveAndValidate(ctx context.Context, r Resolver, host string, al Allowlist) ([]string, error) {
	if literal, ok := asIP(host); ok {
		if IPIsBlocked(literal) && !al.AllowsIP(literal) {
			return nil, urlErrorf("Webhook host '%s' targets a disallowed address", host)
		}
		return []string{host}, nil
	}
	addrs, err := resolveValidated(ctx, r, host, al)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.String()
	}
	return out, nil
}
