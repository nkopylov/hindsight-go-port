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

// sims is the cosine similarity of every row to every centroid, [row][centroid].
func (f *features) sims(centroids [][]float64) [][]float64 {
	out := make([][]float64, f.n)
	for i := range out {
		out[i] = make([]float64, len(centroids))
	}
	for c, centre := range centroids {
		for i, v := range f.vals {
			out[f.rows[i]][c] += float64(v * centre[f.cols[i]])
		}
	}
	return out
}

func (f *features) centroids(labels []int, k int) [][]float64 {
	cent := make([][]float64, k)
	for i := range cent {
		cent[i] = make([]float64, len(f.vocab))
	}
	for i, v := range f.vals {
		cent[labels[f.rows[i]]][f.cols[i]] += v
	}
	sq := make([]float64, len(f.vocab))
	for _, row := range cent {
		for j, x := range row {
			sq[j] = float64(x * x)
		}
		nm := math.Sqrt(0 + pairwiseSum(sq))
		if nm == 0 {
			nm = 1
		}
		for j := range row {
			row[j] /= nm
		}
	}
	return cent
}

func (f *features) rowSums() []float64 {
	out := make([]float64, f.n)
	for i, v := range f.vals {
		out[f.rows[i]] += v
	}
	return out
}

// pairwiseSum is numpy's pairwise summation of a contiguous float64 run.
func pairwiseSum(a []float64) float64 {
	n := len(a)
	switch {
	case n < 8:
		res := 0.0
		for _, x := range a {
			res += x
		}
		return res
	case n <= 128:
		var r [8]float64
		copy(r[:], a[:8])
		i := 8
		for ; i < n-n%8; i += 8 {
			for j := range r {
				r[j] += a[i+j]
			}
		}
		res := ((r[0] + r[1]) + (r[2] + r[3])) + ((r[4] + r[5]) + (r[6] + r[7]))
		for ; i < n; i++ {
			res += a[i]
		}
		return res
	default:
		n2 := n / 2
		n2 -= n2 % 8
		return pairwiseSum(a[:n2]) + pairwiseSum(a[n2:])
	}
}

// argmax is the index of the first maximum.
func argmax(xs []float64) (int, float64) {
	best := 0
	for i, x := range xs {
		if x > xs[best] {
			best = i
		}
	}
	return best, xs[best]
}

// roundNP9 is round(numpy.float64, 9): x * 1e9, rounded half to even, / 1e9.
func roundNP9(x float64) float64 { return math.RoundToEven(float64(x*1e9)) / 1e9 }

// argsortNP is numpy.argsort(v) with the default kind: introsort (quicksort, insertion sort
// under 16, heapsort past the depth limit), which is not stable.
func argsortNP(v []float64) []int {
	num := len(v)
	t := make([]int, num)
	for i := range t {
		t[i] = i
	}
	if num <= 1 {
		return t
	}
	less := func(a, b float64) bool { return a < b || (b != b && a == a) }
	pl, pr := 0, num-1
	var stack, depth []int
	cdepth := 0
	for m := num; m > 1; m >>= 1 {
		cdepth++
	}
	cdepth *= 2
	for {
		if cdepth < 0 {
			aheapsort(v, t[pl:pr+1], less)
		} else {
			for pr-pl > 15 {
				pm := pl + (pr-pl)>>1
				if less(v[t[pm]], v[t[pl]]) {
					t[pm], t[pl] = t[pl], t[pm]
				}
				if less(v[t[pr]], v[t[pm]]) {
					t[pr], t[pm] = t[pm], t[pr]
				}
				if less(v[t[pm]], v[t[pl]]) {
					t[pm], t[pl] = t[pl], t[pm]
				}
				vp := v[t[pm]]
				pi, pj := pl, pr-1
				t[pm], t[pj] = t[pj], t[pm]
				for {
					pi++
					for less(v[t[pi]], vp) {
						pi++
					}
					pj--
					for less(vp, v[t[pj]]) {
						pj--
					}
					if pi >= pj {
						break
					}
					t[pi], t[pj] = t[pj], t[pi]
				}
				pk := pr - 1
				t[pi], t[pk] = t[pk], t[pi]
				if pi-pl < pr-pi {
					stack = append(stack, pi+1, pr)
					pr = pi - 1
				} else {
					stack = append(stack, pl, pi-1)
					pl = pi + 1
				}
				cdepth--
				depth = append(depth, cdepth)
			}
			for pi := pl + 1; pi <= pr; pi++ {
				vi := t[pi]
				vv := v[vi]
				pj := pi
				for pj > pl && less(vv, v[t[pj-1]]) {
					t[pj] = t[pj-1]
					pj--
				}
				t[pj] = vi
			}
		}
		if len(stack) == 0 {
			return t
		}
		pl, pr = stack[len(stack)-2], stack[len(stack)-1]
		stack = stack[:len(stack)-2]
		cdepth = depth[len(depth)-1]
		depth = depth[:len(depth)-1]
	}
}

func aheapsort(v []float64, t []int, less func(a, b float64) bool) {
	n := len(t)
	a := func(k int) int { return t[k-1] }
	set := func(k, x int) { t[k-1] = x }
	sift := func(tmp, i, n int) {
		for j := i << 1; j <= n; {
			if j < n && less(v[a(j)], v[a(j+1)]) {
				j++
			}
			if !less(v[tmp], v[a(j)]) {
				break
			}
			set(i, a(j))
			i = j
			j += j
		}
		set(i, tmp)
	}
	for l := n >> 1; l > 0; l-- {
		sift(a(l), l, n)
	}
	for n > 1 {
		tmp := a(n)
		set(n, a(1))
		n--
		sift(tmp, 1, n)
	}
}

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
