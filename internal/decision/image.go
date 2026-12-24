package decision

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	_ "image/jpeg" // the formats a decision model takes
	_ "image/png"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	imageSideLow  = 280
	imageSideHigh = 1568
	imageMaxBytes = 16 * 1024 * 1024
)

// Picture is a picture that is part of the evidence, under the label the text names it by.
type Picture struct {
	Label, MediaType string
	Data             []byte
}

// asset is a picture a request shows; ref stands for it in the state.
type asset struct {
	ref string
	Picture
}

func imageFormat(mediaType string) string {
	switch mediaType {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	}
	return ""
}

func (a asset) systemOne() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("type", "image")
	m.Set("format", imageFormat(a.MediaType))
	m.Set("data_base64", base64.StdEncoding.EncodeToString(a.Data))
	return m
}

// accepts reports whether the System One API takes the picture; one it refuses fails the whole request.
func accepts(p Picture) bool {
	if imageFormat(p.MediaType) == "" || len(p.Data) > imageMaxBytes {
		return false
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(p.Data))
	return err == nil && min(c.Width, c.Height) >= imageSideLow && max(c.Width, c.Height) <= imageSideHigh && !progressive(p.Data)
}

// progressive reports a progressive JPEG by its frame header.
func progressive(data []byte) bool {
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		return false
	}
	for i := 2; i+4 <= len(data) && data[i] == 0xFF; {
		switch marker := data[i+1]; {
		case marker == 0xFF:
			i++
			continue
		case marker == 0xC2:
			return true
		case marker == 0xC0 || marker == 0xC1 || marker == 0xDA:
			return false
		}
		i += 2 + int(binary.BigEndian.Uint16(data[i+2:]))
	}
	return false
}

// SeesPictures reports whether the model is shown pictures.
func (m *Model) SeesPictures() bool {
	return m.vision && m.Provider != "openai" && m.Provider != "gemini"
}

func (m *Model) shown(pictures []Picture) []asset {
	if !m.SeesPictures() {
		return nil
	}
	var out []asset
	for _, p := range pictures {
		if accepts(p) {
			out = append(out, asset{ref: pictureRef(len(out) + 1), Picture: p})
		}
	}
	return out
}
