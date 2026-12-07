package llm

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func unsafeByte(c byte) bool {
	return c <= 0x08 || c == 0x0b || c == 0x0c || (c >= 0x0e && c <= 0x1f) || c == 0x7f
}

// surrogateAt reports a lone surrogate in its three-byte generalized UTF-8 form (pyjson strings).
func surrogateAt(s string, i int) bool {
	return i+2 < len(s) && s[i] == 0xed && s[i+1] >= 0xa0 && s[i+1] <= 0xbf && s[i+2]&0xc0 == 0x80
}

func needsSanitize(s string) bool {
	for i := 0; i < len(s); i++ {
		if unsafeByte(s[i]) || surrogateAt(s, i) {
			return true
		}
	}
	return false
}

// SanitizeText removes C0 controls except tab, LF and CR, DEL, and lone surrogates.
func SanitizeText(s string) string {
	if !needsSanitize(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case unsafeByte(s[i]):
		case surrogateAt(s, i):
			i += 2
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// Sanitizer is a value that knows how to sanitize itself (a provider's own validated type).
type Sanitizer interface{ SanitizeValue() any }

// SanitizeValue applies SanitizeText to every string in a JSON-shaped value, dict keys included.
// Two keys that sanitize to the same string merge as Python dict assignment does: the first
// position, the last value. Other values pass through.
func SanitizeValue(v any) any {
	switch x := v.(type) {
	case string:
		return SanitizeText(x)
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, item := range x.All() {
			out.Set(SanitizeText(k), SanitizeValue(item))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = SanitizeValue(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = SanitizeText(item)
		}
		return out
	case Sanitizer:
		return x.SanitizeValue()
	}
	return v
}
