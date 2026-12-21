package nn

//go:noescape
func kernelNEON(out *float32, outStride uintptr, x *float32, xStride uintptr, w *float32, k int)

func init() { kernel, kernelRows = kernelNEON, 4 }
