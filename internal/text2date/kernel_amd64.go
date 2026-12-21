package text2date

import "golang.org/x/sys/cpu"

// kernelFMA is kernelGo in AVX with FMA3.
//
//go:noescape
func kernelFMA(out *[lanes]float32, x, w *float32, k int)

func kernel(out *[lanes]float32, x, w *float32, k int) {
	if cpu.X86.HasAVX && cpu.X86.HasFMA {
		kernelFMA(out, x, w, k)
		return
	}
	kernelGo(out, x, w, k)
}
