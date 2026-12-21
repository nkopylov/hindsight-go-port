package nn

import "math"

// ln2 / 64, split so that k times the high part is exact.
const (
	expStep     = 64 / math.Ln2
	expStepHi   = 0.0108032226562500
	expStepLo   = math.Ln2/64 - expStepHi
	expSmallest = -87.0
)

var expTable = func() (t [64]float32) {
	for i := range t {
		t[i] = float32(math.Exp2(float64(i) / 64))
	}
	return t
}()

// exp is e^x for x <= 0, 0 below -87.
func exp(x float32) float32 {
	if !(x > expSmallest) {
		if x != x {
			return x
		}
		return 0
	}
	k := int32(x*float32(expStep) - 0.5)
	r := (x - float32(k)*float32(expStepHi)) - float32(k)*float32(expStepLo)
	e := expTable[k&63] * (1 + r*(1+r*(0.5+r*(1.0/6))))
	return math.Float32frombits(uint32(int32(math.Float32bits(e)) + k>>6<<23))
}

// Softmax is softmax of a in place.
func Softmax(a []float32) {
	m := a[0]
	for _, v := range a[1:] {
		m = max(m, v)
	}
	var sum float32
	for i, v := range a {
		e := exp(v - m)
		a[i] = e
		sum += e
	}
	inv := 1 / sum
	for i := range a {
		a[i] *= inv
	}
}

// LayerNorm normalizes x, then scales by g and adds b; a nil b adds nothing.
func LayerNorm(x, g, b []float32, eps float32) {
	n := float32(len(x))
	var s0, s1, s2, s3 float32
	for i := 0; i+4 <= len(x); i += 4 {
		s0 += x[i]
		s1 += x[i+1]
		s2 += x[i+2]
		s3 += x[i+3]
	}
	mean := (s0 + s1 + s2 + s3) / n
	s0, s1, s2, s3 = 0, 0, 0, 0
	for i := 0; i+4 <= len(x); i += 4 {
		d0, d1, d2, d3 := x[i]-mean, x[i+1]-mean, x[i+2]-mean, x[i+3]-mean
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	inv := 1 / float32(math.Sqrt(float64((s0+s1+s2+s3)/n+eps)))
	g = g[:len(x)]
	if b == nil {
		for i, v := range x {
			x[i] = (v - mean) * inv * g[i]
		}
		return
	}
	b = b[:len(x)]
	for i, v := range x {
		x[i] = (v-mean)*inv*g[i] + b[i]
	}
}

const (
	activationRange = 8
	activationSteps = 1024 // per unit
)

// Activation is a tabulated function that is 0 below -8 and x above 8, linear between the steps.
type Activation [2*activationRange*activationSteps + 2]float32

func newActivation(f func(float64) float64) *Activation {
	var t Activation
	for i := range t {
		t[i] = float32(f(float64(i)/activationSteps - activationRange))
	}
	return &t
}

// GELU is x·Φ(x); GELUTanh is its tanh approximation.
var (
	GELU     = newActivation(func(x float64) float64 { return x * 0.5 * math.Erfc(-x/math.Sqrt2) })
	GELUTanh = newActivation(func(x float64) float64 {
		return 0.5 * x * (1 + math.Tanh(math.Sqrt(2/math.Pi)*(x+0.044715*x*x*x)))
	})
)

// Apply replaces each x by f(x).
func (t *Activation) Apply(xs []float32) {
	for i, x := range xs {
		switch {
		case x <= -activationRange:
			xs[i] = 0
		case x < activationRange:
			const zero = activationRange * activationSteps
			p := x * activationSteps
			at := int32(p + zero)
			lo, hi := t[at], t[at+1]
			xs[i] = lo + (hi-lo)*(p-float32(at-zero))
		}
	}
}
