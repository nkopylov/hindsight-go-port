package pyfmt

import (
	"math"
	"math/big"
	"strconv"
)

// FloatRepr is repr(float) and str(float): the shortest digits that round-trip.
func FloatRepr(x float64) string { return floatRepr(x) }

// Repr is repr(v) for the value types Format accepts.
func Repr(v any) (string, error) { return repr(v) }

// RoundHalfEven is round(x) without ndigits: half to even, an integral float64.
// Infinities and NaN raise OverflowError and ValueError as int() of them does.
func RoundHalfEven(x float64) (float64, error) {
	switch {
	case math.IsInf(x, 0):
		return 0, pyErr("OverflowError", "cannot convert float infinity to integer")
	case math.IsNaN(x):
		return 0, valueError("cannot convert float NaN to integer")
	}
	return math.RoundToEven(x), nil
}

const (
	roundDigitsMax = 323
	roundDigitsMin = -308
)

// RoundDigits is round(x, n): x's exact binary value rounded half to even at 10**-n, then read
// back as the nearest double.
func RoundDigits(x float64, n int) (float64, error) {
	switch {
	case math.IsInf(x, 0) || math.IsNaN(x) || n > roundDigitsMax:
		return x, nil
	case n < roundDigitsMin:
		return 0 * x, nil
	}
	r := new(big.Rat).SetFloat64(x)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(n, -n))), nil)
	if n >= 0 {
		r.Mul(r, new(big.Rat).SetInt(scale))
	} else {
		r.Quo(r, new(big.Rat).SetInt(scale))
	}
	q, rem := new(big.Int).QuoRem(r.Num(), r.Denom(), new(big.Int))
	rem.Abs(rem).Lsh(rem, 1)
	if c := rem.Cmp(r.Denom()); c > 0 || c == 0 && q.Bit(0) == 1 {
		if r.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	digits := q.String()
	if q.Sign() == 0 && math.Signbit(x) {
		digits = "-0"
	}
	v, err := strconv.ParseFloat(digits+"e"+strconv.Itoa(-n), 64)
	if err != nil && math.IsInf(v, 0) {
		return 0, pyErr("OverflowError", "rounded value too large to represent")
	}
	return v, nil
}
