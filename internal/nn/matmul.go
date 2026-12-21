// Package nn is the arithmetic of the in-process models: matrix products with SIMD kernels, softmax,
// layer norm and GELU, and the safetensors reader.
package nn

import "unsafe"

const (
	lanes   = 16 // columns one kernel call computes
	maxRows = 12
	// depth is how many inputs a kernel call takes, so that its block of weights stays in a 32 KB cache.
	depth = 256
)

// kernel adds x @ w to out for kernelRows rows of k inputs and lanes outputs; the strides are in
// bytes. The kernels use fused multiply-add, so their last bits differ from kernelGo's.
var (
	kernel     = kernelGo
	kernelRows = 4
)

func kernelGo(out *float32, outStride uintptr, x *float32, xStride uintptr, w *float32, k int) {
	ws := unsafe.Slice(w, k*lanes)
	for r := range uintptr(4) {
		o := (*[lanes]float32)(unsafe.Add(unsafe.Pointer(out), r*outStride))
		for i, v := range unsafe.Slice((*float32)(unsafe.Add(unsafe.Pointer(x), r*xStride)), k) {
			for j, f := range ws[i*lanes : (i+1)*lanes] {
				o[j] += v * f
			}
		}
	}
}

// Panels is a K × N weight matrix cut into blocks of lanes outputs, each block stored input by
// input; the last block is padded with zeros.
type Panels struct {
	K, N int
	w    []float32
}

// NewPanels is a zero k × n matrix.
func NewPanels(k, n int) Panels {
	return Panels{K: k, N: n, w: make([]float32, (n+lanes-1)/lanes*lanes*k)}
}

// At is the weight of input i for output j.
func (p *Panels) At(i, j int) *float32 { return &p.w[(j/lanes*p.K+i)*lanes+j%lanes] }

// MatMul sets out (rows × N) to x (rows × K) @ p.
func MatMul(out, x []float32, rows int, p *Panels) {
	k, n := p.K, p.N
	x, out = x[:rows*k], out[:rows*n]
	clear(out)
	mr := kernelRows
	var tmpOut [maxRows * lanes]float32
	var tmpX [maxRows * depth]float32
	for i := 0; i < k; i += depth {
		kc := min(depth, k-i)
		for j := 0; j < n; j += lanes {
			w, cols := &p.w[j*k+i*lanes], min(lanes, n-j)
			t := 0
			if cols == lanes {
				for ; t+mr <= rows; t += mr {
					kernel(&out[t*n+j], uintptr(4*n), &x[t*k+i], uintptr(4*k), w, kc)
				}
			}
			for ; t < rows; t += mr {
				m := min(mr, rows-t)
				clear(tmpOut[:mr*lanes])
				xp, stride := &x[t*k+i], uintptr(4*k)
				if m < mr {
					clear(tmpX[:mr*kc])
					for r := range m {
						copy(tmpX[r*kc:(r+1)*kc], x[(t+r)*k+i:])
					}
					xp, stride = &tmpX[0], uintptr(4*kc)
				}
				kernel(&tmpOut[0], 4*lanes, xp, stride, w, kc)
				for r := range m {
					o := out[(t+r)*n+j : (t+r)*n+j+cols]
					for c := range o {
						o[c] += tmpOut[r*lanes+c]
					}
				}
			}
		}
	}
}
