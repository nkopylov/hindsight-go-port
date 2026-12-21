package text2date

// kernel is kernelGo in NEON.
//
//go:noescape
func kernel(out *[lanes]float32, x, w *float32, k int)
