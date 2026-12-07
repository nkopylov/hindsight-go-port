package pyfmt

import (
	"fmt"
	"math"
	"math/big"
	"strings"
	"unicode/utf8"
)

const (
	sepNone      = 0
	sepComma     = ','
	sepUnder     = '_'
	sepUnderFour = 4
)

// maxOutput bounds a padded field; CPython would try to allocate it.
const maxOutput = 1 << 28

type formatSpec struct {
	fill      rune
	align     rune
	alternate bool
	noNeg0    bool
	sign      rune
	width     int
	sep       int
	precision int
	typ       rune
}

func formatValue(v any, spec []rune) (string, error) {
	tn, err := typeName(v)
	if err != nil {
		return "", err
	}
	switch x := v.(type) {
	case string:
		if len(spec) == 0 {
			return x, nil
		}
		sp, err := parseSpec(spec, tn, 's', '<')
		if err != nil {
			return "", err
		}
		if sp.typ != 's' {
			return "", unknownCode(sp.typ, tn)
		}
		return formatString(x, sp)
	case float64:
		if len(spec) == 0 {
			return floatRepr(x), nil
		}
		sp, err := parseSpec(spec, tn, 0, '>')
		if err != nil {
			return "", err
		}
		switch sp.typ {
		case 0, 'e', 'E', 'f', 'F', 'g', 'G', 'n', '%':
			return formatFloat(x, sp)
		}
		return "", unknownCode(sp.typ, tn)
	}
	if n, ok := bigInt(v); ok {
		if len(spec) == 0 {
			if b, isBool := v.(bool); isBool {
				return map[bool]string{true: "True", false: "False"}[b], nil
			}
			return n.String(), nil
		}
		sp, err := parseSpec(spec, tn, 'd', '>')
		if err != nil {
			return "", err
		}
		switch sp.typ {
		case 'b', 'c', 'd', 'o', 'x', 'X', 'n':
			return formatInt(n, sp)
		case 'e', 'E', 'f', 'F', 'g', 'G', '%':
			f, acc := new(big.Float).SetInt(n).Float64()
			if math.IsInf(f, 0) && acc != big.Exact {
				return "", pyErr("OverflowError", "int too large to convert to float")
			}
			return formatFloat(f, sp)
		}
		return "", unknownCode(sp.typ, tn)
	}
	if len(spec) == 0 {
		return str(v)
	}
	return "", pyErr("TypeError", "unsupported format string passed to "+tn+".__format__")
}

func unknownCode(t rune, tn string) *Error {
	if t > 32 && t < 128 {
		return valueError(fmt.Sprintf("Unknown format code '%c' for object of type '%s'", t, tn))
	}
	return valueError(fmt.Sprintf("Unknown format code '\\x%x' for object of type '%s'", t, tn))
}

func isAlign(r rune) bool { return r == '<' || r == '>' || r == '=' || r == '^' }

func parseSpec(s []rune, tn string, defType, defAlign rune) (*formatSpec, error) {
	sp := &formatSpec{fill: ' ', align: defAlign, width: -1, precision: -1, typ: defType}
	pos, end := 0, len(s)
	fillSet, alignSet := false, false
	if end-pos >= 2 && isAlign(s[pos+1]) {
		sp.align, sp.fill = s[pos+1], s[pos]
		fillSet, alignSet = true, true
		pos += 2
	} else if end-pos >= 1 && isAlign(s[pos]) {
		sp.align = s[pos]
		alignSet = true
		pos++
	}
	if end-pos >= 1 && (s[pos] == ' ' || s[pos] == '+' || s[pos] == '-') {
		sp.sign = s[pos]
		pos++
	}
	if end-pos >= 1 && s[pos] == 'z' {
		sp.noNeg0 = true
		pos++
	}
	if end-pos >= 1 && s[pos] == '#' {
		sp.alternate = true
		pos++
	}
	if !fillSet && end-pos >= 1 && s[pos] == '0' {
		sp.fill = '0'
		if !alignSet && defAlign == '>' {
			sp.align = '='
		}
		pos++
	}
	n, consumed, err := specInteger(s, &pos)
	if err != nil {
		return nil, err
	}
	if consumed > 0 {
		sp.width = n
	}
	if end-pos > 0 && s[pos] == ',' {
		sp.sep = sepComma
		pos++
	}
	if end-pos > 0 && s[pos] == '_' {
		if sp.sep != sepNone {
			return nil, valueError("Cannot specify both ',' and '_'.")
		}
		sp.sep = sepUnder
		pos++
	}
	if end-pos > 0 && s[pos] == ',' && sp.sep == sepUnder {
		return nil, valueError("Cannot specify both ',' and '_'.")
	}
	if end-pos > 0 && s[pos] == '.' {
		pos++
		n, consumed, err := specInteger(s, &pos)
		if err != nil {
			return nil, err
		}
		if consumed == 0 {
			return nil, valueError("Format specifier missing precision")
		}
		sp.precision = n
	}
	if end-pos > 1 {
		return nil, valueError(fmt.Sprintf("Invalid format specifier '%s' for object of type '%s'", string(s), tn))
	}
	if end-pos == 1 {
		sp.typ = s[pos]
	}
	if sp.sep != sepNone {
		switch sp.typ {
		case 'd', 'e', 'f', 'g', 'E', 'G', '%', 'F', 0:
		case 'b', 'o', 'x', 'X':
			if sp.sep == sepUnder {
				sp.sep = sepUnderFour
				break
			}
			return nil, badSeparator(sp.sep, sp.typ)
		default:
			return nil, badSeparator(sp.sep, sp.typ)
		}
	}
	return sp, nil
}

func badSeparator(sep int, t rune) *Error {
	if t > 32 && t < 128 {
		return valueError(fmt.Sprintf("Cannot specify '%c' with '%c'.", sep, t))
	}
	return valueError(fmt.Sprintf("Cannot specify '%c' with '\\x%x'.", sep, t))
}

func specInteger(s []rune, pos *int) (n, consumed int, err error) {
	for ; *pos < len(s); *pos++ {
		d := decimalValue(s[*pos])
		if d < 0 {
			break
		}
		if n > (math.MaxInt64-d)/10 {
			return 0, 0, valueError("Too many decimal digits in format string")
		}
		n = n*10 + d
		consumed++
	}
	return n, consumed, nil
}

func formatString(s string, sp *formatSpec) (string, error) {
	switch {
	case sp.sign == ' ':
		return "", valueError("Space not allowed in string format specifier")
	case sp.sign != 0:
		return "", valueError("Sign not allowed in string format specifier")
	case sp.noNeg0:
		return "", valueError("Negative zero coercion (z) not allowed in string format specifier")
	case sp.alternate:
		return "", valueError("Alternate form (#) not allowed in string format specifier")
	case sp.align == '=':
		return "", valueError("'=' alignment not allowed in string format specifier")
	}
	n := utf8.RuneCountInString(s)
	if sp.precision >= 0 && n > sp.precision {
		s = string([]rune(s)[:sp.precision])
		n = sp.precision
	}
	if sp.width <= n {
		return s, nil
	}
	if sp.width > maxOutput {
		return "", pyErr("MemoryError", "")
	}
	pad := sp.width - n
	left := 0
	switch sp.align {
	case '>':
		left = pad
	case '^':
		left = pad / 2
	}
	fill := string(sp.fill)
	return strings.Repeat(fill, left) + s + strings.Repeat(fill, pad-left), nil
}

func formatInt(n *big.Int, sp *formatSpec) (string, error) {
	if sp.precision != -1 {
		return "", valueError("Precision not allowed in integer format specifier")
	}
	if sp.noNeg0 {
		return "", valueError("Negative zero coercion (z) not allowed in integer format specifier")
	}
	if sp.typ == 'c' {
		if sp.sign != 0 {
			return "", valueError("Sign not allowed with integer format specifier 'c'")
		}
		if sp.alternate {
			return "", valueError("Alternate form (#) not allowed with integer format specifier 'c'")
		}
		if !n.IsInt64() {
			return "", pyErr("OverflowError", "Python int too large to convert to C long")
		}
		x := n.Int64()
		if x < 0 || x > 0x10ffff {
			return "", pyErr("OverflowError", "%c arg not in range(0x110000)")
		}
		return fillNumber(sp, numberParts{remainder: string(rune(x))}, sepNone)
	}
	base, prefix := 10, ""
	switch sp.typ {
	case 'b':
		base, prefix = 2, "0b"
	case 'o':
		base, prefix = 8, "0o"
	case 'x':
		base, prefix = 16, "0x"
	case 'X':
		base, prefix = 16, "0X"
	}
	p := numberParts{digits: new(big.Int).Abs(n).Text(base)}
	if sp.typ == 'X' {
		p.digits = strings.ToUpper(p.digits)
	}
	if sp.alternate {
		p.prefix = prefix
	}
	if n.Sign() < 0 {
		p.sign = '-'
	}
	sep := sp.sep
	if sp.typ == 'n' {
		sep = sepNone
	}
	return fillNumber(sp, p, sep)
}

type numberParts struct {
	prefix     string
	sign       rune
	digits     string
	hasDecimal bool
	remainder  string
}

func fillNumber(sp *formatSpec, p numberParts, sep int) (string, error) {
	var sign rune
	switch sp.sign {
	case '+':
		sign = '+'
		if p.sign == '-' {
			sign = '-'
		}
	case ' ':
		sign = ' '
		if p.sign == '-' {
			sign = '-'
		}
	default:
		if p.sign == '-' {
			sign = '-'
		}
	}
	nonDigit := len(p.prefix) + utf8.RuneCountInString(p.remainder)
	if sign != 0 {
		nonDigit++
	}
	if p.hasDecimal {
		nonDigit++
	}
	minWidth := 0
	if sp.fill == '0' && sp.align == '=' {
		minWidth = sp.width - nonDigit
	}
	if minWidth > maxOutput || sp.width > maxOutput {
		return "", pyErr("MemoryError", "")
	}
	grouped := ""
	if p.digits != "" {
		grouped = groupDigits(p.digits, minWidth, sep)
	}
	var lpad, spad, rpad int
	if pad := sp.width - (nonDigit + len(grouped)); pad > 0 {
		switch sp.align {
		case '<':
			rpad = pad
		case '^':
			lpad = pad / 2
			rpad = pad - lpad
		case '=':
			spad = pad
		case '>':
			lpad = pad
		}
	}
	fill := string(sp.fill)
	var b strings.Builder
	b.WriteString(strings.Repeat(fill, lpad))
	if sign != 0 {
		b.WriteRune(sign)
	}
	b.WriteString(p.prefix)
	b.WriteString(strings.Repeat(fill, spad))
	b.WriteString(grouped)
	if p.hasDecimal {
		b.WriteByte('.')
	}
	b.WriteString(p.remainder)
	b.WriteString(strings.Repeat(fill, rpad))
	return b.String(), nil
}

// groupDigits inserts separators into ASCII digits from the right and zero-pads them to minWidth.
func groupDigits(digits string, minWidth, sep int) string {
	group, sepStr := 0, ""
	switch sep {
	case sepComma:
		group, sepStr = 3, ","
	case sepUnder:
		group, sepStr = 3, "_"
	case sepUnderFour:
		group, sepStr = 4, "_"
	}
	minWidth = max(0, minWidth)
	remaining, pos := len(digits), len(digits)
	var pieces []string
	piece := func(l int, withSep bool) {
		zeros := max(0, l-remaining)
		chars := max(0, min(remaining, l))
		s := strings.Repeat("0", zeros) + digits[pos-chars:pos]
		if withSep {
			s += sepStr
		}
		pieces = append(pieces, s)
		pos -= chars
		remaining -= chars
	}
	useSep := false
	if group > 0 {
		for {
			l := min(group, max(remaining, minWidth, 1))
			piece(l, useSep)
			useSep = true
			minWidth -= l
			if remaining <= 0 && minWidth <= 0 {
				return joinReversed(pieces)
			}
			minWidth -= len(sepStr)
		}
	}
	piece(max(remaining, minWidth, 1), useSep)
	return joinReversed(pieces)
}

func joinReversed(pieces []string) string {
	var b strings.Builder
	for i := len(pieces) - 1; i >= 0; i-- {
		b.WriteString(pieces[i])
	}
	return b.String()
}

func formatFloat(x float64, sp *formatSpec) (string, error) {
	if sp.precision > math.MaxInt32 {
		return "", valueError("precision too big")
	}
	prec, defPrec := sp.precision, 6
	typ := sp.typ
	addDot0 := false
	if typ == 0 {
		addDot0 = true
		typ = 'r'
		defPrec = 0
	}
	if typ == 'n' {
		typ = 'g'
	}
	pct := false
	if typ == '%' {
		typ = 'f'
		x *= 100
		pct = true
	}
	if prec < 0 {
		prec = defPrec
	} else if typ == 'r' {
		typ = 'g'
	}
	if prec > maxOutput || sp.width > maxOutput {
		return "", pyErr("MemoryError", "")
	}
	buf := doubleToString(x, byte(typ), prec, sp.alternate, addDot0, sp.noNeg0)
	if pct {
		buf += "%"
	}
	if sp.sign != '+' && sp.sign != ' ' && sp.width == -1 && sp.typ != 'n' && sp.sep == sepNone {
		return buf, nil
	}
	var p numberParts
	if buf[0] == '-' {
		p.sign = '-'
		buf = buf[1:]
	}
	i := 0
	for i < len(buf) && buf[i] >= '0' && buf[i] <= '9' {
		i++
	}
	p.digits, p.remainder = buf[:i], buf[i:]
	if p.remainder != "" && p.remainder[0] == '.' {
		p.hasDecimal = true
		p.remainder = p.remainder[1:]
	}
	sep := sp.sep
	if sp.typ == 'n' {
		sep = sepNone
	}
	return fillNumber(sp, p, sep)
}
