package dburl

import (
	"strings"
	"unicode/utf8"
)

func parseQSL(qs string, keepBlank bool) [][2]string {
	if qs == "" {
		return nil
	}
	var r [][2]string
	for _, nv := range strings.Split(qs, "&") {
		if nv == "" {
			continue
		}
		name, value, _ := strings.Cut(nv, "=")
		if value != "" || keepBlank {
			r = append(r, [2]string{unquotePlus(name), unquotePlus(value)})
		}
	}
	return r
}

func urlencode(pairs [][2]string) string {
	out := make([]string, len(pairs))
	for i, kv := range pairs {
		out[i] = quotePlus(kv[0]) + "=" + quotePlus(kv[1])
	}
	return strings.Join(out, "&")
}

func unquotePlus(s string) string { return unquote(strings.ReplaceAll(s, "+", " ")) }

// unquote decodes %XX escapes inside each maximal ASCII run and reads the run's bytes as
// UTF-8 with replacement; non-ASCII characters pass through.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j] < 0x80 {
			j++
		}
		if j > i {
			out.WriteString(decodeReplace(unescape(s[i:j])))
			i = j
			continue
		}
		for j < len(s) && s[j] >= 0x80 {
			j++
		}
		out.WriteString(s[i:j])
		i = j
	}
	return out.String()
}

func unescape(s string) []byte {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return b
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

// decodeReplace reads b as UTF-8, replacing each maximal invalid subsequence with U+FFFD.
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
			mn, mx := byte(0x80), byte(0xBF)
			if k == 0 {
				mn, mx = lo, hi
			}
			if b[j] < mn || b[j] > mx {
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

func quotePlus(s string) string {
	if strings.Contains(s, " ") {
		return strings.ReplaceAll(quote(s, " "), " ", "+")
	}
	return quote(s, "")
}

func quote(s, safe string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("_.-~", c) >= 0 || strings.IndexByte(safe, c) >= 0 {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[c>>4])
		out.WriteByte(hex[c&15])
	}
	return out.String()
}
