package pyjson

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"unicode/utf8"
)

const maxIntDigits = 4300

var errBytes = errors.New("pyjson: not JSON")

// Loads is json.loads(bytes): the encoding is detected as Python does (UTF-8 with or without BOM,
// UTF-16, UTF-32) and decoded with surrogatepass. Values: nil, bool, string, int64 (or *big.Int
// when it does not fit), float64, []any, *OrderedMap. Errors: *DecodeError, or *Error with Class
// UnicodeDecodeError (bad bytes) or ValueError (an integer over 4300 digits).
func Loads(data []byte) (any, error) {
	if detectEncoding(data) == "utf-8" && utf8.Valid(data) {
		if v, err := decode(data); err == nil {
			return v, nil
		}
	}
	s, err := decodeBytes(data)
	if err != nil {
		return nil, err
	}
	return decode(s)
}

// LoadsString is json.loads(str).
func LoadsString(text string) (any, error) {
	data := []byte(text)
	if utf8.Valid(data) && !bytes.HasPrefix(data, []byte("\ufeff")) {
		if v, err := decode(data); err == nil {
			return v, nil
		}
	}
	s, err := decodeUTF8(data, "utf-8")
	if err != nil {
		return nil, err
	}
	if len(s) > 0 && s[0] == 0xfeff {
		return nil, newDecodeError("Unexpected UTF-8 BOM (decode using utf-8-sig)", s, 0)
	}
	return decode(s)
}

// char is an element of the text: a code point, or a byte of valid UTF-8, which is four times
// smaller. Positions in errors count code points, so a text that fails as bytes is read again.
type char interface{ byte | rune }

type decoder[C char] struct{ s []C }

func decode[C char](s []C) (any, error) {
	d := decoder[C]{s}
	v, end, err := d.scan(d.ws(0))
	if err != nil {
		return nil, err
	}
	if end = d.ws(end); end != len(s) {
		return nil, d.fail("Extra data", end)
	}
	return v, nil
}

func (d *decoder[C]) fail(msg string, pos int) error {
	if s, ok := any(d.s).([]rune); ok {
		return newDecodeError(msg, s, pos)
	}
	return errBytes
}

func (d *decoder[C]) ws(i int) int {
	for i < len(d.s) && (d.s[i] == ' ' || d.s[i] == '\t' || d.s[i] == '\n' || d.s[i] == '\r') {
		i++
	}
	return i
}

func (d *decoder[C]) has(i int, word string) bool {
	if i+len(word) > len(d.s) {
		return false
	}
	for j := range len(word) {
		if d.s[i+j] != C(word[j]) {
			return false
		}
	}
	return true
}

func (d *decoder[C]) scan(i int) (any, int, error) {
	if i >= len(d.s) {
		return nil, 0, d.fail("Expecting value", i)
	}
	switch d.s[i] {
	case '"':
		return d.str(i + 1)
	case '{':
		return d.object(i + 1)
	case '[':
		return d.array(i + 1)
	case 'n':
		if d.has(i, "null") {
			return nil, i + 4, nil
		}
	case 't':
		if d.has(i, "true") {
			return true, i + 4, nil
		}
	case 'f':
		if d.has(i, "false") {
			return false, i + 5, nil
		}
	case 'N':
		if d.has(i, "NaN") {
			return math.NaN(), i + 3, nil
		}
	case 'I':
		if d.has(i, "Infinity") {
			return math.Inf(1), i + 8, nil
		}
	case '-':
		if d.has(i, "-Infinity") {
			return math.Inf(-1), i + 9, nil
		}
	}
	return d.number(i)
}

func isDigit[C char](c C) bool { return c >= '0' && c <= '9' }

func (d *decoder[C]) number(start int) (any, int, error) {
	s, n, i := d.s, len(d.s), start
	if s[i] == '-' {
		if i++; i >= n {
			return nil, 0, d.fail("Expecting value", start)
		}
	}
	switch {
	case s[i] >= '1' && s[i] <= '9':
		for i++; i < n && isDigit(s[i]); i++ {
		}
	case s[i] == '0':
		i++
	default:
		return nil, 0, d.fail("Expecting value", start)
	}
	isFloat := false
	if i < n-1 && s[i] == '.' && isDigit(s[i+1]) {
		isFloat = true
		for i += 2; i < n && isDigit(s[i]); i++ {
		}
	}
	if i < n-1 && (s[i] == 'e' || s[i] == 'E') {
		eStart := i
		i++
		if i < n-1 && (s[i] == '-' || s[i] == '+') {
			i++
		}
		for i < n && isDigit(s[i]) {
			i++
		}
		if isDigit(s[i-1]) {
			isFloat = true
		} else {
			i = eStart
		}
	}
	lit := string(appendChars(make([]byte, 0, 32), s[start:i]))
	if isFloat {
		f, _ := strconv.ParseFloat(lit, 64)
		return f, i, nil
	}
	if digits := len(lit) - boolInt(s[start] == '-'); digits > maxIntDigits {
		return nil, 0, &Error{Class: "ValueError", Msg: fmt.Sprintf(
			"Exceeds the limit (%d digits) for integer string conversion: value has %d digits; use sys.set_int_max_str_digits() to increase the limit",
			maxIntDigits, digits)}
	}
	// Atoi, not ParseInt: callers convert the value to int, so what does not fit an int must be a *big.Int.
	if v, err := strconv.Atoi(lit); err == nil {
		return int64(v), i, nil
	}
	b, _ := new(big.Int).SetString(lit, 10)
	return b, i, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func hexVal(c rune) rune {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	}
	return -1
}

var shortEscapes = map[rune]rune{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}

func appendChars[C char](out []byte, s []C) []byte {
	switch s := any(s).(type) {
	case []byte:
		return append(out, s...)
	case []rune:
		for _, r := range s {
			out = appendRune(out, r)
		}
	}
	return out
}

// str scans a string body starting after its opening quote, with the C scanner's error positions.
func (d *decoder[C]) str(end int) (any, int, error) {
	s, n, begin := d.s, len(d.s), end-1
	var out []byte
	for {
		next := end
		var c rune
		for ; next < n; next++ {
			c = rune(s[next])
			if c == '"' || c == '\\' {
				break
			}
			if c <= 0x1f {
				return nil, 0, d.fail("Invalid control character at", next)
			}
		}
		if next >= n {
			return nil, 0, d.fail("Unterminated string starting at", begin)
		}
		if b, ok := any(s).([]byte); ok && c == '"' && out == nil {
			return string(b[end:next]), next + 1, nil
		}
		out = appendChars(out, s[end:next])
		next++
		if c == '"' {
			return string(out), next, nil
		}
		if next == n {
			return nil, 0, d.fail("Unterminated string starting at", begin)
		}
		if c = rune(s[next]); c != 'u' {
			end = next + 1
			var ok bool
			if c, ok = shortEscapes[c]; !ok {
				return nil, 0, d.fail(`Invalid \escape`, end-2)
			}
		} else {
			next++
			end = next + 4
			if end >= n {
				return nil, 0, d.fail(`Invalid \uXXXX escape`, next-1)
			}
			var err error
			if c, err = d.hex4(next, end); err != nil {
				return nil, 0, err
			}
			if c >= 0xd800 && c <= 0xdbff && end+6 < n && s[end] == '\\' && s[end+1] == 'u' {
				c2, err := d.hex4(end+2, end+6)
				if err != nil {
					return nil, 0, err
				}
				if c2 >= 0xdc00 && c2 <= 0xdfff {
					c = 0x10000 + (c-0xd800)<<10 + (c2 - 0xdc00)
					end += 6
				}
			}
		}
		out = appendRune(out, c)
	}
}

func (d *decoder[C]) hex4(from, end int) (rune, error) {
	var c rune
	for i := from; i < end; i++ {
		h := hexVal(rune(d.s[i]))
		if h < 0 {
			return 0, d.fail(`Invalid \uXXXX escape`, end-5)
		}
		c = c<<4 | h
	}
	return c, nil
}

func (d *decoder[C]) object(i int) (any, int, error) {
	s, n := d.s, len(d.s)
	m := NewOrderedMap()
	if i = d.ws(i); i < n && s[i] == '}' {
		return m, i + 1, nil
	}
	for {
		if i >= n || s[i] != '"' {
			return nil, 0, d.fail("Expecting property name enclosed in double quotes", i)
		}
		key, next, err := d.str(i + 1)
		if err != nil {
			return nil, 0, err
		}
		if i = d.ws(next); i >= n || s[i] != ':' {
			return nil, 0, d.fail("Expecting ':' delimiter", i)
		}
		val, next, err := d.scan(d.ws(i + 1))
		if err != nil {
			return nil, 0, err
		}
		m.Set(key.(string), val)
		if i = d.ws(next); i < n && s[i] == '}' {
			return m, i + 1, nil
		}
		if i >= n || s[i] != ',' {
			return nil, 0, d.fail("Expecting ',' delimiter", i)
		}
		i = d.ws(i + 1)
	}
}

func (d *decoder[C]) array(i int) (any, int, error) {
	s, n := d.s, len(d.s)
	l := []any{}
	if i = d.ws(i); i < n && s[i] == ']' {
		return l, i + 1, nil
	}
	for {
		val, next, err := d.scan(i)
		if err != nil {
			return nil, 0, err
		}
		l = append(l, val)
		if i = d.ws(next); i < n && s[i] == ']' {
			return l, i + 1, nil
		}
		if i >= n || s[i] != ',' {
			return nil, 0, d.fail("Expecting ',' delimiter", i)
		}
		i = d.ws(i + 1)
	}
}
