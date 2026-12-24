package markitdown

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"github.com/gogs/chardet"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/encoding/unicode/utf32"
)

var boms = []struct {
	mark []byte
	enc  encoding.Encoding
}{
	{[]byte{0xef, 0xbb, 0xbf}, unicode.UTF8},
	{[]byte{0xff, 0xfe, 0, 0}, utf32.UTF32(utf32.LittleEndian, utf32.IgnoreBOM)},
	{[]byte{0, 0, 0xfe, 0xff}, utf32.UTF32(utf32.BigEndian, utf32.IgnoreBOM)},
	{[]byte{0xff, 0xfe}, unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)},
	{[]byte{0xfe, 0xff}, unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)},
}

// charsetSample is how much of a text without a declared charset the detector looks at.
const charsetSample = 256 << 10

// decodeText is data as text, in the charset its byte order mark, its bytes or detection tell;
// false when it is not text at all.
func decodeText(data []byte) (string, bool) {
	for _, b := range boms {
		if rest, ok := bytes.CutPrefix(data, b.mark); ok {
			return decodeWith(b.enc, rest)
		}
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return utf16WithoutMark(data)
	}
	if utf8.Valid(data) {
		return string(data), !tooManyControls(data)
	}
	if tooManyControls(data) {
		return "", false
	}
	sample := data[:min(len(data), charsetSample)]
	r, err := chardet.NewTextDetector().DetectBest(sample)
	if err != nil {
		return decodeWith(charmap.Windows1252, data)
	}
	return decodeWith(encodingNamed(r.Charset), data)
}

func encodingNamed(name string) encoding.Encoding {
	name = strings.ToLower(name)
	switch name {
	case "gb-18030":
		name = "gb18030"
	case "ibm866":
	case "iso-8859-8-i":
		name = "iso-8859-8"
	}
	e, err := htmlindex.Get(name)
	if err != nil {
		return charmap.Windows1252
	}
	return e
}

func decodeWith(e encoding.Encoding, data []byte) (string, bool) {
	out, err := e.NewDecoder().Bytes(data)
	if err != nil {
		return "", false
	}
	return string(out), true
}

func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	s, _ := decodeWith(unicode.UTF8, b)
	return s
}

// tooManyControls tells binary data from text.
func tooManyControls(data []byte) bool {
	n := 0
	for _, c := range data {
		if c < 0x20 && (c < '\t' || c > '\r') && c != 0x1b {
			n++
		}
	}
	return n > len(data)/200
}

// utf16WithoutMark decodes UTF-16 that shows itself by zeros at only the odd or the even bytes.
func utf16WithoutMark(data []byte) (string, bool) {
	var zeros [2]int
	sample := data[:min(len(data), charsetSample)]
	for i, c := range sample {
		if c == 0 {
			zeros[i&1]++
		}
	}
	half := len(sample) / 2
	order := unicode.LittleEndian
	switch {
	case zeros[1] > half*4/10 && zeros[0] <= half/100:
	case zeros[0] > half*4/10 && zeros[1] <= half/100:
		order = unicode.BigEndian
	default:
		return "", false
	}
	s, ok := decodeWith(unicode.UTF16(order, unicode.IgnoreBOM), data)
	return s, ok && !strings.ContainsRune(s, 0)
}
