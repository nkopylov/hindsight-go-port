package args

import (
	"math"
	"math/big"
	"strings"
	"unicode"
)

const maxIntDigits = 4300

var (
	two63    = math.Ldexp(1, 63)
	bigZero  = big.NewInt(0)
	bigOne   = big.NewInt(1)
	msgInt   = "Input should be a valid integer"
	msgParse = "Input should be a valid integer, unable to parse string as an integer"
	msgSize  = "Unable to parse input string as an integer, exceeded maximum size"
	msgBool  = "Input should be a valid boolean"
)

// laxInt is pydantic's lax int: bools, integral finite floats inside the 64-bit range, and the
// strings strAsInt accepts.
func laxInt(v any) (*big.Int, string) {
	switch x := v.(type) {
	case bool:
		if x {
			return bigOne, ""
		}
		return bigZero, ""
	case int64:
		return big.NewInt(x), ""
	case *big.Int:
		return x, ""
	case float64:
		switch {
		case math.IsNaN(x) || math.IsInf(x, 0):
			return nil, "Input should be a finite number"
		case x != math.Trunc(x):
			return nil, "Input should be a valid integer, got a number with a fractional part"
		case x >= two63 || x <= -two63:
			return nil, msgSize
		}
		return big.NewInt(int64(x)), ""
	case string:
		return strAsInt(x)
	}
	return nil, msgInt
}

// strAsInt parses an integer string: a JSON integer prefix of more than 4300 digits is a size
// error; otherwise the text is trimmed of Unicode white space, takes an optional sign, ASCII digits
// with single underscores between them, and an optional fraction of zeros; more than 4300
// significant digits do not parse.
func strAsInt(s string) (*big.Int, string) {
	if jsonIntPrefixDigits(s) > maxIntDigits {
		return nil, msgSize
	}
	t := strings.TrimFunc(s, unicode.IsSpace)
	if n, ok := parseIntText(t); ok {
		return n, ""
	}
	if i := strings.IndexByte(t, '.'); i >= 0 {
		frac := t[i+1:]
		if frac != "" && strings.Trim(frac, "0") == "" {
			if n, ok := parseIntText(t[:i]); ok {
				return n, ""
			}
		}
	}
	return nil, msgParse
}

func jsonIntPrefixDigits(s string) int {
	s = strings.TrimPrefix(s, "-")
	if s == "" || s[0] < '1' || s[0] > '9' {
		return 0
	}
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

func parseIntText(t string) (*big.Int, bool) {
	neg := false
	if t != "" && (t[0] == '+' || t[0] == '-') {
		neg = t[0] == '-'
		t = t[1:]
	}
	if t == "" || t[0] == '_' || t[len(t)-1] == '_' || strings.Contains(t, "__") {
		return nil, false
	}
	digits := strings.ReplaceAll(t, "_", "")
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return nil, false
		}
	}
	if len(strings.TrimLeft(digits, "0")) > maxIntDigits {
		return nil, false
	}
	n, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return nil, false
	}
	if neg {
		n.Neg(n)
	}
	return n, true
}

var (
	trueWords  = []string{"1", "t", "y", "on", "yes", "true"}
	falseWords = []string{"0", "f", "n", "no", "off", "false"}
)

// laxBool is pydantic's lax bool: 0 and 1 as integers or floats, and the words above in any ASCII
// case, untrimmed.
func laxBool(v any) (bool, string) {
	switch x := v.(type) {
	case bool:
		return x, ""
	case int64:
		switch x {
		case 0:
			return false, ""
		case 1:
			return true, ""
		}
		return false, msgBool + ", unable to interpret input"
	case float64:
		switch x {
		case 0:
			return false, ""
		case 1:
			return true, ""
		}
	case string:
		for _, w := range trueWords {
			if asciiEqualFold(x, w) {
				return true, ""
			}
		}
		for _, w := range falseWords {
			if asciiEqualFold(x, w) {
				return false, ""
			}
		}
		return false, msgBool + ", unable to interpret input"
	}
	return false, msgBool
}

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}
