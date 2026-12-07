package pyjson

import (
	"bytes"
	"encoding/binary"
	"unicode/utf16"
	"unicode/utf8"
)

func isSurrogate(c rune) bool { return c >= 0xd800 && c <= 0xdfff }

// decodeRune is utf8.DecodeRuneInString that also accepts an encoded surrogate; it returns -1 for
// any other invalid sequence.
func decodeRune(s string) (rune, int) {
	r, n := utf8.DecodeRuneInString(s)
	if r != utf8.RuneError || n > 1 {
		return r, n
	}
	if len(s) >= 3 && s[0] == 0xed && s[1]&0xe0 == 0xa0 && s[2]&0xc0 == 0x80 {
		return 0xd000 | rune(s[1]&0x3f)<<6 | rune(s[2]&0x3f), 3
	}
	return -1, 1
}

func appendRune(b []byte, c rune) []byte {
	if isSurrogate(c) {
		return append(b, 0xed, 0x80|byte(c>>6&0x3f), 0x80|byte(c&0x3f))
	}
	return utf8.AppendRune(b, c)
}

func decodeUTF8(b []byte, enc string) ([]rune, error) {
	out := make([]rune, 0, len(b))
	for i := 0; i < len(b); {
		c, n := utf8.DecodeRune(b[i:])
		if c == utf8.RuneError && n == 1 {
			if c, n = decodeRune(string(b[i:min(len(b), i+3)])); c < 0 {
				return nil, codecError(enc, i, "invalid utf-8")
			}
		}
		out = append(out, c)
		i += n
	}
	return out, nil
}

func detectEncoding(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0, 0, 0xfe, 0xff}), bytes.HasPrefix(b, []byte{0xff, 0xfe, 0, 0}):
		return "utf-32"
	case bytes.HasPrefix(b, []byte{0xfe, 0xff}), bytes.HasPrefix(b, []byte{0xff, 0xfe}):
		return "utf-16"
	case bytes.HasPrefix(b, []byte{0xef, 0xbb, 0xbf}):
		return "utf-8-sig"
	}
	if len(b) >= 4 {
		if b[0] == 0 {
			if b[1] != 0 {
				return "utf-16-be"
			}
			return "utf-32-be"
		}
		if b[1] == 0 {
			if b[2] != 0 || b[3] != 0 {
				return "utf-16-le"
			}
			return "utf-32-le"
		}
	} else if len(b) == 2 {
		if b[0] == 0 {
			return "utf-16-be"
		}
		if b[1] == 0 {
			return "utf-16-le"
		}
	}
	return "utf-8"
}

// decodeBytes is bytes.decode(json.detect_encoding(b), "surrogatepass").
func decodeBytes(b []byte) ([]rune, error) {
	switch enc := detectEncoding(b); enc {
	case "utf-8":
		return decodeUTF8(b, enc)
	case "utf-8-sig":
		return decodeUTF8(b[3:], enc)
	case "utf-16":
		return decodeUTF16(b[2:], b[0] == 0xfe, enc)
	case "utf-16-le", "utf-16-be":
		return decodeUTF16(b, enc == "utf-16-be", enc)
	case "utf-32":
		return decodeUTF32(b[4:], b[0] == 0, enc)
	default:
		return decodeUTF32(b, enc == "utf-32-be", enc)
	}
}

func byteOrder(bigEndian bool) binary.ByteOrder {
	if bigEndian {
		return binary.BigEndian
	}
	return binary.LittleEndian
}

func decodeUTF16(b []byte, bigEndian bool, enc string) ([]rune, error) {
	if len(b)%2 != 0 {
		return nil, codecError(enc, len(b)-1, "truncated data")
	}
	bo := byteOrder(bigEndian)
	out := make([]rune, 0, len(b)/2)
	for i := 0; i < len(b); i += 2 {
		u := rune(bo.Uint16(b[i:]))
		if u >= 0xd800 && u < 0xdc00 && i+4 <= len(b) {
			if lo := rune(bo.Uint16(b[i+2:])); lo >= 0xdc00 && lo <= 0xdfff {
				out = append(out, utf16.DecodeRune(u, lo))
				i += 2
				continue
			}
		}
		out = append(out, u)
	}
	return out, nil
}

func decodeUTF32(b []byte, bigEndian bool, enc string) ([]rune, error) {
	bo := byteOrder(bigEndian)
	out := make([]rune, 0, len(b)/4)
	for i := 0; i < len(b); i += 4 {
		if i+4 > len(b) {
			return nil, codecError(enc, i, "truncated data")
		}
		u := bo.Uint32(b[i:])
		if u > utf8.MaxRune {
			return nil, codecError(enc, i, "code point not in range(0x110000)")
		}
		out = append(out, rune(u))
	}
	return out, nil
}
