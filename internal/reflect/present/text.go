package present

import (
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// char decodes one Python code point at s[i]: a lone surrogate stored in its surrogatepass form is
// one code point, any other invalid byte is one code point matching no class.
func char(s string, i int) (rune, int) {
	if i+2 < len(s) && s[i] == 0xed && s[i+1]&0xe0 == 0xa0 && s[i+2]&0xc0 == 0x80 {
		return 0xd000 | rune(s[i+1]&0x3f)<<6 | rune(s[i+2]&0x3f), 3
	}
	return utf8.DecodeRuneInString(s[i:])
}

func charBefore(s string, i int) (rune, bool) {
	if i == 0 {
		return 0, false
	}
	if i >= 3 && s[i-3] == 0xed && s[i-2]&0xe0 == 0xa0 && s[i-1]&0xc0 == 0x80 {
		return 0xd000 | rune(s[i-2]&0x3f)<<6 | rune(s[i-1]&0x3f), true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return r, true
}

func isWordAt(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	r, _ := char(s, i)
	return pyre.IsWord(r)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

var uuidGroups = [...]int{8, 4, 4, 4, 12}

// findUUIDs is the spans of \b[0-9a-f]{8}-…-[0-9a-f]{12}\b (re.IGNORECASE) in s.
func findUUIDs(s string) [][2]int {
	var out [][2]int
	for i := 0; i+36 <= len(s); {
		if r, ok := charBefore(s, i); (ok && pyre.IsWord(r)) || !isHex(s[i]) {
			_, w := char(s, i)
			i += w
			continue
		}
		j, ok := i, true
		for g, n := range uuidGroups {
			if g > 0 {
				if s[j] != '-' {
					ok = false
					break
				}
				j++
			}
			for range n {
				if !isHex(s[j]) {
					ok = false
					break
				}
				j++
			}
			if !ok {
				break
			}
		}
		if ok && !isWordAt(s, j) {
			out = append(out, [2]int{i, j})
			i = j
			continue
		}
		i++
	}
	return out
}

// findAliasCitations is the spans of (?<![\w./:@-])[fopc]\d+(?![\w/@-]|[.:]\w) in s.
func findAliasCitations(s string) [][2]int {
	var out [][2]int
	for i := 0; i < len(s); {
		c := s[i]
		if c != 'f' && c != 'o' && c != 'p' && c != 'c' {
			_, w := char(s, i)
			i += w
			continue
		}
		if r, ok := charBefore(s, i); ok && (pyre.IsWord(r) || strings.ContainsRune("./:@-", r)) {
			i++
			continue
		}
		j := i + 1
		for j < len(s) {
			r, w := char(s, j)
			if !pyre.IsDigit(r) {
				break
			}
			j += w
		}
		if j > i+1 && !citationBlockedAt(s, j) {
			out = append(out, [2]int{i, j})
			i = j
			continue
		}
		i++
	}
	return out
}

func citationBlockedAt(s string, j int) bool {
	if j >= len(s) {
		return false
	}
	r, w := char(s, j)
	if pyre.IsWord(r) || r == '/' || r == '@' || r == '-' {
		return true
	}
	return (r == '.' || r == ':') && isWordAt(s, j+w)
}

// aliasShaped is re.match(r"^[fopc]\d+$", s).
func aliasShaped(s string) bool {
	if s == "" || !strings.ContainsRune("fopc", rune(s[0])) {
		return false
	}
	rest := strings.TrimSuffix(s[1:], "\n")
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); {
		r, w := char(rest, i)
		if !pyre.IsDigit(r) {
			return false
		}
		i += w
	}
	return true
}

func replaceSpans(s string, spans [][2]int, repl func(string) string) string {
	if len(spans) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, sp := range spans {
		b.WriteString(s[last:sp[0]])
		b.WriteString(repl(s[sp[0]:sp[1]]))
		last = sp[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
