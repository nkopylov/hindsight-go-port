package text2date

import (
	"math"
	"math/rand/v2"
	"testing"
)

func TestKernelMatchesGo(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, k := range []int{0, 1, 3, 64, 257, 1280} {
		x, w := make([]float32, k+1), make([]float32, k*lanes+1)
		for i := range x {
			x[i] = float32(r.NormFloat64())
		}
		for i := range w {
			w[i] = float32(r.NormFloat64())
		}
		var got [lanes]float32
		for i := range got {
			got[i] = float32(r.NormFloat64())
		}
		want := got
		kernel(&got, &x[0], &w[0], k)
		kernelGo(&want, &x[0], &w[0], k)
		for j := range got {
			if math.Abs(float64(got[j]-want[j])) > 1e-4 {
				t.Errorf("k=%d: output %d is %v, want %v", k, j, got[j], want[j])
			}
		}
	}
}

func TestMatmulShapes(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, n := range []int{1, 63, 64, 65, 200} {
		const rows, k = 3, 2*depth + 5
		p := newPanels(k, n)
		x, want := make([]float32, rows*k), make([]float32, rows*n)
		for i := range x {
			x[i] = float32(r.IntN(9) - 4)
		}
		for i := range k {
			for j := range n {
				w := float32(r.IntN(9) - 4)
				*p.at(i, j) = w
				for row := range rows {
					want[row*n+j] += x[row*k+i] * w
				}
			}
		}
		got := make([]float32, rows*n)
		matmul(got, x, rows, &p)
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("n=%d: output %d is %v, want %v", n, i, got[i], want[i])
			}
		}
	}
}
