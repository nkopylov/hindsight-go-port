//go:build oracle

package decision

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
)

func testImage(r *rand.Rand) []byte {
	sides := []int{100, 280, 300, 1568, 1600}
	img := image.NewGray(image.Rect(0, 0, sides[r.IntN(len(sides))], sides[r.IntN(len(sides))]))
	var b bytes.Buffer
	switch r.IntN(5) {
	case 0:
		return []byte("no picture")
	case 1, 2:
		_ = png.Encode(&b, img)
	default:
		_ = jpeg.Encode(&b, img, nil)
	}
	return b.Bytes()
}
