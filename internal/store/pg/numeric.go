package pg

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// Decimal is a numeric value as str(decimal.Decimal) prints it.
type Decimal string

// pgNumeric is numeric's binary form: base-10000 digits, the weight of the first, the sign
// word and the display scale.
type pgNumeric struct {
	digits []int
	weight int
	sign   uint16
	dscale int
}

const (
	numericNeg  = 0x4000
	numericNaN  = 0xC000
	numericPInf = 0xD000
	numericNInf = 0xF000
)

func numeric(format int16, raw []byte) (Decimal, error) {
	if format == pgtype.TextFormatCode {
		return numericFromText(string(raw)).decimal(), nil
	}
	if len(raw) < 8 {
		return "", fmt.Errorf("numeric: %d bytes", len(raw))
	}
	nd := int(binary.BigEndian.Uint16(raw))
	if len(raw) < 8+2*nd {
		return "", fmt.Errorf("numeric: %d bytes for %d digits", len(raw), nd)
	}
	n := pgNumeric{weight: int(int16(binary.BigEndian.Uint16(raw[2:]))), sign: binary.BigEndian.Uint16(raw[4:]),
		dscale: int(binary.BigEndian.Uint16(raw[6:]))}
	for i := range nd {
		n.digits = append(n.digits, int(binary.BigEndian.Uint16(raw[8+2*i:])))
	}
	return n.decimal(), nil
}

// numericFromText is the binary form Postgres sends for the value it prints as text.
func numericFromText(text string) pgNumeric {
	switch text {
	case "NaN":
		return pgNumeric{sign: numericNaN}
	case "Infinity":
		return pgNumeric{sign: numericPInf}
	case "-Infinity":
		return pgNumeric{sign: numericNInf}
	}
	var n pgNumeric
	if strings.HasPrefix(text, "-") {
		n.sign, text = numericNeg, text[1:]
	}
	intPart, frac, _ := strings.Cut(text, ".")
	n.dscale = len(frac)
	intPart = strings.Repeat("0", (4-len(intPart)%4)%4) + intPart
	frac += strings.Repeat("0", (4-len(frac)%4)%4)
	all := intPart + frac
	for i := 0; i < len(all); i += 4 {
		d, _ := strconv.Atoi(all[i : i+4])
		n.digits = append(n.digits, d)
	}
	n.weight = len(intPart)/4 - 1
	for len(n.digits) > 0 && n.digits[0] == 0 {
		n.digits, n.weight = n.digits[1:], n.weight-1
	}
	for len(n.digits) > 0 && n.digits[len(n.digits)-1] == 0 {
		n.digits = n.digits[:len(n.digits)-1]
	}
	return n
}

// decimal renders the value as asyncpg's binary decoder builds its decimal.Decimal: trailing
// zero digit groups of an integer become an exponent (10000 is 1E+4).
func (n pgNumeric) decimal() Decimal {
	switch n.sign {
	case numericNaN:
		return "NaN"
	case numericPInf:
		return "Infinity"
	case numericNInf:
		return "-Infinity"
	}
	sign := ""
	if n.sign == numericNeg {
		sign = "-"
	}
	if len(n.digits) == 0 {
		return decimalStr("", "0", -n.dscale)
	}
	var b strings.Builder
	frontPadding := 0
	if n.weight >= 0 {
		b.WriteString(strconv.Itoa(n.digits[0]))
		frontPadding = 4 - b.Len()
	} else {
		fmt.Fprintf(&b, "%04d", n.digits[0])
	}
	for _, d := range n.digits[1:] {
		fmt.Fprintf(&b, "%04d", d)
	}
	digits := b.String()
	if n.dscale != 0 {
		if adj := n.dscale - (len(n.digits)-n.weight-1)*4; adj > 0 {
			digits += strings.Repeat("0", adj)
		} else {
			digits = digits[:len(digits)+adj]
		}
	}
	coef := strings.TrimLeft(digits, "0")
	if coef == "" {
		coef = "0"
	}
	return decimalStr(sign, coef, (n.weight+1)*4-frontPadding-len(digits))
}

// decimalStr is str(Decimal) of a sign, coefficient digits and exponent.
func decimalStr(sign, coef string, exp int) Decimal {
	left := exp + len(coef)
	dot := 1
	if exp <= 0 && left > -6 {
		dot = left
	}
	var s string
	switch {
	case dot <= 0:
		s = "0." + strings.Repeat("0", -dot) + coef
	case dot >= len(coef):
		s = coef + strings.Repeat("0", dot-len(coef))
	default:
		s = coef[:dot] + "." + coef[dot:]
	}
	if left != dot {
		s += fmt.Sprintf("E%+d", left-dot)
	}
	return Decimal(sign + s)
}
