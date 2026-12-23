package media

import (
	"image"
	"math"
)

// filter is a resampling filter of Pillow, whose results these functions repeat to the bit.
type filter struct {
	support float64
	weight  func(x float64) float64
}

var bicubic = filter{2, func(x float64) float64 {
	const a = -0.5
	x = math.Abs(x)
	switch {
	case x < 1:
		return float64(float64(float64((a+2)*x)-(a+3))*x)*x + 1
	case x < 2:
		return float64((float64((float64((x-5)*x)+8)*x) - 4) * a)
	}
	return 0
}}

var lanczos = filter{3, func(x float64) float64 {
	if x < -3 || x >= 3 {
		return 0
	}
	return sinc(x) * sinc(x/3)
}}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	x *= math.Pi
	return math.Sin(x) / x
}

const precision = 32 - 8 - 2

type window struct {
	from  int
	coeff []int32
}

// windows are the weights of the source pixels every target pixel is made of; the source spans size.
func (f filter) windows(pixels int, size float64, target int) []window {
	scale := size / float64(target)
	wide := max(scale, 1)
	support := f.support * wide
	out := make([]window, target)
	for i := range out {
		center := float64((float64(i) + 0.5) * scale)
		from := max(0, int(center-support+0.5))
		to := min(pixels, int(center+support+0.5))
		weights := make([]float64, to-from)
		sum := 0.0
		for x := range weights {
			weights[x] = f.weight(float64((float64(x+from) - center + 0.5) * (1 / wide)))
			sum += weights[x]
		}
		coeff := make([]int32, len(weights))
		for x, w := range weights {
			if sum != 0 {
				w /= sum
			}
			coeff[x] = int32(math.Copysign(0.5, w) + float64(w*(1<<precision)))
		}
		out[i] = window{from, coeff}
	}
	return out
}

func clip8(v int32) uint8 { return uint8(min(max(v>>precision, 0), 255)) } //nolint:gosec // within a byte

// resample scales an opaque picture whose content spans width by height, which may end inside its last pixels.
func resample(src *image.NRGBA, width, height float64, w, h int, f filter) *image.NRGBA {
	b := src.Bounds()
	across := func() {
		if w != b.Dx() || width != float64(w) {
			src = horizontal(src, f.windows(b.Dx(), width, w))
		}
	}
	// Pillow changes the order for a picture that loses much height; the rounding depends on it.
	flat := b.Dy()-h > max(0, 2*(b.Dx()-w))
	if !flat {
		across()
	}
	if h != b.Dy() || height != float64(h) {
		src = vertical(src, f.windows(b.Dy(), height, h))
	}
	if flat {
		across()
	}
	return src
}

func horizontal(src *image.NRGBA, cols []window) *image.NRGBA {
	h := src.Bounds().Dy()
	out := image.NewNRGBA(image.Rect(0, 0, len(cols), h))
	for y := range h {
		in, to := src.Pix[y*src.Stride:], out.Pix[y*out.Stride:]
		for x, c := range cols {
			var r, g, b int32 = 1 << (precision - 1), 1 << (precision - 1), 1 << (precision - 1)
			p := in[4*c.from:]
			for i, k := range c.coeff {
				q := p[4*i : 4*i+3 : 4*i+3]
				r += int32(q[0]) * k
				g += int32(q[1]) * k
				b += int32(q[2]) * k
			}
			t := to[4*x : 4*x+4 : 4*x+4]
			t[0], t[1], t[2], t[3] = clip8(r), clip8(g), clip8(b), 0xff
		}
	}
	return out
}

func vertical(src *image.NRGBA, rows []window) *image.NRGBA {
	w := src.Bounds().Dx()
	out := image.NewNRGBA(image.Rect(0, 0, w, len(rows)))
	sums := make([]int32, 4*w)
	for y, c := range rows {
		for i := range sums {
			sums[i] = 1 << (precision - 1)
		}
		for i, k := range c.coeff {
			for x, v := range src.Pix[(c.from+i)*src.Stride:][:len(sums)] {
				sums[x] += int32(v) * k
			}
		}
		to := out.Pix[y*out.Stride:][:len(sums)]
		for x, v := range sums {
			to[x] = clip8(v)
		}
		for x := 3; x < len(to); x += 4 {
			to[x] = 0xff
		}
	}
	return out
}

// reduce averages blocks of fx by fy pixels.
func reduce(src *image.NRGBA, fx, fy int) *image.NRGBA {
	b := src.Bounds()
	w, h := (b.Dx()+fx-1)/fx, (b.Dy()+fy-1)/fy
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		rows := min(fy, b.Dy()-y*fy)
		for x := range w {
			cols := min(fx, b.Dx()-x*fx)
			n := uint32(rows * cols) //nolint:gosec // a block of a picture
			sum := [3]uint32{n / 2, n / 2, n / 2}
			for j := range rows {
				p := src.Pix[(y*fy+j)*src.Stride+4*x*fx:][:4*cols]
				for i := 0; i < len(p); i += 4 {
					sum[0] += uint32(p[i])
					sum[1] += uint32(p[i+1])
					sum[2] += uint32(p[i+2])
				}
			}
			// Pillow divides by a multiplier it takes from a float32.
			by := uint32(float32(1<<32) / float32(256*n))
			t := out.Pix[y*out.Stride+4*x:]
			for i, s := range sum {
				t[i] = uint8(s * by >> 24) //nolint:gosec // the upper byte
			}
			t[3] = 0xff
		}
	}
	return out
}

// thumbnailSize is the size with the aspect of w by h inside a square of side.
func thumbnailSize(w, h, side int) (int, int) {
	if w <= side && h <= side {
		return w, h
	}
	aspect := float64(w) / float64(h)
	nearest := func(v float64, distance func(n float64) float64) int {
		n := math.Floor(v)
		if c := math.Ceil(v); distance(c) < distance(n) {
			n = c
		}
		return max(int(n), 1)
	}
	s := float64(side)
	if aspect <= 1 {
		return nearest(s*aspect, func(n float64) float64 { return math.Abs(aspect - n/s) }), side
	}
	return side, nearest(s/aspect, func(n float64) float64 {
		if n == 0 {
			return 0
		}
		return math.Abs(aspect - s/n)
	})
}

// thumbnail fits an opaque picture into a square of side as Pillow's thumbnail does: bicubic, after an
// average over whole blocks when it is much larger.
func thumbnail(src *image.NRGBA, side int) *image.NRGBA {
	b := src.Bounds()
	w, h := thumbnailSize(b.Dx(), b.Dy(), side)
	if w == b.Dx() && h == b.Dy() {
		return src
	}
	width, height := float64(b.Dx()), float64(b.Dy())
	fx, fy := max(1, int(width/float64(w)/2)), max(1, int(height/float64(h)/2))
	if fx > 1 || fy > 1 {
		src = reduce(src, fx, fy)
		// Pillow keeps these two as float32.
		width, height = float64(float32(width/float64(fx))), float64(float32(height/float64(fy)))
	}
	return resample(src, width, height, w, h, bicubic)
}
