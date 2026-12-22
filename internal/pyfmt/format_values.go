package pyfmt

import (
	"bytes"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode"
)

func typeName(v any) (string, error) {
	switch v.(type) {
	case string:
		return "str", nil
	case int, int64, *big.Int:
		return "int", nil
	case float64:
		return "float", nil
	case bool:
		return "bool", nil
	case nil:
		return "NoneType", nil
	case []any:
		return "list", nil
	case Dict:
		return "dict", nil
	case Namespace:
		return "types.SimpleNamespace", nil
	}
	return "", fmt.Errorf("%w: Go value of type %T", ErrUnsupported, v)
}

func bigInt(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case int:
		return big.NewInt(int64(x)), true
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	case bool:
		if x {
			return big.NewInt(1), true
		}
		return big.NewInt(0), true
	}
	return nil, false
}

func str(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return repr(v)
}

func repr(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return reprString(x), nil
	case []byte:
		return reprBytes(x), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case *big.Int:
		return x.String(), nil
	case float64:
		return floatRepr(x), nil
	case bool:
		if x {
			return "True", nil
		}
		return "False", nil
	case nil:
		return "None", nil
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			r, err := repr(e)
			if err != nil {
				return "", err
			}
			parts[i] = r
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case Dict:
		parts := make([]string, len(x))
		for i, it := range x {
			k, err := repr(it.Key)
			if err != nil {
				return "", err
			}
			val, err := repr(it.Value)
			if err != nil {
				return "", err
			}
			parts[i] = k + ": " + val
		}
		return "{" + strings.Join(parts, ", ") + "}", nil
	case Namespace:
		parts := make([]string, len(x))
		for i, a := range x {
			val, err := repr(a.Value)
			if err != nil {
				return "", err
			}
			parts[i] = a.Name + "=" + val
		}
		return "namespace(" + strings.Join(parts, ", ") + ")", nil
	}
	_, err := typeName(v)
	return "", err
}

func reprString(s string) string {
	quote := '\''
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == quote || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x7f || unicode.IsPrint(r):
			b.WriteRune(r)
		default:
			writeEscape(&b, r)
		}
	}
	b.WriteRune(quote)
	return b.String()
}

func reprBytes(p []byte) string {
	var b strings.Builder
	b.WriteByte('b')
	quote := byte('\'')
	if bytes.IndexByte(p, '\'') >= 0 && bytes.IndexByte(p, '"') < 0 {
		quote = '"'
	}
	b.WriteByte(quote)
	for _, c := range p {
		switch {
		case c == quote || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c == '\t':
			b.WriteString(`\t`)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\r':
			b.WriteString(`\r`)
		case c < ' ' || c >= 0x7f:
			fmt.Fprintf(&b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func asciiEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 {
			b.WriteRune(r)
		} else {
			writeEscape(&b, r)
		}
	}
	return b.String()
}

func writeEscape(b *strings.Builder, r rune) {
	switch {
	case r <= 0xff:
		fmt.Fprintf(b, `\x%02x`, r)
	case r <= 0xffff:
		fmt.Fprintf(b, `\u%04x`, r)
	default:
		fmt.Fprintf(b, `\U%08x`, r)
	}
}
