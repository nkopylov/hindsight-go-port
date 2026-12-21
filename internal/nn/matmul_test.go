package nn

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

func TestKernelMatchesGo(t *testing.T) { checkKernel(t, kernel, kernelRows) }

func checkKernel(t *testing.T, kernel func(*float32, uintptr, *float32, uintptr, *float32, int), rows int) {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	fill := func(n int) []float32 {
		x := make([]float32, n)
		for i := range x {
			x[i] = float32(r.NormFloat64())
		}
		return x
	}
	for _, k := range []int{0, 1, 3, 64, 257} {
		const xs, os = 260, 19
		x, w, got := fill(maxRows*xs), fill(k*lanes+1), fill(maxRows*os)
		want := append([]float32(nil), got...)
		kernel(&got[0], 4*os, &x[0], 4*xs, &w[0], k)
		for t := 0; t < rows; t += 4 {
			kernelGo(&want[t*os], 4*os, &x[t*xs], 4*xs, &w[0], k)
		}
		for j := range rows * os {
			if math.Abs(float64(got[j]-want[j])) > 1e-4 {
				t.Errorf("k=%d: output %d is %v, want %v", k, j, got[j], want[j])
			}
		}
	}
}

func TestMatMulShapes(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, n := range []int{1, 15, 16, 17, 40} {
		for _, rows := range []int{1, 3, 4, 13, 30} {
			const k = depth + 5
			p := NewPanels(k, n)
			x, want := make([]float32, rows*k), make([]float32, rows*n)
			for i := range x {
				x[i] = float32(r.IntN(9) - 4)
			}
			for i := range k {
				for j := range n {
					w := float32(r.IntN(9) - 4)
					*p.At(i, j) = w
					for row := range rows {
						want[row*n+j] += x[row*k+i] * w
					}
				}
			}
			got := make([]float32, rows*n)
			MatMul(got, x, rows, &p)
			for i := range got {
				if got[i] != want[i] {
					t.Fatalf("%d rows, n=%d: output %d is %v, want %v", rows, n, i, got[i], want[i])
				}
			}
		}
	}
}

func BenchmarkMatMul(b *testing.B) {
	for _, c := range [][3]int{{64, 384, 1152}, {128, 384, 1152}, {256, 384, 1152}, {256, 384, 2304}, {256, 1152, 384}, {40, 384, 1152}, {1, 384, 1152}} {
		b.Run(fmt.Sprint(c), func(b *testing.B) {
			rows, k, n := c[0], c[1], c[2]
			p := NewPanels(k, n)
			x, out := make([]float32, rows*k), make([]float32, rows*n)
			for b.Loop() {
				MatMul(out, x, rows, &p)
			}
			b.ReportMetric(float64(rows*k*n)*float64(b.N)/float64(b.Elapsed().Nanoseconds()), "GMAC/s")
		})
	}
}
