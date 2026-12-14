package webhooks

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// target is a webhook URL as yarl 1.25.1 parses it (URL(str), validate_host=False).
type target struct {
	scheme   string
	netloc   bool   // the URL has an authority
	rawHost  string // encoded host (IDNA, compressed IP), IPv6 without brackets
	host     string // decoded host (URL.host); "" when there is none
	port     int    // explicit port, or -1
	path     string
	query    string
	fragment string
}

const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-."

var ipvFuture = regexp.MustCompile(`^v[a-fA-F0-9]+\..+$`)

func yarlError(msg string) error { return pyval.ValueError(msg) }

var errIndex = &pyval.Exception{Class: "IndexError", Msg: "string index out of range"}

// parseTarget parses url and checks scheme and host presence (no DNS). A ValueError from parsing
// becomes a *URLError; anything else is returned as the *pyval.Exception Python raises.
func parseTarget(url string) (*target, error) {
	for _, r := range url {
		if r < 0x20 || r == 0x7f {
			return nil, &URLError{Msg: "Invalid webhook URL: contains non-printable characters"}
		}
	}
	t, err := encodeURL(url)
	if err != nil {
		if e, ok := err.(*pyval.Exception); ok && e.Class == "ValueError" {
			return nil, &URLError{Msg: "Invalid webhook URL: " + e.Msg}
		}
		return nil, err
	}
	if t.scheme != "http" && t.scheme != "https" {
		s := t.scheme
		if s == "" {
			s = "empty"
		}
		return nil, urlErrorf("Webhook URL scheme must be http or https, got '%s'", s)
	}
	if t.host == "" {
		return nil, &URLError{Msg: "Webhook URL must include a host"}
	}
	return t, nil
}

func splitURL(url string) (scheme, netloc, path, query, fragment string, err error) {
	url = strings.TrimLeft(url, "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\x0b\x0c\r\x0e\x0f\x10"+
		"\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f ")
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	if i := strings.IndexByte(url, ':'); i > 0 && strings.IndexByte(schemeChars, url[0]) >= 0 {
		ok := true
		for j := 1; j < i; j++ {
			if strings.IndexByte(schemeChars, url[j]) < 0 {
				ok = false
				break
			}
		}
		if ok {
			scheme, url = strings.ToLower(url[:i]), url[i+1:]
		}
	}
	hasHash, hasQuestion := strings.Contains(url, "#"), strings.Contains(url, "?")
	if strings.HasPrefix(url, "//") {
		rest := url[2:]
		delim := strings.IndexAny(rest, "/?#")
		if delim < 0 {
			delim = len(rest)
		}
		netloc, url = rest[:delim], rest[delim:]
		if strings.Contains(netloc, `\`) {
			return "", "", "", "", "", yarlError(`Invalid URL: backslash ('\') is not allowed in the authority ` +
				"component per RFC 3986.")
		}
		hasL, hasR := strings.Contains(netloc, "["), strings.Contains(netloc, "]")
		if hasL != hasR {
			return "", "", "", "", "", yarlError("Invalid IPv6 URL")
		}
		if hasL {
			hostinfo := netloc[strings.LastIndex(netloc, "@")+1:]
			if hostinfo == "" {
				return "", "", "", "", "", errIndex
			}
			if hostinfo[0] != '[' || strings.Count(hostinfo, "[") > 1 || strings.Count(hostinfo, "]") > 1 {
				return "", "", "", "", "", yarlError("Invalid IPv6 URL")
			}
			bracketed, after, _ := strings.Cut(hostinfo[1:], "]")
			if after != "" && after[0] != ':' {
				return "", "", "", "", "", yarlError("Invalid IPv6 URL")
			}
			if bracketed != "" && bracketed[0] == 'v' {
				if !ipvFuture.MatchString(bracketed) {
					return "", "", "", "", "", yarlError("IPvFuture address is invalid")
				}
			} else if !strings.Contains(bracketed, ":") {
				return "", "", "", "", "", yarlError("The IPv6 content between brackets is not valid")
			}
		}
	}
	if hasHash {
		url, fragment, _ = strings.Cut(url, "#")
	}
	if hasQuestion {
		url, query, _ = strings.Cut(url, "?")
	}
	if netloc != "" && !isASCII(netloc) {
		if err := checkNetloc(netloc); err != nil {
			return "", "", "", "", "", err
		}
	}
	return scheme, netloc, url, query, fragment, nil
}

func checkNetloc(netloc string) error {
	n := strings.NewReplacer("@", "", ":", "", "#", "", "?", "").Replace(netloc)
	normalized := norm.NFKC.String(n)
	if n == normalized {
		return nil
	}
	if strings.ContainsAny(normalized, "/?#@:%") {
		return yarlError(fmt.Sprintf("netloc '%s' contains invalid characters under NFKC normalization", netloc))
	}
	return nil
}

// splitNetloc returns the host (nil when empty) and the explicit port (-1 when absent).
func splitNetloc(netloc string) (host *string, port int, err error) {
	hostinfo := netloc
	if i := strings.LastIndex(netloc, "@"); i >= 0 {
		hostinfo = netloc[i+1:]
	}
	var hostname, portStr string
	if strings.Contains(hostinfo, "[") {
		if hostinfo[0] != '[' || strings.Count(hostinfo, "[") > 1 || strings.Count(hostinfo, "]") > 1 {
			return nil, -1, yarlError("Invalid IPv6 URL")
		}
		_, bracketed, _ := strings.Cut(hostinfo, "[")
		hostname, portStr, _ = strings.Cut(bracketed, "]")
		if portStr != "" && portStr[0] != ':' {
			return nil, -1, yarlError("Invalid IPv6 URL")
		}
		_, portStr, _ = strings.Cut(portStr, ":")
	} else {
		hostname, portStr, _ = strings.Cut(hostinfo, ":")
	}
	if hostname != "" {
		host = &hostname
	}
	if portStr == "" {
		return host, -1, nil
	}
	n, inRange, ok := pyIntPort(portStr)
	if !ok {
		return nil, -1, yarlError("Invalid URL: port can't be converted to integer")
	}
	if !inRange {
		return nil, -1, yarlError("Port out of range 0-65535")
	}
	return host, n, nil
}

func encodeURL(url string) (*target, error) {
	scheme, netloc, path, query, fragment, err := splitURL(url)
	if err != nil {
		return nil, err
	}
	t := &target{scheme: scheme, port: -1, path: path, query: query, fragment: fragment}
	if netloc == "" {
		return t, nil
	}
	t.netloc = true
	host := &netloc
	if strings.ContainsAny(netloc, ":@[") {
		if host, t.port, err = splitNetloc(netloc); err != nil {
			return nil, err
		}
	}
	if host == nil {
		if scheme == "http" || scheme == "https" || scheme == "ws" || scheme == "wss" || scheme == "ftp" {
			return nil, yarlError(fmt.Sprintf("Invalid URL: host is required for absolute urls with the %s scheme", scheme))
		}
		empty := ""
		host = &empty
	}
	enc, err := encodeHost(*host)
	if err != nil {
		return nil, err
	}
	t.rawHost = enc
	if strings.Contains(enc, "[") {
		t.rawHost = enc[1 : len(enc)-1]
	}
	if t.host, err = decodeHost(t.rawHost); err != nil {
		return nil, err
	}
	return t, nil
}

func lastIsDigit(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return s != "" && pyIsDigit(r)
}

func encodeHost(host string) (string, error) {
	if host != "" && (lastIsDigit(host) || strings.Contains(host, ":")) {
		part := "%"
		if strings.Contains(host, "%25") {
			part = "%25"
		}
		rawIP, zone, hasZone := strings.Cut(host, part)
		if ip, ok := ParseIP(rawIP); ok {
			s := pyIPString(ip)
			if hasZone {
				s += part + zone
			}
			if !ip.Is4() {
				return "[" + s + "]", nil
			}
			return s, nil
		}
	}
	if isASCII(host) {
		return strings.ToLower(host), nil
	}
	pos := 0
	for _, r := range host {
		if isDefaultIgnorable(r) {
			return "", yarlError(fmt.Sprintf("Host %s cannot contain %s (at position %d)",
				pyval.Repr(host), pyval.Repr(string(r)), pos))
		}
		pos++
	}
	return idnaEncode(host)
}

func decodeHost(raw string) (string, error) {
	if raw != "" && lastIsDigit(raw) || strings.Contains(raw, ":") {
		return strings.ReplaceAll(raw, "%25", "%"), nil
	}
	if !strings.Contains(raw, "xn--") {
		return raw, nil
	}
	return idnaDecode(raw)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// pyIsDigit is str.isdigit for one code point: Numeric_Type Decimal or Digit (Unicode 15.0).
func pyIsDigit(r rune) bool { return pyre.IsDigit(r) || unicode.Is(pyDigitNotDecimal, r) }

var pyDigitNotDecimal = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x00b2, 0x00b3, 1}, {0x00b9, 0x00b9, 1}, {0x1369, 0x1371, 1}, {0x19da, 0x19da, 1},
		{0x2070, 0x2070, 1}, {0x2074, 0x2079, 1}, {0x2080, 0x2089, 1}, {0x2460, 0x2468, 1},
		{0x2474, 0x247c, 1}, {0x2488, 0x2490, 1}, {0x24ea, 0x24ea, 1}, {0x24f5, 0x24fd, 1},
		{0x24ff, 0x24ff, 1}, {0x2776, 0x277e, 1}, {0x2780, 0x2788, 1}, {0x278a, 0x2792, 1},
	},
	R32: []unicode.Range32{
		{0x10a40, 0x10a43, 1}, {0x10e60, 0x10e68, 1}, {0x11052, 0x1105a, 1}, {0x1f100, 0x1f10a, 1},
	},
}

func isDefaultIgnorable(r rune) bool {
	switch {
	case r == 0x00ad, r == 0x034f, r == 0x061c, r >= 0x115f && r <= 0x1160, r >= 0x17b4 && r <= 0x17b5,
		r == 0x1806, r >= 0x180b && r <= 0x180f, r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e,
		r >= 0x2060 && r <= 0x206f, r == 0x3164, r >= 0xfe00 && r <= 0xfe0f, r == 0xfeff, r == 0xffa0,
		r >= 0xfff0 && r <= 0xfff8, r >= 0x1bca0 && r <= 0x1bca3, r >= 0x1d173 && r <= 0x1d17a,
		r >= 0xe0000 && r <= 0xe0fff:
		return true
	}
	return false
}

// pyIntPort is int(s) for a port: Unicode whitespace around, an optional sign, decimal digits
// of any script with single underscores between them. It returns the value, whether it is in
// 0..65535, and false when int() would raise.
func pyIntPort(s string) (int, bool, bool) {
	var b strings.Builder
	digits := 0
	for _, r := range s {
		switch {
		case pyfmt.IsSpace(string(r)):
			b.WriteByte(' ')
		case pyre.IsDigit(r):
			b.WriteByte(byte('0' + decimalValue(r)))
			digits++
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		default:
			return 0, false, false
		}
	}
	if digits > 4300 {
		return 0, false, false
	}
	a := strings.Trim(b.String(), " \t\n\v\f\r")
	neg := false
	if a != "" && (a[0] == '+' || a[0] == '-') {
		neg, a = a[0] == '-', a[1:]
	}
	if a == "" || a[0] == '_' || a[len(a)-1] == '_' || strings.Contains(a, "__") {
		return 0, false, false
	}
	a = strings.ReplaceAll(a, "_", "")
	if !isASCIIDigits(a) {
		return 0, false, false
	}
	a = strings.TrimLeft(a, "0")
	if len(a) > 5 {
		return 0, false, true
	}
	n := 0
	if a != "" {
		n, _ = strconv.Atoi(a)
	}
	if neg && n != 0 {
		return 0, false, true
	}
	return n, n <= 65535, true
}

func decimalValue(r rune) int {
	start := r
	for start > 0 && pyre.IsDigit(start-1) {
		start--
	}
	return int(r-start) % 10
}
