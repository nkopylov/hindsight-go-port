package nn

import "golang.org/x/sys/cpu"

//go:noescape
func kernelAVX2(out *float32, outStride uintptr, x *float32, xStride uintptr, w *float32, k int)

//go:noescape
func kernelAVX512(out *float32, outStride uintptr, x *float32, xStride uintptr, w *float32, k int)

func init() {
	switch {
	case cpu.X86.HasAVX512F:
		kernel, kernelRows = kernelAVX512, 12
	case cpu.X86.HasAVX2 && cpu.X86.HasFMA:
		kernel, kernelRows = kernelAVX2, 6
	}
}
