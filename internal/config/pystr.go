package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

func pyStrip(s string) string { return strings.TrimFunc(s, isPySpace) }

// pyLower adds the one unconditional multi-rune lowercase mapping (U+0130) to the simple case
// mapping; the final-sigma rule is left out.
func pyLower(s string) string {
	if strings.ContainsRune(s, 'İ') {
		s = strings.ReplaceAll(s, "İ", "i̇")
	}
	return strings.ToLower(s)
}

// decimalValue returns the digit value of a Unicode Nd rune. Nd runes come in aligned runs of ten.
func decimalValue(r rune) (int, bool) {
	if !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return int(r-start) % 10, true
}

// asciiNumber maps non-ASCII whitespace to ' ' and Unicode decimal digits to ASCII, then strips
// ASCII whitespace (U+001C..U+001F stay); ok is false when another non-ASCII rune remains.
func asciiNumber(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case isPySpace(r):
			b.WriteByte(' ')
		default:
			d, ok := decimalValue(r)
			if !ok {
				return "", false
			}
			b.WriteByte(byte('0' + d))
		}
	}
	return strings.Trim(b.String(), " \t\n\v\f\r"), true
}

// stripUnderscores removes underscores that sit between two digits; ok is false for any other underscore.
func stripUnderscores(s string) (string, bool) {
	if !strings.Contains(s, "_") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '_' {
			b.WriteByte(s[i])
			continue
		}
		if i == 0 || i == len(s)-1 || !isASCIIDigit(s[i-1]) || !isASCIIDigit(s[i+1]) {
			return "", false
		}
	}
	return b.String(), true
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

// parsePyInt parses a base-10 integer: sign, single underscores between digits, Unicode digits.
func parsePyInt(s string) (int, error) {
	bad := fmt.Errorf("invalid literal for int() with base 10: %s", pyRepr(s))
	a, ok := asciiNumber(s)
	if !ok || a == "" {
		return 0, bad
	}
	body := a
	if body[0] == '+' || body[0] == '-' {
		body = body[1:]
	}
	if body == "" || !isASCIIDigit(body[0]) {
		return 0, bad
	}
	clean, ok := stripUnderscores(body)
	if !ok {
		return 0, bad
	}
	for i := 0; i < len(clean); i++ {
		if !isASCIIDigit(clean[i]) {
			return 0, bad
		}
	}
	if a[0] == '-' {
		clean = "-" + clean
	}
	n, err := strconv.ParseInt(clean, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("int() value out of the port's 64-bit range: %s", pyRepr(s))
	}
	return int(n), nil
}

// parsePyFloat parses a decimal float or inf/infinity/nan, with underscores between digits.
func parsePyFloat(s string) (float64, error) {
	bad := fmt.Errorf("could not convert string to float: %s", pyRepr(s))
	a, ok := asciiNumber(s)
	if !ok || a == "" {
		return 0, bad
	}
	body, neg := a, false
	if body[0] == '+' || body[0] == '-' {
		neg = body[0] == '-'
		body = body[1:]
	}
	switch strings.ToLower(body) {
	case "inf", "infinity":
		if neg {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	case "nan":
		if neg {
			return math.Float64frombits(0xfff8000000000000), nil
		}
		return math.Float64frombits(0x7ff8000000000000), nil
	}
	clean, ok := stripUnderscores(body)
	if !ok || !isDecimalFloat(clean) {
		return 0, bad
	}
	f, err := strconv.ParseFloat(clean, 64)
	if err != nil && !strings.Contains(err.Error(), "value out of range") {
		return 0, bad
	}
	if neg {
		f = -f
	}
	return f, nil
}

// isDecimalFloat matches digits [. digits] | . digits, then an optional exponent.
func isDecimalFloat(s string) bool {
	i, n := 0, len(s)
	digits := func() int {
		start := i
		for i < n && isASCIIDigit(s[i]) {
			i++
		}
		return i - start
	}
	m := digits()
	if i < n && s[i] == '.' {
		i++
		m += digits()
	}
	if m == 0 {
		return false
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < n && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if digits() == 0 {
			return false
		}
	}
	return i == n
}

// pyRepr quotes s for error messages: single quotes unless s holds only single quotes.
func pyRepr(s string) string {
	q := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, r := range s {
		switch {
		case r == rune(q) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r >= 0x80 && !unicode.IsPrint(r):
			switch {
			case r <= 0xff:
				fmt.Fprintf(&b, `\x%02x`, r)
			case r <= 0xffff:
				fmt.Fprintf(&b, `\u%04x`, r)
			default:
				fmt.Fprintf(&b, `\U%08x`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(q)
	return b.String()
}

// pyFloatStr formats f for error messages: shortest digits, exponent below 1e-4 and from 1e16.
func pyFloatStr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exps, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(exps)
	if exp >= -4 && exp < 16 {
		s := strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	sign := "+"
	if exp < 0 {
		sign, exp = "-", -exp
	}
	return fmt.Sprintf("%se%s%02d", mant, sign, exp)
}
