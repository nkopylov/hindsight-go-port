package pyjson

import "fmt"

// jiterRecursionLimit is jiter's DEFAULT_RECURSION_LIMIT: the nesting depth of a non-empty container.
const jiterRecursionLimit = 200

// JiterError is the message pydantic's JSON parser (jiter) gives for data, as in a json_invalid
// error's ctx, or "" when jiter accepts it (NaN and Infinity allowed).
func JiterError(data string) string {
	p := &jiter{d: data}
	err := p.value(0)
	if err == nil && p.ws() {
		err = p.fail("trailing characters", p.i)
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

type jiter struct {
	d string
	i int
}

type jiterErr struct {
	msg  string
	line int
	col  int
}

func (e *jiterErr) Error() string {
	return fmt.Sprintf("%s at line %d column %d", e.msg, e.line, e.col)
}

// fail is json_err!: the position is jiter's LinePosition::find, in bytes.
func (p *jiter) fail(msg string, at int) error {
	line, start := 1, 0
	for i := 0; i < len(p.d); i++ {
		if p.d[i] == '\n' {
			line++
			start = i + 1
		}
		if i == at {
			return &jiterErr{msg, line, i + 1 - start}
		}
	}
	return &jiterErr{msg, line, max(len(p.d)-start, 0)}
}

// ws skips JSON whitespace and reports whether a byte follows.
func (p *jiter) ws() bool {
	for p.i < len(p.d) {
		switch p.d[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return true
		}
	}
	return false
}

func (p *jiter) at(i int) (byte, bool) {
	if i < len(p.d) {
		return p.d[i], true
	}
	return 0, false
}

func isNumStart(c byte) bool { return c >= '0' && c <= '9' || c == '-' || c == 'I' || c == 'N' }

func (p *jiter) value(depth int) error {
	if !p.ws() {
		return p.fail("EOF while parsing a value", p.i)
	}
	switch c := p.d[p.i]; c {
	case 't':
		return p.ident("rue")
	case 'f':
		return p.ident("alse")
	case 'n':
		return p.ident("ull")
	case '"':
		return p.str()
	case '[':
		return p.array(depth)
	case '{':
		return p.object(depth)
	default:
		start := p.i
		err := p.number()
		if err != nil && !isNumStart(c) {
			return p.fail("expected value", start)
		}
		return err
	}
}

func (p *jiter) ident(rest string) error {
	i := p.i + 1
	if i+len(rest) <= len(p.d) && p.d[i:i+len(rest)] == rest {
		p.i = i + len(rest)
		return nil
	}
	for k := 0; k < len(rest); k++ {
		c, ok := p.at(i)
		if !ok {
			break
		}
		if c != rest[k] {
			return p.fail("expected ident", i)
		}
		i++
	}
	return p.fail("EOF while parsing a value", i)
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

// number is NumberAny's decode: an int, else NumberFloat's (with NumberRange's error positions).
func (p *jiter) number() error {
	i := p.i
	c := p.d[i]
	if c == 'N' {
		p.i = i
		return p.ident("aN")
	}
	if c == '-' {
		i++
	}
	f, ok := p.at(i)
	switch {
	case !ok:
		return p.fail("EOF while parsing a value", i)
	case f == 'I':
		p.i = i
		return p.ident("nfinity")
	case f == '0':
		if n, ok := p.at(i + 1); ok && isDigitByte(n) {
			return p.fail("invalid number", i+1)
		}
		i++
	case f >= '1' && f <= '9':
		for i++; i < len(p.d) && isDigitByte(p.d[i]); i++ {
		}
	default:
		return p.fail("invalid number", i)
	}
	if n, ok := p.at(i); ok && n == '.' {
		i++
		d, ok := p.at(i)
		if !ok {
			return p.fail("EOF while parsing a value", i)
		}
		if !isDigitByte(d) {
			return p.fail("invalid number", i)
		}
		for i++; i < len(p.d) && isDigitByte(p.d[i]); i++ {
		}
	}
	if n, ok := p.at(i); ok && (n == 'e' || n == 'E') {
		i++
		s, ok := p.at(i)
		if !ok {
			return p.fail("EOF while parsing a value", i)
		}
		if s == '+' || s == '-' {
			i++
		}
		d, ok := p.at(i)
		if !ok {
			return p.fail("EOF while parsing a value", i)
		}
		if !isDigitByte(d) {
			return p.fail("invalid number", i)
		}
		for i++; i < len(p.d) && isDigitByte(p.d[i]); i++ {
		}
	}
	p.i = i
	return nil
}

func (p *jiter) str() error {
	i := p.i + 1
	for i < len(p.d) {
		switch c := p.d[i]; {
		case c == '"':
			p.i = i + 1
			return nil
		case c == '\\':
			i++
			e, ok := p.at(i)
			if !ok {
				return p.fail("EOF while parsing a string", i)
			}
			switch e {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			case 'u':
				var err error
				if i, err = p.escape(i); err != nil {
					return err
				}
			default:
				return p.fail("invalid escape", i)
			}
			i++
		case c < 0x20:
			return p.fail("control character (\\u0000-\\u001F) found while parsing a string", i)
		default:
			i++
		}
	}
	return p.fail("EOF while parsing a string", i)
}

// u4 is parse_u4 with i at the `u`: it returns the code unit and the index of its last hex digit.
func (p *jiter) u4(i int) (int, int, error) {
	if i+5 > len(p.d) {
		return 0, 0, p.fail("EOF while parsing a string", len(p.d))
	}
	n := 0
	for k := 0; k < 4; k++ {
		i++
		c := p.d[i]
		var h int
		switch {
		case c >= '0' && c <= '9':
			h = int(c - '0')
		case c >= 'a' && c <= 'f':
			h = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			h = int(c-'A') + 10
		default:
			return 0, 0, p.fail("invalid escape", i)
		}
		n = n<<4 + h
	}
	return n, i, nil
}

func (p *jiter) escape(i int) (int, error) {
	n, i, err := p.u4(i)
	if err != nil {
		return 0, err
	}
	switch {
	case n >= 0xdc00 && n <= 0xdfff:
		return 0, p.fail("lone leading surrogate in hex escape", i)
	case n >= 0xd800 && n <= 0xdbff:
		if i+3 <= len(p.d) && p.d[i+1:i+3] == `\u` {
			n2, j, err := p.u4(i + 2)
			if err != nil {
				return 0, err
			}
			if n2 < 0xdc00 || n2 > 0xdfff {
				return 0, p.fail("lone leading surrogate in hex escape", j)
			}
			return j, nil
		}
		switch c, ok := p.at(i + 1); {
		case !ok:
			return 0, p.fail("EOF while parsing a string", len(p.d))
		case c != '\\':
			return 0, p.fail("unexpected end of hex escape", i+1)
		case i+2 >= len(p.d):
			return 0, p.fail("EOF while parsing a string", len(p.d))
		}
		return 0, p.fail("unexpected end of hex escape", i+2)
	}
	return i, nil
}

func (p *jiter) array(depth int) error {
	p.i++
	if !p.ws() {
		return p.fail("EOF while parsing a list", p.i)
	}
	if p.d[p.i] == ']' {
		p.i++
		return nil
	}
	if depth >= jiterRecursionLimit {
		return p.fail("recursion limit exceeded", p.i)
	}
	for {
		if err := p.value(depth + 1); err != nil {
			return err
		}
		if !p.ws() {
			return p.fail("EOF while parsing a list", p.i)
		}
		switch p.d[p.i] {
		case ',':
			p.i++
			if !p.ws() {
				return p.fail("EOF while parsing a value", p.i)
			}
			if p.d[p.i] == ']' {
				return p.fail("trailing comma", p.i)
			}
		case ']':
			p.i++
			return nil
		default:
			return p.fail("expected `,` or `]`", p.i)
		}
	}
}

func (p *jiter) key() error {
	if err := p.str(); err != nil {
		return err
	}
	if !p.ws() {
		return p.fail("EOF while parsing an object", p.i)
	}
	if p.d[p.i] != ':' {
		return p.fail("expected `:`", p.i)
	}
	p.i++
	return nil
}

func (p *jiter) object(depth int) error {
	p.i++
	if !p.ws() {
		return p.fail("EOF while parsing an object", p.i)
	}
	switch p.d[p.i] {
	case '}':
		p.i++
		return nil
	case '"':
	default:
		return p.fail("key must be a string", p.i)
	}
	if err := p.key(); err != nil {
		return err
	}
	if !p.ws() {
		return p.fail("EOF while parsing a value", p.i)
	}
	if depth >= jiterRecursionLimit {
		return p.fail("recursion limit exceeded", p.i)
	}
	for {
		if err := p.value(depth + 1); err != nil {
			return err
		}
		if !p.ws() {
			return p.fail("EOF while parsing an object", p.i)
		}
		switch p.d[p.i] {
		case ',':
			p.i++
			if !p.ws() {
				return p.fail("EOF while parsing a value", p.i)
			}
			switch p.d[p.i] {
			case '"':
			case '}':
				return p.fail("trailing comma", p.i)
			default:
				return p.fail("key must be a string", p.i)
			}
			if err := p.key(); err != nil {
				return err
			}
		case '}':
			p.i++
			return nil
		default:
			return p.fail("expected `,` or `}`", p.i)
		}
	}
}
