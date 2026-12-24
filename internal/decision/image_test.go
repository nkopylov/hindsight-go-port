package decision

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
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

func TestProgressiveJPEGIsNotShown(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 300, 300)), nil); err != nil {
		t.Fatal(err)
	}
	p := Picture{MediaType: "image/jpeg", Data: b.Bytes()}
	if !accepts(p) {
		t.Error("a baseline JPEG is refused")
	}
	i := bytes.Index(p.Data, []byte{0xFF, 0xC0})
	p.Data[i+1] = 0xC2
	if accepts(p) {
		t.Error("a progressive JPEG is accepted")
	}
}
