package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// outcome is a call's comparable result: "ok:<json>" or "<ErrorClass>: <message>".
func goOutcome(v any, err error) string {
	if err != nil {
		var ue *URLError
		var pe *pyval.Exception
		switch {
		case errors.As(err, &ue):
			return "WebhookURLError: " + ue.Msg
		case errors.As(err, &pe):
			return pe.Class + ": " + pe.Msg
		}
		return "GoError: " + err.Error()
	}
	b, _ := json.Marshal(v)
	return "ok:" + string(b)
}

func pyOutcome(r oracle.Result) string {
	if r.Err != nil {
		return r.Err.Class + ": " + r.Err.Msg
	}
	var v any
	_ = json.Unmarshal(r.Raw, &v)
	b, _ := json.Marshal(v)
	return "ok:" + string(b)
}

type ocase struct {
	call oracle.BatchCall
	got  func() string
	host string // validate_host_literal: the host, for the inet_aton platform split
}

// boundaryIPs are the first and last address of every table network and of 100.64.0.0/10, each
// ±1, as Python spells them.
func boundaryIPs() []netip.Addr {
	var out []netip.Addr
	nets := slices.Concat(extraBlocked, v4Private, v4Special, v6Private, v6Special,
		mustNets("192.0.0.0/24", "2002::/16", "64:ff9b:1::/48", "2001:20::/28", "2001:30::/28", "2001:3::/32",
			"2001:4:112::/48", "fec0::/10", "::ffff:0:0/96", "::/96", "64:ff9b::/96"))
	for _, p := range nets {
		first := p.Masked().Addr()
		last := lastAddr(p)
		out = append(out, first, last, first.Prev(), last.Next())
	}
	return slices.DeleteFunc(out, func(a netip.Addr) bool { return !a.IsValid() })
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Masked().Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func randV4(r *rand.Rand) netip.Addr {
	var b [4]byte
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	if r.IntN(3) == 0 {
		b[0] = []byte{0, 10, 100, 127, 169, 172, 192, 198, 203, 224, 240, 255}[r.IntN(12)]
	}
	return netip.AddrFrom4(b)
}

func randV6(r *rand.Rand) netip.Addr {
	var b [16]byte
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	switch r.IntN(6) {
	case 0:
		b[0], b[1] = 0x20, 0x01
		if r.IntN(2) == 0 {
			b[2], b[3] = 0, byte(r.IntN(0x40))
		}
	case 1:
		copy(b[:], make([]byte, 10))
		b[10], b[11] = 0xff, 0xff
	case 2:
		b[0] = []byte{0x00, 0x01, 0x02, 0x04, 0x08, 0x10, 0x40, 0xfc, 0xfd, 0xfe, 0xff}[r.IntN(11)]
	case 3:
		for i := 2; i < 14; i++ {
			b[i] = 0
		}
	}
	return netip.AddrFrom16(b)
}

// pyText spells a in one of the ways Python accepts or nearly accepts.
func pyText(r *rand.Rand, a netip.Addr) string {
	if a.Is4() {
		return a.String()
	}
	s := pyIPString(a)
	switch r.IntN(6) {
	case 0:
		return strings.ToUpper(s)
	case 1:
		b := a.As16()
		parts := make([]string, 8)
		for i := range 8 {
			parts[i] = fmt.Sprintf("%04x", uint16(b[2*i])<<8|uint16(b[2*i+1]))
		}
		return strings.Join(parts, ":")
	case 2:
		b := a.As16()
		parts := make([]string, 6)
		for i := range 6 {
			parts[i] = strconv.FormatUint(uint64(b[2*i])<<8|uint64(b[2*i+1]), 16)
		}
		return fmt.Sprintf("%s:%d.%d.%d.%d", strings.Join(parts, ":"), b[12], b[13], b[14], b[15])
	case 3:
		return s + "%" + []string{"eth0", "1", "lo0", "%", ""}[r.IntN(5)]
	}
	return s
}

func randLegacy(r *rand.Rand) string {
	n := 1 + r.IntN(4)
	parts := make([]string, n)
	for i := range parts {
		var v uint64
		switch r.IntN(4) {
		case 0:
			v = uint64(r.IntN(256))
		case 1:
			v = uint64(r.Uint32())
		case 2:
			v = r.Uint64N(1 << 34)
		default:
			v = []uint64{0, 1, 127, 255, 256, 0xffff, 0x10000, 0xffffff, 0x1000000, 0xffffffff, 0x100000000}[r.IntN(11)]
		}
		switch r.IntN(5) {
		case 0:
			parts[i] = "0x" + strconv.FormatUint(v, 16)
		case 1:
			parts[i] = "0X" + strings.ToUpper(strconv.FormatUint(v, 16))
		case 2:
			parts[i] = "0" + strconv.FormatUint(v, 8)
		default:
			parts[i] = strconv.FormatUint(v, 10)
		}
		if r.IntN(15) == 0 {
			parts[i] = []string{"", "0x", "08", "09", "0x1g", "1a", "+1", "-1", " 1", "00x1", "0xx1"}[r.IntN(11)]
		}
	}
	s := strings.Join(parts, ".")
	switch r.IntN(10) {
	case 0:
		s += []string{" ", "\t", " x", ".", "..", "x", " 1", "\v", "\f", "é"}[r.IntN(10)]
	case 1:
		s = []string{" ", "."}[r.IntN(2)] + s
	}
	return s
}

const junkChars = "0123456789abcdefxABCDEFX.:%[]-_ /\t+é"

func randJunk(r *rand.Rand) string {
	var b strings.Builder
	for range 1 + r.IntN(12) {
		b.WriteString(string([]rune(junkChars)[r.IntN(len([]rune(junkChars)))]))
	}
	return b.String()
}

func randHost(r *rand.Rand) string {
	switch r.IntN(10) {
	case 0, 1:
		return randV4(r).String()
	case 2, 3:
		return pyText(r, randV6(r))
	case 4:
		return "[" + pyText(r, randV6(r)) + "]"
	case 5, 6:
		return randLegacy(r)
	case 7:
		return []string{"example.com", "Hook.Internal", "localhost", "a.b", "xn--n3h.com"}[r.IntN(5)]
	case 8:
		bs := boundaryIPs()
		return pyText(r, bs[r.IntN(len(bs))])
	}
	return randJunk(r)
}

// randAllowlist mixes networks around host, hostname spellings of it, netmask/hostmask forms and
// entries that fall back to hostnames.
func randAllowlist(r *rand.Rand, host string) []string {
	al := []string{}
	for range r.IntN(4) {
		switch r.IntN(9) {
		case 0:
			if a, ok := asIP(host); ok {
				bits := 128
				if a.Is4() {
					bits = 32
				}
				al = append(al, fmt.Sprintf("%s/%d", pyIPString(a.WithZone("")), r.IntN(bits+1)))
			}
		case 1:
			if v4, ok := inetAton(host); ok {
				al = append(al, fmt.Sprintf("%s/%d", netip.AddrFrom4(v4), r.IntN(33)))
			}
		case 2:
			al = append(al, []string{strings.ToUpper(host), host, " " + host + " "}[r.IntN(3)])
		case 3:
			al = append(al, []string{"10.0.0.0/255.0.0.0", "127.0.0.0/0.255.255.255", "0.0.0.0/0", "::/0",
				"127.0.0.1", "::1", "fe80::/10", "1.2.3.4/33", "1.2.3.4/", "::1/129", "10.0.0.0/8/8", "  ",
				"100.64.0.0/10", "::ffff:0:0/96", "fe80::1%eth0/64", "10.1.2.3/24", "0177.0.0.1"}[r.IntN(17)])
		case 4:
			al = append(al, fmt.Sprintf("%s/%d", randV4(r), r.IntN(33)))
		case 5:
			al = append(al, fmt.Sprintf("%s/%d", pyIPString(randV6(r)), r.IntN(129)))
		default:
			al = append(al, randJunk(r))
		}
	}
	return al
}

func hostLiteralCase(r *rand.Rand, host string) ocase {
	al := randAllowlist(r, host)
	return ocase{
		call: oracle.BatchCall{Fn: "webhooks.validate_host_literal", Args: map[string]any{"host": host, "allowlist": al}},
		got:  func() string { return goOutcome(nil, checkHostLiteral(host, ParseAllowlist(al))) },
		host: host,
	}
}

func classificationCases(r *rand.Rand, n int) []ocase {
	var cs []ocase
	add := func(c ocase) { cs = append(cs, c) }
	ipCase := func(a netip.Addr) {
		s := pyIPString(a)
		add(ocase{call: oracle.BatchCall{Fn: "webhooks.ip_is_blocked", Args: map[string]any{"ip": s}},
			got: func() string {
				ip, ok := ParseIP(s)
				if !ok {
					return "GoError: unparsed " + s
				}
				return goOutcome(IPIsBlocked(ip), nil)
			}})
	}
	for _, a := range boundaryIPs() {
		ipCase(a)
		if a.Is4() {
			ipCase(netip.AddrFrom16(a.As16()))
		}
	}
	for len(cs) < n {
		switch k := r.IntN(10); {
		case k < 3:
			a := randV4(r)
			ipCase(a)
			ipCase(netip.AddrFrom16(a.As16()))
		case k < 5:
			ipCase(randV6(r))
		case k < 6:
			h := randHost(r)
			add(ocase{call: oracle.BatchCall{Fn: "webhooks.as_ip", Args: map[string]any{"host": h}},
				got: func() string {
					if a, ok := asIP(h); ok {
						return goOutcome(pyIPString(a), nil)
					}
					return goOutcome(nil, nil)
				}})
		default:
			add(hostLiteralCase(r, randHost(r)))
		}
	}
	return cs
}

func runCases(t *testing.T, p *oracle.Pool, cs []ocase) (mismatches []string, results []oracle.Result) {
	t.Helper()
	calls := make([]oracle.BatchCall, len(cs))
	for i, c := range cs {
		calls[i] = c.call
	}
	res, err := p.CallMany(context.Background(), calls, 2000)
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cs {
		if want, got := pyOutcome(res[i]), c.got(); want != got {
			b, _ := json.Marshal(c.call)
			mismatches = append(mismatches, fmt.Sprintf("%s\n  python: %s\n  go:     %s", b, want, got))
		}
	}
	return mismatches, res
}

func report(t *testing.T, name string, mism []string, total int) {
	t.Helper()
	t.Logf("%s: %d cases, %d mismatches", name, total, len(mism))
	for i, m := range mism {
		if i == 20 {
			t.Logf("... %d more", len(mism)-20)
			break
		}
		t.Log(m)
	}
}

// TestOracleClassification compares the address classification, the literal parsers and the
// host-literal check (allowlists included) with Python 3.12.3. The macOS oracle's inet_aton is
// BSD libc; hosts on which BSD and glibc disagree are compared against glibc in a Linux container.
func TestOracleClassification(t *testing.T) {
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	cs := classificationCases(r, oracletest.N())

	var atonHosts []string
	for _, c := range cs {
		if c.host != "" {
			if _, ok := asIP(c.host); !ok {
				atonHosts = append(atonHosts, c.host)
			}
		}
	}
	atonCalls := make([]oracle.BatchCall, len(atonHosts))
	for i, h := range atonHosts {
		atonCalls[i] = oracle.BatchCall{Fn: "webhooks.inet_aton", Args: map[string]any{"host": h}}
	}
	atonRes, err := p.CallMany(context.Background(), atonCalls, 2000)
	if err != nil {
		t.Fatal(err)
	}
	platform := map[string]bool{}
	for i, h := range atonHosts {
		if pyOutcome(atonRes[i]) != goOutcome(goAton(h), nil) {
			platform[h] = true
		}
	}

	mism, _ := runCases(t, p, cs)
	var strict []string
	for _, m := range mism {
		var call oracle.BatchCall
		_ = json.Unmarshal([]byte(m[:strings.Index(m, "\n")]), &call)
		if args, ok := call.Args.(map[string]any); ok && call.Fn == "webhooks.validate_host_literal" &&
			platform[args["host"].(string)] {
			continue
		}
		strict = append(strict, m)
	}
	t.Logf("inet_aton: %d hosts on the aton path, %d where macOS libc differs from Go (glibc rules)",
		len(atonHosts), len(platform))
	report(t, "classification", strict, len(cs))
	if len(strict) > 0 {
		t.Fail()
	}
	checkGlibcAton(t, atonHosts)
}

func goAton(h string) any {
	if v4, ok := inetAton(h); ok {
		return netip.AddrFrom4(v4).String()
	}
	return nil
}

// checkGlibcAton compares inetAton with glibc's inet_aton through CPython in a Linux container
// (HS_GLIBC_IMAGE, default python:3.12-slim). HS_GLIBC_ATON=0 skips it.
func checkGlibcAton(t *testing.T, hosts []string) {
	t.Helper()
	if os.Getenv("HS_GLIBC_ATON") == "0" {
		t.Log("glibc inet_aton check skipped (HS_GLIBC_ATON=0)")
		return
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("glibc inet_aton check needs docker (HS_GLIBC_ATON=0 to skip): %v", err)
	}
	img := os.Getenv("HS_GLIBC_IMAGE")
	if img == "" {
		img = "python:3.12-slim"
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	in, _ := json.Marshal(hosts)
	script := `import ipaddress,json,socket,sys
out=[]
for h in json.load(sys.stdin):
    try: out.append(str(ipaddress.IPv4Address(socket.inet_aton(h))))
    except OSError: out.append(None)
json.dump(out,sys.stdout)`
	cmd := exec.Command("docker", "run", "--rm", "-i", "--network=none", img, "python", "-I", "-c", script)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker inet_aton: %v\n%s", err, stderr.String())
	}
	var want []*string
	if err := json.Unmarshal(out, &want); err != nil || len(want) != len(hosts) {
		t.Fatalf("docker inet_aton output: %v (%d of %d)", err, len(want), len(hosts))
	}
	var mism []string
	for i, h := range hosts {
		got := goAton(h)
		var w any
		if want[i] != nil {
			w = *want[i]
		}
		if got != w {
			mism = append(mism, fmt.Sprintf("%q: glibc %v, go %v", h, w, got))
		}
	}
	report(t, "glibc inet_aton ("+img+")", mism, len(hosts))
	if len(mism) > 0 {
		t.Fail()
	}
}

var idnaRunes = []rune("abcxyz019-._~%:éüßİıǅΣσςЖжйー中文字例えテスト١٢٧٠۴अ" +
	"\u05d0\u05d1\u0627\u0628\u0300\u0301\u200d\u200c\u00ad\u3002\uff0e\uff61\uff10\uff11\uff41" +
	"\u2460\u00b2\u2100\uff0f\u2603\U0001f600\ufb01\u1e9e\u0130\u03c2\ufdd0\ue000\u2028\u00a0\u180e")

func randUnicodeHost(r *rand.Rand) string {
	var b strings.Builder
	if r.IntN(4) == 0 {
		b.WriteString("xn--")
	}
	for range 1 + r.IntN(10) {
		b.WriteRune(idnaRunes[r.IntN(len(idnaRunes))])
	}
	return b.String()
}

func randURL(r *rand.Rand, unicode bool) string {
	pick := func(xs ...string) string { return xs[r.IntN(len(xs))] }
	scheme := pick("http", "https", "HTTP", "HtTpS", "ftp", "file", "", "h", "2130706433", "ws", "http+x")
	host := randHost(r)
	if unicode {
		host = pick("bücher.de", "１２７．０．０．１", "☃.com", "xn--bcher-kva.de", "xn--127-.xn--0-.xn--0-.xn--1-",
			"exa​mple.com", "ＥＸＡＭＰＬＥ.com", "ex­ample.com", "例え.テスト", "ab℀c", "a／b",
			"xn--", "xn--a-", "XN--N3H.com", "ﬁ.com", "١٢٧.٠.٠.١", "1.2.3.4%é١", "[fe80::1%é]", "a.xn--zz", "ß.de",
			"İ.com", "ǅ.com", "a。b", "̀a.com") + pick("", "", ".", ":80", ":٨٠")
	}
	auth := host
	switch r.IntN(12) {
	case 0:
		auth = pick("user", "u:p", "", "a]", "[") + "@" + host
	case 1:
		auth = host + ":" + pick("80", "080", "65535", "65536", "-1", "+80", " 8 ", "1_0", "1__0", "_1", "abc", "",
			"٨٠", "99999999999999999999", "0", "-0", "0x50", "8 0")
	case 2:
		auth = pick("[", "]", "[]", "[]@", "a@[]", "[v1.x]", "[v1.]", "[vZ.x]", "[1.2.3.4]", "[::1]x", "[::1]:x",
			"[[::1]]", "a[::1]", "[::1", "::1]", "[fe80::1%25eth0]", "[fe80::1%eth0]:8080", "h\\x", "[::ffff:127.0.0.1]")
	}
	u := ""
	switch r.IntN(8) {
	case 0:
		u = scheme + ":" + auth
	case 1:
		u = pick(" ", "  ", "") + scheme + "://" + auth
	default:
		u = scheme + "://" + auth
	}
	if scheme == "" && r.IntN(2) == 0 {
		u = strings.TrimPrefix(u, ":")
	}
	u += pick("", "/", "/hook", "/a/../b", "?x=1", "#f", "/p?q#f", "/ü", "?a=%zz", "//x")
	if r.IntN(25) == 0 {
		u += pick("\x01", "\x7f", "\n", "\t")
	}
	return u
}

// idnaScope reports whether u's authority has a non-ASCII character or an xn-- label: such hosts
// go through IDNA, whose Go port is approximate (docs/deviations.md).
func idnaScope(u string) bool {
	_, netloc, _, _, _, err := splitURL(u)
	return err == nil && (!isASCII(netloc) || strings.Contains(strings.ToLower(netloc), "xn--"))
}

// atonPlatform returns the hosts among urls that reach the inet_aton path and on which the macOS
// oracle's BSD inet_aton disagrees with Go's glibc rules.
func atonPlatform(t *testing.T, p *oracle.Pool, hosts []string) map[string]bool {
	t.Helper()
	calls := make([]oracle.BatchCall, len(hosts))
	for i, h := range hosts {
		calls[i] = oracle.BatchCall{Fn: "webhooks.inet_aton", Args: map[string]any{"host": h}}
	}
	res, err := p.CallMany(context.Background(), calls, 2000)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for i, h := range hosts {
		if pyOutcome(res[i]) != goOutcome(goAton(h), nil) {
			out[h] = true
		}
	}
	return out
}

// TestOracleValidateURLSyntax compares the registration-time check on generated URLs. Mismatches
// on IDNA hosts are counted, not failed; hosts where BSD and glibc inet_aton differ are checked
// against glibc.
func TestOracleValidateURLSyntax(t *testing.T) {
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	n := oracletest.N()
	var cs, ics []ocase
	var atonHosts []string
	for i := range n {
		u := randURL(r, i%5 == 0)
		al := []string{}
		if r.IntN(3) == 0 {
			al = randAllowlist(r, "127.0.0.1")
		}
		c := ocase{
			call: oracle.BatchCall{Fn: "webhooks.validate_url_syntax", Args: map[string]any{"url": u, "allowlist": al}},
			got:  func() string { return goOutcome(nil, ValidateURLSyntax(u, ParseAllowlist(al))) },
		}
		if tg, err := parseTarget(u); err == nil {
			if _, ok := asIP(tg.host); !ok {
				c.host = tg.host
				atonHosts = append(atonHosts, tg.host)
			}
		}
		if idnaScope(u) {
			ics = append(ics, c)
		} else {
			cs = append(cs, c)
		}
	}
	platform := atonPlatform(t, p, atonHosts)
	notPlatform := func(mism []string) []string {
		var out []string
		for _, m := range mism {
			var call oracle.BatchCall
			_ = json.Unmarshal([]byte(m[:strings.Index(m, "\n")]), &call)
			u := call.Args.(map[string]any)["url"].(string)
			if tg, err := parseTarget(u); err == nil && platform[tg.host] {
				continue
			}
			out = append(out, m)
		}
		return out
	}
	mism, _ := runCases(t, p, cs)
	strict := notPlatform(mism)
	t.Logf("inet_aton: %d hosts on the aton path, %d where macOS libc differs from Go (glibc rules)",
		len(atonHosts), len(platform))
	report(t, "validate_url_syntax (ASCII hosts)", strict, len(cs))
	imism, _ := runCases(t, p, ics)
	report(t, "validate_url_syntax (IDNA hosts, deviation)", notPlatform(imism), len(ics))
	if len(strict) > 0 {
		t.Fail()
	}
	checkGlibcAton(t, atonHosts)
}

func TestOracleAllowlist(t *testing.T) {
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	var cs []ocase
	for range oracletest.N() {
		host := randHost(r)
		al := randAllowlist(r, host)
		if r.IntN(2) == 0 {
			al = append(al, randAllowlist(r, randHost(r))...)
		}
		cs = append(cs, ocase{
			call: oracle.BatchCall{Fn: "webhooks.parse_allowlist", Args: map[string]any{"allowlist": al}},
			got: func() string {
				a := ParseAllowlist(al)
				return goOutcome(map[string]any{"hostnames": a.Hostnames(), "networks": a.Networks()}, nil)
			}})
		ip := randV4(r)
		if r.IntN(2) == 0 {
			ip = randV6(r)
		}
		ipStr := pyIPString(ip)
		cs = append(cs, ocase{
			call: oracle.BatchCall{Fn: "webhooks.allows", Args: map[string]any{"allowlist": al, "host": host, "ip": ipStr}},
			got: func() string {
				a := ParseAllowlist(al)
				return goOutcome(map[string]any{"host": a.AllowsHost(host), "ip": a.AllowsIP(ip)}, nil)
			}})
	}
	mism, _ := runCases(t, p, cs)
	report(t, "allowlist", mism, len(cs))
	if len(mism) > 0 {
		t.Fail()
	}
}

func TestOracleResolveAndValidate(t *testing.T) {
	r := oracletest.Rand(t)
	p := oracletest.Pool(t, oracle.Options{})
	var cs []ocase
	for range oracletest.N() {
		host := []string{"hook.test", "Hook.Test", "rebind.test", "localhost"}[r.IntN(4)]
		if r.IntN(5) == 0 {
			host = randHost(r)
		}
		var answers []string
		if r.IntN(10) > 0 {
			answers = []string{}
			for range r.IntN(4) {
				a := randV4(r)
				switch r.IntN(4) {
				case 0:
					a = randV6(r)
				case 1:
					bs := boundaryIPs()
					a = bs[r.IntN(len(bs))]
				}
				answers = append(answers, a.String())
				if r.IntN(5) == 0 {
					answers = append(answers, a.String())
				}
			}
		}
		al := randAllowlist(r, host)
		if len(answers) > 0 && r.IntN(3) == 0 {
			al = append(al, answers[0]+"/"+strconv.Itoa(r.IntN(33)))
		}
		var ans any
		if answers != nil {
			ans = answers
		}
		cs = append(cs, ocase{
			call: oracle.BatchCall{Fn: "webhooks.resolve_and_validate",
				Args: map[string]any{"host": host, "answers": ans, "allowlist": al}},
			got: func() string {
				dns := newFakeDNS(map[string][]string{})
				if answers != nil {
					dns.set(host, answers...)
				}
				return goOutcome(ResolveAndValidate(context.Background(), dns, host, ParseAllowlist(al)))
			}})
	}
	mism, _ := runCases(t, p, cs)
	report(t, "resolve_and_validate", mism, len(cs))
	if len(mism) > 0 {
		t.Fail()
	}
}
