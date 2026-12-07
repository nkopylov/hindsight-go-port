package pyfmt

import "strings"

// ReprFloatList is str(list) of floats: "[" + ", ".join(repr(x)) + "]".
func ReprFloatList(xs []float64) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range xs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(floatRepr(x))
	}
	b.WriteByte(']')
	return b.String()
}
