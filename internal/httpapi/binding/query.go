package binding

import (
	"strings"
	"unicode/utf8"
)

// pair is one key/value of a multi-dict (query string, form, headers) in arrival order.
type pair struct {
	key string
	val any // string or *Upload
}

type multiDict []pair

// get is ImmutableMultiDict.get: the last value of the key.
func (m multiDict) get(key string) (any, bool) {
	for i := len(m) - 1; i >= 0; i-- {
		if m[i].key == key {
			return m[i].val, true
		}
	}
	return nil, false
}

func (m multiDict) getList(key string) []any {
	var out []any
	for _, p := range m {
		if p.key == key {
			out = append(out, p.val)
		}
	}
	return out
}

func (m multiDict) has(key string) bool {
	_, ok := m.get(key)
	return ok
}

// keys is the iteration order of ImmutableMultiDict: each key once, at its first position.
func (m multiDict) keys() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range m {
		if !seen[p.key] {
			seen[p.key] = true
			out = append(out, p.key)
		}
	}
	return out
}

// latin1 maps each byte to the code point of the same value (bytes.decode("latin-1")).
func latin1(b string) string {
	var s strings.Builder
	for i := 0; i < len(b); i++ {
		s.WriteRune(rune(b[i]))
	}
	return s.String()
}

// parseQSL splits a latin-1 decoded query string on '&', keeps blank values and names without '=',
// and percent-decodes names and values ('+' is a space).
func parseQSL(raw string) multiDict {
	qs := latin1(raw)
	var out multiDict
	for _, nv := range strings.Split(qs, "&") {
		if nv == "" {
			continue
		}
		name, value, _ := strings.Cut(nv, "=")
		out = append(out, pair{key: pyUnquote(strings.ReplaceAll(name, "+", " ")),
			val: pyUnquote(strings.ReplaceAll(value, "+", " "))})
	}
	return out
}

// pyUnquote is urllib.parse.unquote(s, "utf-8", "replace"): runs of ASCII are percent-decoded to
// bytes and read as UTF-8, other characters stay as they are.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out strings.Builder
	for i := 0; i < len(s); {
		j := i
		for j < len(s) && s[j] < utf8.RuneSelf {
			j++
		}
		if j > i {
			out.WriteString(decodeReplace(unquoteBytes(s[i:j])))
			i = j
			continue
		}
		_, n := utf8.DecodeRuneInString(s[i:])
		out.WriteString(s[i : i+n])
		i += n
	}
	return out.String()
}

func unquoteBytes(s string) []byte {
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
			lo2, hi2 := byte(0x80), byte(0xBF)
			if k == 0 {
				lo2, hi2 = lo, hi
			}
			if b[j] < lo2 || b[j] > hi2 {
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
