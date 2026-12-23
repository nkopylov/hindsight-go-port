package media

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

const (
	maxImageSide = 3072
	minImageSide = 256
	// JudgeSide is the longest side of the picture a reranker judges a hit by.
	JudgeSide = 1024
)

type pngBuffers struct{ sync.Pool }

func (p *pngBuffers) Get() *png.EncoderBuffer {
	b, _ := p.Pool.Get().(*png.EncoderBuffer)
	return b
}

func (p *pngBuffers) Put(b *png.EncoderBuffer) { p.Pool.Put(b) }

var pngEncoder = png.Encoder{BufferPool: &pngBuffers{}}

func encodePNG(img *image.NRGBA) ([]byte, error) {
	var b bytes.Buffer
	err := pngEncoder.Encode(&b, img)
	return b.Bytes(), err
}

func encodeJPEG(img *image.NRGBA) ([]byte, error) {
	var b bytes.Buffer
	// The pixels are opaque, and the encoder is much faster for this type.
	err := jpeg.Encode(&b, &image.RGBA{Pix: img.Pix, Stride: img.Stride, Rect: img.Rect}, &jpeg.Options{Quality: 85})
	return b.Bytes(), err
}

// SplitImage is the picture of an image file, at most maxMegapixels large: the file itself when an
// embedder can take it, else a PNG. A small or transparent one is enlarged, on a contrasting background.
func SplitImage(src Source, maxMegapixels int) ([]kb.Draft, error) {
	r, err := src.open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.close() }()
	p, err := decodeImage(r, maxMegapixels)
	if err != nil {
		var refused *kb.MediaError
		if errors.As(err, &refused) {
			return nil, err
		}
		return nil, errorf("unreadable image: %s", err)
	}
	page := 1
	draft := func(data []byte, mime string) []kb.Draft {
		return []kb.Draft{{Modality: kb.Image, Data: data, MIME: mime, Page: &page}}
	}
	w, h := p.Rect.Dx(), p.Rect.Dy()
	img := p.NRGBA
	switch short := min(w, h); {
	case p.transparent || short < minImageSide:
		if short < minImageSide {
			by := (minImageSide + short - 1) / short
			if err := checkPixels(w*by, h*by, max(maxMegapixels, 1)); err != nil {
				return nil, err
			}
			img = enlarge(img, by)
		}
		flatten(img, contrastingBackground(img))
	case p.mime != "" && max(w, h) <= maxImageSide:
		data, err := src.bytes()
		if err != nil {
			return nil, err
		}
		return draft(data, p.mime), nil
	default:
		opaque(img)
	}
	data, err := encodePNG(thumbnail(img, maxImageSide))
	if err != nil {
		return nil, err
	}
	return draft(data, "image/png"), nil
}

func opaque(img *image.NRGBA) {
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}
}

func enlarge(img *image.NRGBA, by int) *image.NRGBA {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	out := image.NewNRGBA(image.Rect(0, 0, w*by, h*by))
	for y := range h {
		row := out.Pix[y*by*out.Stride:][:out.Stride]
		for x := range w * by {
			copy(row[4*x:4*x+4], img.Pix[y*img.Stride+x/by*4:])
		}
		for i := 1; i < by; i++ {
			copy(out.Pix[(y*by+i)*out.Stride:], row)
		}
	}
	return out
}

// contrastingBackground is dark behind a light picture and light behind a dark one.
func contrastingBackground(img *image.NRGBA) uint8 {
	sum, n := 0.0, 0
	for i := 0; i < len(img.Pix); i += 4 {
		if p := img.Pix[i : i+4 : i+4]; p[3] > 127 {
			sum += float64(0.299*float64(p[0])) + float64(0.587*float64(p[1])) + float64(0.114*float64(p[2]))
			n++
		}
	}
	switch {
	case n == 0:
		return 128
	case sum/float64(n) > 128:
		return 32
	}
	return 224
}

// flatten puts a picture on a background of one grey, rounding as Pillow's alpha_composite.
func flatten(img *image.NRGBA, grey uint8) {
	for i := 0; i < len(img.Pix); i += 4 {
		p := img.Pix[i : i+4 : i+4]
		a := uint32(p[3])
		for j := range 3 {
			v := (uint32(p[j])*a+uint32(grey)*(255-a))<<7 + 0x80<<7
			p[j] = uint8((v>>8 + v) >> 8 >> 7) //nolint:gosec // within a byte
		}
		p[3] = 0xff
	}
}

func rgbPicture(data []byte) (*image.NRGBA, error) {
	r, err := Source{Data: data}.open()
	if err != nil {
		return nil, err
	}
	p, err := decodeImage(r, MaxMegapixels)
	if err != nil {
		return nil, err
	}
	opaque(p.NRGBA)
	return p.NRGBA, nil
}

// JudgePicture is the JPEG a reranker judges an image or a PDF page by, at most JudgeSide a side.
func JudgePicture(data []byte) ([]byte, error) {
	img, err := rgbPicture(data)
	if err != nil {
		return nil, err
	}
	return encodeJPEG(thumbnail(img, JudgeSide))
}

// QueryPicture is JudgePicture of a search's image, enlarged when its short side is below low; nil when
// its long side would then pass high.
func QueryPicture(data []byte, low, high int) ([]byte, error) {
	judged, err := JudgePicture(data)
	if err != nil {
		return nil, err
	}
	img, err := rgbPicture(judged)
	if err != nil {
		return nil, err
	}
	w, h := float64(img.Rect.Dx()), float64(img.Rect.Dy())
	if short := min(w, h); short < float64(low) {
		scale := float64(low) / short
		toW, toH := max(low, int(math.RoundToEven(w*scale))), max(low, int(math.RoundToEven(h*scale)))
		if max(toW, toH) > high {
			return nil, nil
		}
		img = resample(img, w, h, toW, toH, lanczos)
	}
	return encodeJPEG(img)
}
