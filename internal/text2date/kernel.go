package text2date

import "unsafe"

// lanes is how many outputs one kernel call computes.
const lanes = 64

// panels is a k × n weight matrix cut into blocks of lanes outputs, each block stored input by
// input; the last block is padded with zeros.
type panels struct {
	w    []float32
	k, n int
}

func newPanels(k, n int) panels {
	return panels{w: make([]float32, panelSize(k, n)), k: k, n: n}
}

func panelSize(k, n int) int { return (n + lanes - 1) / lanes * lanes * k }

// at is the weight of input i for output j.
func (p *panels) at(i, j int) *float32 { return &p.w[(j/lanes*p.k+i)*lanes+j%lanes] }

// kernelGo adds x[i]*w[i*lanes+j] to out[j] for each i < k, in i order. The SIMD
// kernels use fused multiply-add, so their last bits differ from these.
func kernelGo(out *[lanes]float32, x, w *float32, k int) {
	xs, ws := unsafe.Slice(x, k), unsafe.Slice(w, k*lanes)
	for j := 0; j < lanes; j += 4 {
		s0, s1, s2, s3 := out[j], out[j+1], out[j+2], out[j+3]
		for i, v := range xs {
			r := ws[i*lanes+j : i*lanes+j+4 : i*lanes+j+4]
			s0 += float32(v * r[0])
			s1 += float32(v * r[1])
			s2 += float32(v * r[2])
			s3 += float32(v * r[3])
		}
		out[j], out[j+1], out[j+2], out[j+3] = s0, s1, s2, s3
	}
}

// depth is how many inputs matmul takes at a time when it has several rows, so that the piece of a
// block it reuses for every row stays in a 32 KB L1 cache. It does not change the order of the sums.
const depth = 128

// matmul sets out (rows × n) to x (rows × k) @ p.
func matmul(out, x []float32, rows int, p *panels) {
	k, n := p.k, p.n
	x, out = x[:rows*k], out[:rows*n]
	clear(out)
	step := depth
	if rows == 1 {
		step = k
	}
	var tail [lanes]float32
	for b := 0; b*lanes < n; b++ {
		for i := 0; i < k; i += step {
			w, kc := &p.w[(b*k+i)*lanes], min(step, k-i)
			for t := range rows {
				o := out[t*n+b*lanes : (t+1)*n]
				if len(o) >= lanes {
					kernel((*[lanes]float32)(o), &x[t*k+i], w, kc)
					continue
				}
				copy(tail[:], o)
				kernel(&tail, &x[t*k+i], w, kc)
				copy(o, tail[:])
			}
		}
	}
}
