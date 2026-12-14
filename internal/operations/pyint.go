package operations

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// decimalValue is the digit value of a Unicode Nd rune; Nd runes come in aligned runs of ten.
func decimalValue(r rune) (byte, bool) {
	if !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return byte((r - start) % 10), true
}

func digitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'z':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'Z':
		return int(c-'A') + 10
	}
	return 99
}

// intLiteral is int(s, base) for base 10 or 16: surrounding whitespace, a sign, the 0x prefix in
// base 16 (one underscore may follow it), single underscores between digits, Unicode digits.
func intLiteral(s string, base int) (*big.Int, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			d, ok := decimalValue(r)
			if !ok {
				return nil, false
			}
			b.WriteByte('0' + d)
		}
	}
	t := strings.Trim(b.String(), " \t\n\v\f\r")
	neg := false
	if t != "" && (t[0] == '+' || t[0] == '-') {
		neg = t[0] == '-'
		t = t[1:]
	}
	if base == 16 && len(t) >= 2 && t[0] == '0' && (t[1] == 'x' || t[1] == 'X') {
		t = t[2:]
		if t != "" && t[0] == '_' {
			t = t[1:]
		}
	}
	if t != "" && t[0] == '_' {
		return nil, false
	}
	var digits strings.Builder
	prev := byte(0)
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c == '_' {
			if prev == '_' {
				return nil, false
			}
		} else if digitValue(c) >= base {
			return nil, false
		} else {
			digits.WriteByte(c)
		}
		prev = c
	}
	if prev == '_' || digits.Len() == 0 {
		return nil, false
	}
	v, ok := new(big.Int).SetString(digits.String(), base)
	if !ok {
		return nil, false
	}
	if neg {
		v.Neg(v)
	}
	return v, true
}

// ParseUUID is uuid.UUID(s) as the operation routes validate a path parameter: "urn:" and "uuid:"
// removed, braces stripped from both ends, hyphens removed, then 32 characters read by int(s, 16).
func ParseUUID(s string) (uuid.UUID, bool) {
	h := uuidDigits(s)
	if utf8.RuneCountInString(h) != 32 {
		return uuid.UUID{}, false
	}
	v, ok := intLiteral(h, 16)
	if !ok || v.Sign() < 0 || v.BitLen() > 128 {
		return uuid.UUID{}, false
	}
	var u uuid.UUID
	v.FillBytes(u[:])
	return u, true
}

func uuidDigits(s string) string {
	h := strings.ReplaceAll(strings.ReplaceAll(s, "urn:", ""), "uuid:", "")
	return strings.ReplaceAll(strings.Trim(h, "{}"), "-", "")
}

// pyInt is int(v) for a JSON value, with its TypeError and ValueError; a value outside int64 is
// an error too.
func pyInt(v any) (int64, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case int64:
		return x, nil
	case *big.Int:
		return 0, fmt.Errorf("int() value outside the port's 64-bit range: %s", x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, &pyval.Exception{Class: "ValueError", Msg: "cannot convert float NaN or infinity to integer"}
		}
		t := math.Trunc(x)
		if t < math.MinInt64 || t >= math.MaxInt64 {
			return 0, fmt.Errorf("int() value outside the port's 64-bit range: %v", x)
		}
		return int64(t), nil
	case string:
		n, ok := intLiteral(x, 10)
		if !ok {
			return 0, &pyval.Exception{Class: "ValueError", Msg: "invalid literal for int() with base 10: " + pyval.Repr(x)}
		}
		if !n.IsInt64() {
			return 0, fmt.Errorf("int() value outside the port's 64-bit range: %s", n)
		}
		return n.Int64(), nil
	}
	return 0, &pyval.Exception{Class: "TypeError",
		Msg: "int() argument must be a string, a bytes-like object or a real number, not '" + pyval.TypeName(v) + "'"}
}
