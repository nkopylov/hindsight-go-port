package pyjson

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
)

const maxIntDigits = 4300

// Loads is json.loads(bytes): the encoding is detected as Python does (UTF-8 with or without BOM,
// UTF-16, UTF-32) and decoded with surrogatepass. Values: nil, bool, string, int64 (or *big.Int
// when it does not fit), float64, []any, *OrderedMap. Errors: *DecodeError, or *Error with Class
// UnicodeDecodeError (bad bytes) or ValueError (an integer over 4300 digits).
func Loads(data []byte) (any, error) {
	s, err := decodeBytes(data)
	if err != nil {
		return nil, err
	}
	return decode(s)
}

// LoadsString is json.loads(str).
func LoadsString(text string) (any, error) {
	s, err := decodeUTF8([]byte(text), "utf-8")
	if err != nil {
		return nil, err
	}
	if len(s) > 0 && s[0] == 0xfeff {
		return nil, newDecodeError("Unexpected UTF-8 BOM (decode using utf-8-sig)", s, 0)
	}
	return decode(s)
}

type decoder struct{ s []rune }

func decode(s []rune) (any, error) {
	d := decoder{s}
	v, end, err := d.scan(d.ws(0))
	if err != nil {
		return nil, err
	}
	if end = d.ws(end); end != len(s) {
		return nil, d.fail("Extra data", end)
	}
	return v, nil
}

func (d *decoder) fail(msg string, pos int) error { return newDecodeError(msg, d.s, pos) }

func (d *decoder) ws(i int) int {
	for i < len(d.s) && (d.s[i] == ' ' || d.s[i] == '\t' || d.s[i] == '\n' || d.s[i] == '\r') {
		i++
	}
	return i
}

func (d *decoder) has(i int, word string) bool {
	if i+len(word) > len(d.s) {
		return false
	}
	for j := range len(word) {
		if d.s[i+j] != rune(word[j]) {
			return false
		}
	}
	return true
}

func (d *decoder) scan(i int) (any, int, error) {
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

func isDigit(c rune) bool { return c >= '0' && c <= '9' }

func (d *decoder) number(start int) (any, int, error) {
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
	lit := string(s[start:i])
	if isFloat {
		f, _ := strconv.ParseFloat(lit, 64)
		return f, i, nil
	}
	if digits := len(lit) - boolInt(s[start] == '-'); digits > maxIntDigits {
		return nil, 0, &Error{Class: "ValueError", Msg: fmt.Sprintf(
			"Exceeds the limit (%d digits) for integer string conversion: value has %d digits; use sys.set_int_max_str_digits() to increase the limit",
			maxIntDigits, digits)}
	}
	if v, err := strconv.ParseInt(lit, 10, 64); err == nil {
		return v, i, nil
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

// str scans a string body starting after its opening quote, with the C scanner's error positions.
func (d *decoder) str(end int) (any, int, error) {
	s, n, begin := d.s, len(d.s), end-1
	var out []byte
	for {
		next := end
		var c rune
		for ; next < n; next++ {
			c = s[next]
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
		for _, r := range s[end:next] {
			out = appendRune(out, r)
		}
		next++
		if c == '"' {
			return string(out), next, nil
		}
		if next == n {
			return nil, 0, d.fail("Unterminated string starting at", begin)
		}
		if c = s[next]; c != 'u' {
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

func (d *decoder) hex4(from, end int) (rune, error) {
	var c rune
	for i := from; i < end; i++ {
		h := hexVal(d.s[i])
		if h < 0 {
			return 0, d.fail(`Invalid \uXXXX escape`, end-5)
		}
		c = c<<4 | h
	}
	return c, nil
}

func (d *decoder) object(i int) (any, int, error) {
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

func (d *decoder) array(i int) (any, int, error) {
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
