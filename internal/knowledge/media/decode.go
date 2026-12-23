package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"
)

// picture is a decoded image file: its pixels, and whether its format says they can be transparent.
type picture struct {
	*image.NRGBA
	mime        string
	transparent bool
}

var (
	errNoImage = errors.New("cannot identify image file")
	errHEIC    = errorf("audio, video and HEIC images need PyAV, which the slim image does not include: " +
		"use the full image or install the local-ml extra")
)

func checkPixels(width, height, megapixels int) error {
	if width*height > megapixels*1_000_000 {
		return errorf("image is %dx%d (%.0f MP); the limit is %d MP (HINDSIGHT_API_KB_MAX_IMAGE_MEGAPIXELS)",
			width, height, float64(width*height)/1e6, megapixels)
	}
	return nil
}

// decodeImage checks the size of an image by its header before it reads the pixels.
func decodeImage(r *file, megapixels int) (p picture, err error) {
	defer func() {
		if v := recover(); v != nil {
			p, err = picture{}, fmt.Errorf("the image is damaged: %v", v)
		}
	}()
	head := make([]byte, 16)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return picture{}, err
	}
	head = head[:n]
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return picture{}, err
	}
	starts := func(s string) bool { return bytes.HasPrefix(head, []byte(s)) }
	read := func(config func(io.Reader) (image.Config, error), decode func(io.Reader) (image.Image, error)) (image.Image, error) {
		c, err := config(r)
		if err != nil {
			return nil, err
		}
		if err := checkPixels(c.Width, c.Height, megapixels); err != nil {
			return nil, err
		}
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		return decode(r)
	}
	var img image.Image
	switch {
	case starts("\x89PNG\r\n\x1a\n"):
		p.mime = "image/png"
		if p.transparent, err = pngTransparent(r); err == nil {
			img, err = read(png.DecodeConfig, png.Decode)
		}
	case starts("\xff\xd8\xff"):
		p.mime = "image/jpeg"
		img, err = read(jpeg.DecodeConfig, jpeg.Decode)
	case starts("RIFF") && len(head) >= 12 && string(head[8:12]) == "WEBP":
		p.mime = "image/webp"
		var data []byte
		if data, err = io.ReadAll(r); err == nil {
			img, p.transparent, err = decodeWebP(data, megapixels)
		}
	case starts("GIF87a"), starts("GIF89a"):
		img, err = read(gif.DecodeConfig, func(io.Reader) (image.Image, error) { return decodeGIF(r) })
	case starts("BM"):
		img, err = read(bmp.DecodeConfig, bmp.Decode)
	case starts("II*\x00"), starts("MM\x00*"):
		img, err = read(tiff.DecodeConfig, tiff.Decode)
		if err == nil {
			img = turned(faxed(toNRGBA(img), r), tiffTag(r, 0x112))
		}
	case len(head) >= 12 && string(head[4:8]) == "ftyp" && heicBrands[string(head[8:12])]:
		return picture{}, errHEIC
	default:
		return picture{}, errNoImage
	}
	if err != nil {
		return picture{}, err
	}
	p.NRGBA = toNRGBA(img)
	if p.mime == "" {
		p.transparent = !p.Opaque()
	}
	return p, nil
}

var heicBrands = map[string]bool{"heic": true, "heix": true, "heim": true, "heis": true, "hevc": true, "hevx": true,
	"mif1": true, "msf1": true, "heif": true}

// pngTransparent tells an alpha channel, or a palette with transparent colours, and rewinds.
func pngTransparent(r *file) (bool, error) {
	var b [26]byte
	if _, err := r.ReadAt(b[:], 0); err != nil {
		return false, errNoImage
	}
	kind := b[25]
	if kind != 3 {
		return kind >= 4, nil
	}
	for at := int64(8); ; {
		if _, err := r.ReadAt(b[:8], at); err != nil {
			return false, nil //nolint:nilerr // the decoder reports what is wrong
		}
		switch string(b[4:8]) {
		case "tRNS":
			return true, nil
		case "IDAT":
			return false, nil
		}
		at += 12 + int64(binary.BigEndian.Uint32(b[:]))
	}
}

// decodeGIF is the first frame on the canvas, whose rest has the first or the transparent colour.
func decodeGIF(r *file) (image.Image, error) {
	c, err := gif.DecodeConfig(r)
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, err := gif.Decode(r)
	if err != nil {
		return nil, err
	}
	canvas := image.Rect(0, 0, c.Width, c.Height)
	frame, ok := img.(*image.Paletted)
	if !ok || frame.Rect == canvas {
		return img, nil
	}
	out := image.NewPaletted(canvas, frame.Palette)
	for i, c := range frame.Palette {
		if _, _, _, a := c.RGBA(); a == 0 {
			for j := range out.Pix {
				out.Pix[j] = uint8(i) //nolint:gosec // a palette has at most 256 colours
			}
		}
	}
	for y := frame.Rect.Min.Y; y < frame.Rect.Max.Y; y++ {
		copy(out.Pix[out.PixOffset(frame.Rect.Min.X, y):], frame.Pix[frame.PixOffset(frame.Rect.Min.X, y):][:frame.Rect.Dx()])
	}
	return out, nil
}

func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

// decodeWebP decodes an image, or the first frame of an animation.
func decodeWebP(data []byte, megapixels int) (img image.Image, alpha bool, err error) {
	c, err := webp.DecodeConfig(bytes.NewReader(data))
	frame := image.Point{}
	still := data
	if len(data) >= 30 && string(data[12:16]) == "VP8X" {
		alpha = data[20]&0x10 != 0
		c.Width, c.Height = uint24(data[24:])+1, uint24(data[27:])+1
		err = nil
		if data[20]&2 != 0 {
			if still, frame, err = firstFrame(data); err != nil {
				return nil, false, err
			}
		}
	} else if len(data) >= 25 && string(data[12:16]) == "VP8L" {
		alpha = data[24]&0x10 != 0
	}
	if err != nil {
		return nil, false, err
	}
	if err := checkPixels(c.Width, c.Height, megapixels); err != nil {
		return nil, false, err
	}
	if img, err = webp.Decode(bytes.NewReader(still)); err != nil {
		return nil, false, err
	}
	var out *image.NRGBA
	switch m := img.(type) {
	case *image.YCbCr:
		out = webpColors(m)
	case *image.NYCbCrA:
		out = webpColors(&m.YCbCr)
		for y := range m.Rect.Dy() {
			for x := range m.Rect.Dx() {
				out.Pix[y*out.Stride+4*x+3] = m.A[y*m.AStride+x]
			}
		}
	default:
		out = toNRGBA(img)
	}
	if canvas := image.Rect(0, 0, c.Width, c.Height); out.Rect != canvas {
		whole := image.NewNRGBA(canvas)
		for y := range min(out.Rect.Dy(), c.Height-frame.Y) {
			copy(whole.Pix[whole.PixOffset(frame.X, frame.Y+y):(frame.Y+y+1)*whole.Stride], out.Pix[y*out.Stride:][:out.Stride])
		}
		out = whole
	}
	return out, alpha, nil
}

var errWebP = errors.New("the WebP animation is damaged")

// firstFrame is the first frame of an animation as a file of its own, and its place on the canvas.
func firstFrame(data []byte) ([]byte, image.Point, error) {
	chunk := func(name string, body []byte) []byte {
		b := binary.LittleEndian.AppendUint32([]byte(name), uint32(len(body))) //nolint:gosec // part of a file
		b = append(b, body...)
		return append(b, make([]byte, len(body)&1)...)
	}
	for at := 12; at+8 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[at+4:]))
		body := data[at+8:]
		if n > len(body) {
			break
		}
		if body = body[:n]; string(data[at:at+4]) != "ANMF" {
			at += 8 + n + n&1
			continue
		}
		if n < 24 {
			break
		}
		place := image.Pt(2*uint24(body), 2*uint24(body[3:]))
		canvas := image.Pt(uint24(data[24:])+1, uint24(data[27:])+1)
		if place.X+uint24(body[6:])+1 > canvas.X || place.Y+uint24(body[9:])+1 > canvas.Y {
			break
		}
		still := []byte("WEBP")
		if string(body[16:20]) == "ALPH" {
			head := []byte{0x10, 0, 0, 0}
			still = append(still, chunk("VP8X", append(head, body[6:12]...))...)
		}
		return chunk("RIFF", append(still, body[16:]...)), place, nil
	}
	return nil, image.Point{}, errWebP
}

// tiffTag is a tag of the first image that holds one small number, 0 when it is missing.
func tiffTag(r *file, tag uint16) int {
	var b [12]byte
	if _, err := r.ReadAt(b[:8], 0); err != nil {
		return 0
	}
	var order binary.ByteOrder = binary.LittleEndian
	if b[0] == 'M' {
		order = binary.BigEndian
	}
	at := int64(order.Uint32(b[4:]))
	if _, err := r.ReadAt(b[:2], at); err != nil {
		return 0
	}
	for i := range int64(order.Uint16(b[:])) {
		if _, err := r.ReadAt(b[:], at+2+12*i); err != nil {
			return 0
		}
		if order.Uint16(b[:]) == tag {
			return int(order.Uint16(b[8:]))
		}
	}
	return 0
}

// faxed inverts a fax page whose zeros are black: x/image/tiff takes its white runs for ones.
func faxed(img *image.NRGBA, r *file) *image.NRGBA {
	if c := tiffTag(r, 0x103); (c == 3 || c == 4) && tiffTag(r, 0x106) == 1 {
		for i := range img.Pix {
			if i%4 != 3 {
				img.Pix[i] ^= 0xff
			}
		}
	}
	return img
}

// turned applies an EXIF orientation.
func turned(img *image.NRGBA, orientation int) *image.NRGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	size := image.Rect(0, 0, w, h)
	if orientation > 4 {
		size = image.Rect(0, 0, h, w)
	}
	out := image.NewNRGBA(size)
	for y := range h {
		for x := range w {
			var tx, ty int
			switch orientation {
			case 2:
				tx, ty = w-1-x, y
			case 3:
				tx, ty = w-1-x, h-1-y
			case 4:
				tx, ty = x, h-1-y
			case 5:
				tx, ty = y, x
			case 6:
				tx, ty = h-1-y, x
			case 7:
				tx, ty = h-1-y, w-1-x
			case 8:
				tx, ty = y, w-1-x
			}
			copy(out.Pix[ty*out.Stride+4*tx:][:4], img.Pix[y*img.Stride+4*x:][:4])
		}
	}
	return out
}

// toNRGBA gives the pixels 8 bits a channel, as Pillow does; it may reuse the memory of img.
func toNRGBA(img image.Image) *image.NRGBA {
	switch m := img.(type) {
	case *image.NRGBA:
		return m
	case *image.RGBA:
		for i := 3; i < len(m.Pix); i += 4 {
			if a := int(m.Pix[i]); a != 0 && a != 255 {
				for j := i - 3; j < i; j++ {
					m.Pix[j] = uint8(min(255, 255*int(m.Pix[j])/a)) //nolint:gosec // within a byte
				}
			}
		}
		return &image.NRGBA{Pix: m.Pix, Stride: m.Stride, Rect: m.Rect}
	case *image.YCbCr:
		return jpegColors(m)
	}
	b := img.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	set := func(pixel func(x, y int) color.NRGBA) *image.NRGBA {
		for y := range b.Dy() {
			for x := range b.Dx() {
				c := pixel(b.Min.X+x, b.Min.Y+y)
				p := out.Pix[y*out.Stride+4*x:]
				p[0], p[1], p[2], p[3] = c.R, c.G, c.B, c.A
			}
		}
		return out
	}
	high := func(v uint16) uint8 { return uint8(v >> 8) } //nolint:gosec // the upper byte
	switch m := img.(type) {
	case *image.Paletted:
		var colors [256]color.NRGBA
		for i, c := range m.Palette {
			colors[i] = color.NRGBAModel.Convert(c).(color.NRGBA)
		}
		return set(func(x, y int) color.NRGBA { return colors[m.Pix[m.PixOffset(x, y)]] })
	case *image.Gray:
		return set(func(x, y int) color.NRGBA { v := m.GrayAt(x, y).Y; return color.NRGBA{v, v, v, 0xff} })
	case *image.Gray16:
		return set(func(x, y int) color.NRGBA { v := high(m.Gray16At(x, y).Y); return color.NRGBA{v, v, v, 0xff} })
	case *image.NRGBA64:
		return set(func(x, y int) color.NRGBA {
			c := m.NRGBA64At(x, y)
			return color.NRGBA{high(c.R), high(c.G), high(c.B), high(c.A)}
		})
	case *image.CMYK:
		return set(func(x, y int) color.NRGBA {
			c := m.CMYKAt(x, y)
			white := 255 - int(c.K)
			ink := func(v uint8) uint8 {
				t := int(v)*white + 128
				return uint8(max(0, white-(t>>8+t)>>8)) //nolint:gosec // within a byte
			}
			return color.NRGBA{ink(c.C), ink(c.M), ink(c.Y), 0xff}
		})
	}
	return set(func(x, y int) color.NRGBA {
		c := color.NRGBA64Model.Convert(img.At(x, y)).(color.NRGBA64)
		return color.NRGBA{high(c.R), high(c.G), high(c.B), high(c.A)}
	})
}
