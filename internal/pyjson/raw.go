package pyjson

// RawDecodeRunes is json.JSONDecoder().raw_decode(s) on a str given as code points: the value
// that starts at s[0] (no leading whitespace is skipped) and the index just past it.
func RawDecodeRunes(s []rune) (any, int, error) {
	d := decoder{s}
	return d.scan(0)
}
