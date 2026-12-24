package scoring

import (
	"math"
	"math/big"
	"sync/atomic"
)

// Correctly rounded log, pow and exp, as the reference's libm gives them in practice; Go's math
// versions are off by an ULP on about 1% of inputs.

const libmPrec = 128

var ln2 = func() *big.Float {
	third := new(big.Float).SetPrec(libmPrec+32).Quo(big.NewFloat(1), big.NewFloat(3))
	return new(big.Float).SetPrec(libmPrec).Mul(big.NewFloat(2), atanhSeries(third, libmPrec+32))
}()

func bf(x float64) *big.Float { return new(big.Float).SetPrec(libmPrec).SetFloat64(x) }

// atanhSeries sums z + z^3/3 + z^5/5 + ... for |z| < 1/2 to prec bits.
func atanhSeries(z *big.Float, prec uint) *big.Float {
	z2 := new(big.Float).SetPrec(prec).Mul(z, z)
	sum := new(big.Float).SetPrec(prec).Set(z)
	pow := new(big.Float).SetPrec(prec).Set(z)
	term := new(big.Float).SetPrec(prec)
	for k := int64(3); ; k += 2 {
		pow.Mul(pow, z2)
		term.Quo(pow, new(big.Float).SetInt64(k))
		if term.Sign() == 0 || term.MantExp(nil)-sum.MantExp(nil) < -int(prec)-4 {
			return sum
		}
		sum.Add(sum, term)
	}
}

// smallLogs holds the logarithms of small whole numbers, which is what proof counts are.
var smallLogs [256]atomic.Uint64

func crLogInt(n int64) float64 {
	if n < 2 || n >= int64(len(smallLogs)) {
		return crLog(float64(n))
	}
	if bits := smallLogs[n].Load(); bits != 0 {
		return math.Float64frombits(bits)
	}
	v := crLog(float64(n))
	smallLogs[n].Store(math.Float64bits(v))
	return v
}

// crLog is math.log for a finite x > 0, correctly rounded.
func crLog(x float64) float64 {
	if !(x > 0) || math.IsInf(x, 1) {
		return math.Log(x)
	}
	frac, e := math.Frexp(x)
	if frac < math.Sqrt2/2 {
		frac, e = frac*2, e-1
	}
	m := bf(frac)
	one := bf(1)
	z := new(big.Float).SetPrec(libmPrec).Quo(new(big.Float).SetPrec(libmPrec).Sub(m, one), new(big.Float).SetPrec(libmPrec).Add(m, one))
	r := atanhSeries(z, libmPrec)
	r.Mul(r, bf(2))
	r.Add(r, new(big.Float).SetPrec(libmPrec).Mul(ln2, new(big.Float).SetInt64(int64(e))))
	f, _ := r.Float64()
	return f
}

// expSmall is e**a for |a| < 1 to libmPrec bits.
func expSmall(a *big.Float) *big.Float {
	sum := bf(1)
	term := bf(1)
	for k := int64(1); ; k++ {
		term.Mul(term, a)
		term.Quo(term, new(big.Float).SetInt64(k))
		if term.Sign() == 0 || term.MantExp(nil) < -libmPrec-4 {
			return sum
		}
		sum.Add(sum, term)
	}
}

// crPowHalf is 0.5 ** y for y > 0, correctly rounded: 2**-n * e**(-f*ln2) with y = n + f.
func crPowHalf(y float64) float64 {
	if !(y > 0) || math.IsInf(y, 1) || y > 1100 {
		return math.Pow(0.5, y)
	}
	n := math.Floor(y)
	f := bf(y - n)
	if f.Sign() == 0 {
		return math.Ldexp(1, -int(n))
	}
	r := expSmall(new(big.Float).SetPrec(libmPrec).Neg(new(big.Float).SetPrec(libmPrec).Mul(f, ln2)))
	r.SetMantExp(r, -int(n))
	v, _ := r.Float64()
	return v
}

// crExp is math.exp, correctly rounded.
func crExp(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || x > 710 || x < -746 {
		return math.Exp(x)
	}
	k := math.Round(x / math.Ln2)
	r := new(big.Float).SetPrec(libmPrec).Sub(bf(x), new(big.Float).SetPrec(libmPrec).Mul(ln2, bf(k)))
	e := expSmall(r)
	e.SetMantExp(e, int(k))
	v, _ := e.Float64()
	return v
}
