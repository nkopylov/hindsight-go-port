package media

import "image"

// jpegColors converts as libjpeg does: chroma halved in one or both directions is interpolated.
func jpegColors(m *image.YCbCr) *image.NRGBA {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	fx, fy := 1, 1
	switch m.SubsampleRatio {
	case image.YCbCrSubsampleRatio422:
		fx = 2
	case image.YCbCrSubsampleRatio420:
		fx, fy = 2, 2
	case image.YCbCrSubsampleRatio440:
		fy = 2
	case image.YCbCrSubsampleRatio411:
		fx = 4
	case image.YCbCrSubsampleRatio410:
		fx, fy = 4, 2
	}
	cw, ch := (w+fx-1)/fx, (h+fy-1)/fy
	smooth := fx == 1 || fx == 2 && cw > 2
	planes := [2][]uint8{m.Cb, m.Cr}
	rows := [2][]int32{make([]int32, cw*fx), make([]int32, cw*fx)}
	sums := make([]int32, cw)
	for y := range h {
		for i, plane := range planes {
			near := plane[y/fy*m.CStride:][:cw]
			row := rows[i]
			if fx == 1 && fy == 1 || !smooth || fx == 4 {
				for x := range row {
					row[x] = int32(near[x/fx])
				}
				continue
			}
			weight := int32(1)
			if fy == 2 {
				other := y/2 - 1 + 2*(y&1)
				far := plane[min(max(other, 0), ch-1)*m.CStride:][:cw]
				for x := range sums {
					sums[x] = 3*int32(near[x]) + int32(far[x])
				}
				weight = 4
			} else {
				for x := range sums {
					sums[x] = int32(near[x])
				}
			}
			if fx == 1 {
				for x, s := range sums {
					row[x] = (s + 1 + int32(y&1)) >> 2 //nolint:gosec // 0 or 1
				}
				continue
			}
			// Over two halvings the roundings are 8 and 7 of 16, over one 1 and 2 of 4.
			left, right, shift := int32(1), int32(2), 2
			if weight == 4 {
				left, right, shift = 8, 7, 4
			}
			for x, s := range sums {
				before, after := sums[max(x-1, 0)], sums[min(x+1, cw-1)]
				row[2*x] = (3*s + before + left) >> shift
				row[2*x+1] = (3*s + after + right) >> shift
			}
		}
		luma, to := m.Y[y*m.YStride:][:w], out.Pix[y*out.Stride:]
		for x, l := range luma {
			yy, cb, cr := int32(l), rows[0][x]-128, rows[1][x]-128
			p := to[4*x : 4*x+4 : 4*x+4]
			p[0] = byteOf(yy + (91881*cr+1<<15)>>16)
			p[1] = byteOf(yy + (-22554*cb-46802*cr+1<<15)>>16)
			p[2] = byteOf(yy + (116130*cb+1<<15)>>16)
			p[3] = 0xff
		}
	}
	return out
}

func byteOf(v int32) uint8 { return uint8(min(max(v, 0), 255)) } //nolint:gosec // within a byte

// webpColors converts as libwebp does: the limited range of BT.601, chroma interpolated.
func webpColors(m *image.YCbCr) *image.NRGBA {
	w, h := m.Rect.Dx(), m.Rect.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	cw, ch := (w+1)/2, (h+1)/2
	mul := func(v, by int32) int32 { return v * by >> 8 }
	sample := func(plane []uint8, x, y int) int32 {
		// a is the nearest chroma sample, b its neighbour in the row, c the one in the column.
		near, far := plane[y/2*m.CStride:], plane[min(max(y/2-1+2*(y&1), 0), ch-1)*m.CStride:]
		cx := x / 2
		ox := cx - 1 + 2*(x&1)
		if ox < 0 || ox >= cw {
			return (3*int32(near[cx]) + int32(far[cx]) + 2) >> 2
		}
		a, b, c, d := int32(near[cx]), int32(near[ox]), int32(far[cx]), int32(far[ox])
		return ((a+b+c+d+8+2*(b+c))>>3 + a) >> 1
	}
	for y := range h {
		to := out.Pix[y*out.Stride:]
		for x := range w {
			l := mul(int32(m.Y[y*m.YStride+x]), 19077)
			u, v := sample(m.Cb, x, y), sample(m.Cr, x, y)
			p := to[4*x : 4*x+4 : 4*x+4]
			p[0] = byteOf((l + mul(v, 26149) - 14234) >> 6)
			p[1] = byteOf((l - mul(u, 6419) - mul(v, 13320) + 8708) >> 6)
			p[2] = byteOf((l + mul(u, 33050) - 17685) >> 6)
			p[3] = 0xff
		}
	}
	return out
}
