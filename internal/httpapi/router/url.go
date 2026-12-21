package router

import (
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// unquote decodes a request path as the reference server does: %XX escapes become bytes, a '%'
// not followed by two hex digits stays literal, and the bytes are read as UTF-8 with each
// maximal invalid subsequence replaced by U+FFFD.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return decodeReplace(b)
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	}
	return c - 'a' + 10
}

// decodeReplace decodes UTF-8, replacing each maximal invalid subsequence with one U+FFFD.
func decodeReplace(b []byte) string {
	var out strings.Builder
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			out.WriteByte(c)
			i++
			continue
		}
		n, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			n = 1
		case c == 0xE0:
			n, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			n = 2
		case c == 0xED:
			n, hi = 2, 0x9F
		case c == 0xF0:
			n, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			n = 3
		case c == 0xF4:
			n, hi = 3, 0x8F
		default:
			out.WriteRune(utf8.RuneError)
			i++
			continue
		}
		j := i + 1
		for k := 0; k < n && j < len(b); k++ {
			min, max := byte(0x80), byte(0xBF)
			if k == 0 {
				min, max = lo, hi
			}
			if b[j] < min || b[j] > max {
				break
			}
			j++
		}
		if j-i == n+1 {
			out.Write(b[i:j])
		} else {
			out.WriteRune(utf8.RuneError)
		}
		i = j
	}
	return out.String()
}

var hostRE = regexp.MustCompile(`(?i)^(?P<host>[a-z0-9._~%!$&'()*+,;=-]+|\[(?:(?P<ipv6>[a-f0-9]*:[a-f0-9.:]+)|(?-i:v)[a-f0-9]+\.[a-z0-9._~!$&'()*+,;=:-]+)\])(?::(?P<port>[0-9]+))?\z`)

// netloc is the authority of the redirect URL: the Host header if
// it parses, else the listening address; ok is false when neither is known.
func netloc(scheme, host, server string) (string, bool) {
	if m := hostRE.FindStringSubmatch(host); m != nil && validV6(m[2]) && validPort(m[3]) {
		if m[3] == "" {
			return m[1], true
		}
		return m[1] + ":" + m[3], true
	}
	sh, sp, err := net.SplitHostPort(server)
	if err != nil {
		return "", false
	}
	if strings.Contains(sh, ":") && !strings.HasPrefix(sh, "[") {
		sh = "[" + sh + "]"
	}
	if sp == "80" && (scheme == "http" || scheme == "ws") || sp == "443" && (scheme == "https" || scheme == "wss") {
		return sh, true
	}
	return sh + ":" + sp, true
}

func validV6(s string) bool {
	if s == "" {
		return true
	}
	a, err := netip.ParseAddr(s)
	return err == nil && a.Is6() && a.Zone() == ""
}

func validPort(port string) bool {
	p := strings.TrimLeft(port, "0")
	if len(p) > 5 {
		return false
	}
	n, _ := strconv.Atoi("0" + p)
	return n <= 65535
}

// location is the Location header of the trailing-slash redirect to path.
func location(path, rawQuery, scheme, host, server string) string {
	p := strings.NewReplacer("?", "%3F", "#", "%23", `\`, "%5C").Replace(path)
	var u string
	if nl, ok := netloc(scheme, host, server); ok {
		u = scheme + "://" + nl + p
		if rawQuery != "" {
			u += "?" + rawQuery
		}
	} else {
		if strings.HasPrefix(p, "//") {
			p = "/%2F" + p[2:]
		}
		u = p
		if rawQuery != "" {
			u = p + "?" + rawQuery
		}
	}
	return quote(u, ":/%#?=@[]!$&'()*+,;")
}

// quote percent-encodes (%XX) every UTF-8 byte outside the unreserved set and safe.
func quote(s, safe string) string {
	const hexdig = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x80 && ('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
			strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexdig[c>>4])
		b.WriteByte(hexdig[c&15])
	}
	return b.String()
}
