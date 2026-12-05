package pyfmt

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

func floatRepr(x float64) string { return doubleToString(x, 'r', 0, false, true, false) }

// doubleToString formats x with code e/E/f/F/g/G/r the way the C runtime's float formatting
// does for format() and repr(), from correctly rounded digits.
func doubleToString(x float64, code byte, prec int, alt, addDot0, noNeg0 bool) string {
	inf, nan, expChar := "inf", "nan", byte('e')
	switch code {
	case 'E', 'F', 'G':
		inf, nan, expChar = "INF", "NAN", 'E'
		code += 'a' - 'A'
	}
	mode := 0
	switch code {
	case 'e':
		mode = 2
		prec++
	case 'f':
		mode = 3
	case 'g':
		mode = 2
		if prec == 0 {
			prec = 1
		}
	}
	neg := math.Signbit(x)
	if math.IsNaN(x) {
		return nan
	}
	if math.IsInf(x, 0) {
		if neg {
			return "-" + inf
		}
		return inf
	}
	digits, decpt := dtoa(math.Abs(x), mode, prec)
	if noNeg0 && neg && (digits == "" || digits == "0") {
		neg = false
	}
	useExp := false
	vEnd := len(digits)
	switch code {
	case 'e':
		useExp = true
		vEnd = prec
	case 'f':
		vEnd = decpt + prec
	case 'g':
		limit := prec
		if addDot0 {
			limit = prec - 1
		}
		if decpt <= -4 || decpt > limit {
			useExp = true
		}
		if alt {
			vEnd = prec
		}
	case 'r':
		if decpt <= -4 || decpt > 16 {
			useExp = true
		}
	}
	exp := 0
	if useExp {
		exp = decpt - 1
		decpt = 1
	}
	vStart := 0
	if decpt <= 0 {
		vStart = decpt - 1
	}
	if !useExp && addDot0 {
		vEnd = max(vEnd, decpt+1)
	} else {
		vEnd = max(vEnd, decpt)
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	if decpt <= 0 {
		b.WriteString(strings.Repeat("0", decpt-vStart))
		b.WriteByte('.')
		b.WriteString(strings.Repeat("0", -decpt))
	} else {
		b.WriteString(strings.Repeat("0", -vStart))
	}
	if decpt > 0 && decpt <= len(digits) {
		b.WriteString(digits[:decpt])
		b.WriteByte('.')
		b.WriteString(digits[decpt:])
	} else {
		b.WriteString(digits)
	}
	if len(digits) < decpt {
		b.WriteString(strings.Repeat("0", decpt-len(digits)))
		b.WriteByte('.')
		b.WriteString(strings.Repeat("0", vEnd-decpt))
	} else {
		b.WriteString(strings.Repeat("0", vEnd-len(digits)))
	}
	s := b.String()
	if s[len(s)-1] == '.' && !alt {
		s = s[:len(s)-1]
	}
	if useExp {
		s += string(expChar) + fmt.Sprintf("%+03d", exp)
	}
	return s
}

// dtoa returns the significant digits of finite a >= 0 without trailing zeros and the decimal
// point position: mode 0 shortest round-trip, mode 2 n significant digits, mode 3 n digits after
// the point (an empty digit string when a rounds to zero, decpt = -n).
func dtoa(a float64, mode, n int) (string, int) {
	if a == 0 {
		return "0", 1
	}
	var digits string
	var decpt int
	switch mode {
	case 3:
		s := strconv.FormatFloat(a, 'f', n, 64)
		intPart, frac, _ := strings.Cut(s, ".")
		digits = strings.TrimLeft(intPart+frac, "0")
		decpt = len(intPart) - (len(intPart) + len(frac) - len(digits))
		if digits == "" {
			return "", -n
		}
	default:
		p := -1
		if mode == 2 {
			p = n - 1
		}
		s := strconv.FormatFloat(a, 'e', p, 64)
		mant, e, _ := strings.Cut(s, "e")
		exp, _ := strconv.Atoi(e)
		digits = strings.Replace(mant, ".", "", 1)
		decpt = exp + 1
	}
	return strings.TrimRight(digits, "0"), decpt
}
