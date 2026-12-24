package decision

import (
	"bytes"
	"image"
	"image/jpeg"
	"testing"
)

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
