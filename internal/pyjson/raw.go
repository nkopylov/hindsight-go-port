package pyjson

// RawDecodeRunes is json.JSONDecoder().raw_decode(s) on a str given as code points: the value
// that starts at s[0] (no leading whitespace is skipped) and the index just past it.
func RawDecodeRunes(s []rune) (any, int, error) {
	d := decoder[rune]{s}
	return d.scan(0)
}

// RawDecodeString is RawDecodeRunes on a Go string, read as LoadsString reads it (surrogatepass).
func RawDecodeString(text string) (any, int, error) {
	s, err := decodeUTF8([]byte(text), "utf-8")
	if err != nil {
		return nil, 0, err
	}
	return RawDecodeRunes(s)
}
