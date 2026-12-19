package observationtree

import (
	"math"
	"math/big"
)

// The float operations below reproduce numpy's evaluation order. Products are wrapped in
// float64() so the compiler cannot fuse them into an FMA.

// features is a sparse TF-IDF matrix over entities: one entry per (observation, entity), in
// observation order and, within an observation, in vocabulary order; rows are L2-normalised.
type features struct {
	rows, cols []int
	vals       []float64
	vocab      []string
	n          int
}

func (f *features) subset(members []int) *features {
	remap := make([]int, f.n)
	for i := range remap {
		remap[i] = -1
	}
	for j, m := range members {
		remap[m] = j
	}
	out := &features{vocab: f.vocab, n: len(members)}
	for i, r := range f.rows {
		if remap[r] >= 0 {
			out.rows = append(out.rows, remap[r])
			out.cols = append(out.cols, f.cols[i])
			out.vals = append(out.vals, f.vals[i])
		}
	}
	return out
}

// partition is subset(members with label c) for every label c < k, in one pass.
func (f *features) partition(labels []int, k int) []*features {
	local := make([]int, f.n)
	parts := make([]*features, k)
	for c := range parts {
		parts[c] = &features{vocab: f.vocab}
	}
	for r, l := range labels {
		local[r] = parts[l].n
		parts[l].n++
	}
	for i, r := range f.rows {
		p := parts[labels[r]]
		p.rows = append(p.rows, local[r])
		p.cols = append(p.cols, f.cols[i])
		p.vals = append(p.vals, f.vals[i])
	}
	return parts
}

func (b *builder) reweighted(f *features) *features {
	df := make([]int, len(f.vocab))
	for _, c := range f.cols {
		df[c]++
	}
	vals := make([]float64, len(f.vals))
	for i, v := range f.vals {
		vals[i] = float64(v * b.log(float64(f.n)/float64(max(df[f.cols[i]], 1))))
	}
	norms := make([]float64, f.n)
	for i, v := range vals {
		norms[f.rows[i]] += float64(v * v)
	}
	for r := range norms {
		norms[r] = math.Sqrt(norms[r])
	}
	for i := range vals {
		nm := norms[f.rows[i]]
		if nm == 0 {
			nm = 1
		}
		vals[i] /= nm
	}
	return &features{rows: f.rows, cols: f.cols, vals: vals, vocab: f.vocab, n: f.n}
}

func (f *features) rowSums() []float64 {
	out := make([]float64, f.n)
	for i, v := range f.vals {
		out[f.rows[i]] += v
	}
	return out
}

// roundNP9 is round(numpy.float64, 9): x * 1e9, rounded half to even, / 1e9.
func roundNP9(x float64) float64 { return math.RoundToEven(float64(x*1e9)) / 1e9 }

// crLog is a correctly rounded natural log, which is what the reference's libm returns for
// these arguments in practice (Go's math.Log is off by an ULP on about 7% of n/df ratios).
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
	z := newBF().Quo(newBF().Sub(m, one), newBF().Add(m, one))
	r := atanhSeries(z, logPrec)
	r.Mul(r, bf(2))
	r.Add(r, newBF().Mul(ln2, new(big.Float).SetInt64(int64(e))))
	f, _ := r.Float64()
	return f
}

const logPrec = 128

var ln2 = func() *big.Float {
	third := new(big.Float).SetPrec(logPrec+32).Quo(big.NewFloat(1), big.NewFloat(3))
	return newBF().Mul(big.NewFloat(2), atanhSeries(third, logPrec+32))
}()

func newBF() *big.Float { return new(big.Float).SetPrec(logPrec) }

func bf(x float64) *big.Float { return newBF().SetFloat64(x) }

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
