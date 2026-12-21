//go:build !amd64 && !arm64

package text2date

func kernel(out *[lanes]float32, x, w *float32, k int) { kernelGo(out, x, w, k) }
