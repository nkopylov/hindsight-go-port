package markitdown

import (
	"errors"
	"net/netip"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

var (
	errURL       = errors.New("invalid URL")
	usesRelative = []string{"", "ftp", "http", "gopher", "nntp", "imap", "wais", "file", "https", "shttp", "mms",
		"prospero", "rtsp", "rtsps", "rtspu", "sftp", "svn", "svn+ssh", "ws", "wss"}
	usesNetloc = []string{"", "ftp", "http", "gopher", "nntp", "telnet", "imap", "wais", "file", "mms", "https", "shttp",
		"snews", "prospero", "rtsp", "rtsps", "rtspu", "rsync", "svn", "svn+ssh", "sftp", "nfs", "git", "git+ssh",
		"ws", "wss", "itms-services"}
	usesParams = []string{"", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp", "rtsps", "rtspu", "sip",
		"sips", "mms", "sftp", "tel"}
)

// pyURL is the result of Python's urllib.parse.urlparse.
type pyURL struct{ scheme, netloc, path, params, query, fragment string }

func urlparse(s, scheme string) (pyURL, error) {
	s = strings.TrimLeftFunc(s, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(s)
	u := pyURL{scheme: scheme}
	if i := strings.IndexByte(s, ':'); i > 0 && isAlpha(s[0]) && strings.IndexFunc(s[:i], func(r rune) bool {
		return r >= 0x80 || !isAlpha(byte(r)) && !isDigit(byte(r)) && !strings.ContainsRune("+-.", r)
	}) < 0 {
		u.scheme, s = strings.ToLower(s[:i]), s[i+1:]
	}
	if strings.HasPrefix(s, "//") {
		s = s[2:]
		end := len(s)
		if i := strings.IndexAny(s, "/?#"); i >= 0 {
			end = i
		}
		u.netloc, s = s[:end], s[end:]
		if !validNetloc(u.netloc) {
			return u, errURL
		}
	}
	s, u.fragment, _ = strings.Cut(s, "#")
	s, u.query, _ = strings.Cut(s, "?")
	u.path = s
	if slices.Contains(usesParams, u.scheme) {
		from := strings.LastIndexByte(s, '/') + 1
		if i := strings.IndexByte(s[from:], ';'); i >= 0 {
			u.path, u.params = s[:from+i], s[from+i+1:]
		}
	}
	return u, nil
}

func validNetloc(n string) bool {
	opened, closed := strings.Contains(n, "["), strings.Contains(n, "]")
	if opened != closed {
		return false
	}
	if opened {
		host := n[strings.LastIndexByte(n, '@')+1:]
		before, inner, ok := strings.Cut(host, "[")
		if !ok || before != "" {
			return false
		}
		name, port, _ := strings.Cut(inner, "]")
		if port != "" && port[0] != ':' {
			return false
		}
		if !strings.HasPrefix(name, "v") {
			if a, err := netip.ParseAddr(name); err != nil || !a.Is6() {
				return false
			}
		}
	}
	bare := strings.NewReplacer("@", "", ":", "", "#", "", "?", "").Replace(n)
	k := norm.NFKC.String(bare)
	return k == bare || !strings.ContainsAny(k, "/?#@:")
}

func (u pyURL) String() string {
	s := u.path
	if u.params != "" {
		s += ";" + u.params
	}
	switch {
	case u.netloc != "":
		if s != "" && s[0] != '/' {
			s = "/" + s
		}
		s = "//" + u.netloc + s
	case strings.HasPrefix(s, "//"), u.scheme != "" && slices.Contains(usesNetloc, u.scheme) && (s == "" || s[0] == '/'):
		s = "//" + s
	}
	if u.scheme != "" {
		s = u.scheme + ":" + s
	}
	if u.query != "" {
		s += "?" + u.query
	}
	if u.fragment != "" {
		s += "#" + u.fragment
	}
	return s
}

// urljoin is urllib.parse.urljoin; a malformed URL answers the reference itself.
func urljoin(base, ref string) string {
	if base == "" {
		return ref
	}
	if ref == "" {
		return base
	}
	b, err := urlparse(base, "")
	if err != nil {
		return ref
	}
	u, err := urlparse(ref, b.scheme)
	if err != nil || u.scheme != b.scheme || !slices.Contains(usesRelative, u.scheme) {
		return ref
	}
	if slices.Contains(usesNetloc, u.scheme) {
		if u.netloc != "" {
			return u.String()
		}
		u.netloc = b.netloc
	}
	if u.path == "" && u.params == "" {
		u.path, u.params = b.path, b.params
		if u.query == "" {
			u.query = b.query
		}
		return u.String()
	}
	segments := strings.Split(u.path, "/")
	if u.path == "" || u.path[0] != '/' {
		parts := strings.Split(b.path, "/")
		if parts[len(parts)-1] != "" {
			parts = parts[:len(parts)-1]
		}
		all := append(slices.Clone(parts), segments...)
		segments = all[:0:0]
		for i, s := range all {
			if s != "" || i == 0 || i == len(all)-1 {
				segments = append(segments, s)
			}
		}
	}
	var out []string
	for _, s := range segments {
		switch s {
		case "..":
			out = out[:max(0, len(out)-1)]
		case ".":
		default:
			out = append(out, s)
		}
	}
	if last := segments[len(segments)-1]; last == "." || last == ".." {
		out = append(out, "")
	}
	if u.path = strings.Join(out, "/"); u.path == "" {
		u.path = "/"
	}
	return u.String()
}

// quotePath percent-encodes a URL path and leaves its existing %HH as they are.
func quotePath(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if isAlpha(c) || isDigit(c) || strings.IndexByte("_.-~/", c) >= 0 ||
			c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// unquote is urllib.parse.unquote.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	unhex := func(c byte) byte {
		if isDigit(c) {
			return c - '0'
		}
		return c | 0x20 - 'a' + 10
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return decodeUTF8(b)
}
