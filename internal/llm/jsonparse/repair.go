package jsonparse

import (
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

type ctxValue int

const (
	ctxNone ctxValue = iota
	ctxObjectKey
	ctxObjectValue
	ctxArray
)

// pyPanic carries a Python exception out of the recursive parser.
type pyPanic struct{ err error }

func raise(class, msg string) { panic(pyPanic{&pyval.Exception{Class: class, Msg: msg}}) }

type quoteScan struct {
	version    int
	delim      rune
	start, end int
	positions  []int
}

type parser struct {
	s              []rune
	version        int
	index          int
	ctx            []ctxValue
	deferred       []ctxValue
	triedSuffix    bool
	arrayQuoteScan *quoteScan
}

// Repair is json_repair.repair_json(text, return_objects=True) with the defaults (no schema, not
// strict, not stream-stable): valid JSON is json.loads'ed, anything else is repaired. Values are
// pyjson's. The error, when there is one, is the Python exception the call raises.
func Repair(text string) (v any, err error) {
	if v, err := pyjson.LoadsString(text); err == nil {
		return v, nil
	}
	p := &parser{s: runes(text)}
	defer func() {
		if r := recover(); r != nil {
			pp, ok := r.(pyPanic)
			if !ok {
				panic(r)
			}
			v, err = nil, pp.err
		}
	}()
	return p.parseTopLevel(), nil
}

func (p *parser) current() ctxValue {
	if len(p.ctx) == 0 {
		return ctxNone
	}
	return p.ctx[len(p.ctx)-1]
}

func (p *parser) empty() bool { return len(p.ctx) == 0 }

func (p *parser) inCtx(v ctxValue) bool {
	for _, c := range p.ctx {
		if c == v {
			return true
		}
	}
	return false
}

func (p *parser) set(v ctxValue) { p.ctx = append(p.ctx, v) }

func (p *parser) reset() {
	if len(p.ctx) > 0 {
		p.ctx = p.ctx[:len(p.ctx)-1]
	}
}

// abs is json_str[i]: a negative i counts from the end once, anything else outside is None.
func (p *parser) abs(i int) rune {
	if i < 0 {
		i += len(p.s)
	}
	if i < 0 || i >= len(p.s) {
		return eof
	}
	return p.s[i]
}

func (p *parser) at(count int) rune { return p.abs(p.index + count) }

func (p *parser) mutate(s []rune) {
	p.s = s
	p.version++
}

func (p *parser) skipWS() {
	for p.index >= 0 && p.index < len(p.s) && isSpace(p.s[p.index]) {
		p.index++
	}
}

func (p *parser) skipWSAndComments() {
	for {
		p.skipWS()
		c := p.at(0)
		if c != '#' && (c != '/' || (p.at(1) != '/' && p.at(1) != '*')) {
			return
		}
		p.skipComment()
	}
}

func (p *parser) scrollWS(idx int) int { return p.scroll(idx, 1) }

func (p *parser) scroll(idx, step int) int {
	c := p.at(idx)
	if c == eof {
		return idx
	}
	for p.index+idx >= 0 && isSpace(c) {
		idx += step
		if c = p.at(idx); c == eof {
			break
		}
	}
	return idx
}

// skipTo returns the offset from p.index of the first unescaped target at or after p.index+idx,
// or the distance to the end.
func (p *parser) skipTo(targets []rune, idx int) int {
	i := p.index + idx
	n := len(p.s)
	backslashes := 0
	for i < n {
		ch := p.abs(i)
		if ch == eof {
			raise("IndexError", "string index out of range")
		}
		if ch == '\\' {
			backslashes++
			i++
			continue
		}
		if backslashes%2 == 0 && containsRune(targets, ch) {
			return i - p.index
		}
		backslashes = 0
		i++
	}
	return n - p.index
}

func containsRune(rs []rune, r rune) bool {
	for _, x := range rs {
		if x == r {
			return true
		}
	}
	return false
}

func one(r rune) []rune { return []rune{r} }

func (p *parser) parseTopLevel() any {
	v := p.parseJSON()
	if p.index >= len(p.s) {
		return v
	}
	list := []any{v}
	for p.index < len(p.s) {
		p.ctx = nil
		p.deferred = nil
		comma := p.nextTopLevelIsComma()
		j := p.parseJSON()
		if !pyval.Truthy(j) {
			p.index++
			continue
		}
		if !comma && sameObject(list[len(list)-1], j) {
			list = list[:len(list)-1]
		} else if !pyval.Truthy(list[len(list)-1]) {
			list = list[:len(list)-1]
		}
		list = append(list, j)
	}
	if len(list) == 1 {
		return list[0]
	}
	return list
}

func (p *parser) nextTopLevelIsComma() bool {
	if p.at(p.scrollWS(0)) == ',' {
		return true
	}
	idx := p.index - 1
	for idx >= 0 && isSpace(p.abs(idx)) {
		idx--
	}
	return idx >= 0 && p.abs(idx) == ','
}

func sameObject(a, b any) bool {
	if pyval.TypeName(a) != pyval.TypeName(b) {
		return false
	}
	switch x := a.(type) {
	case *pyjson.OrderedMap:
		y := b.(*pyjson.OrderedMap)
		if x.Len() != y.Len() {
			return false
		}
		for k, xv := range x.All() {
			yv, ok := y.Get(k)
			if !ok || !sameObject(xv, yv) {
				return false
			}
		}
		return true
	case []any:
		y := b.([]any)
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameObject(x[i], y[i]) {
				return false
			}
		}
	}
	return true
}

func strictlyEmpty(v any) bool {
	switch x := v.(type) {
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case *pyjson.OrderedMap:
		return x.Len() == 0
	}
	return false
}

func (p *parser) initialContainerHasNonCommaTrailingContent() bool {
	if p.index != 0 {
		return true
	}
	var containers []rune
	inString, escaped := false, false
	for i, c := range p.s {
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			containers = append(containers, c)
		case '}', ']':
			if len(containers) == 0 {
				return false
			}
			top := containers[len(containers)-1]
			containers = containers[:len(containers)-1]
			if c != closerOf(top) {
				return false
			}
			if len(containers) == 0 {
				t := i + 1
				for t < len(p.s) && isSpace(p.s[t]) {
					t++
				}
				return t < len(p.s) && p.s[t] != ','
			}
		}
	}
	return false
}

func (p *parser) tryValidSuffix() (bool, any) {
	if p.triedSuffix || !p.empty() {
		return false, nil
	}
	p.triedSuffix = true
	v, end, err := pyjson.RawDecodeRunes(p.s[p.index:])
	if err != nil {
		var de *pyjson.DecodeError
		if errors.As(err, &de) {
			return false, nil
		}
		panic(pyPanic{err})
	}
	p.index += end
	return true, v
}

func (p *parser) tryMissingOpeningObject(delim rune) (bool, any) {
	if p.scrollWS(-p.index) != 0 {
		return false, nil
	}
	off := p.skipTo(one(delim), 1)
	if p.at(off) == eof {
		return false, nil
	}
	off = p.scrollWS(off + 1)
	if p.at(off) != ':' {
		return false, nil
	}
	end := p.scroll(len(p.s)-p.index-1, -1)
	if p.at(end) != '}' {
		return false, nil
	}
	candidate := append([]rune{'{'}, p.s...)
	v, n, err := pyjson.RawDecodeRunes(candidate)
	if err != nil {
		return false, nil
	}
	for _, c := range candidate[n:] {
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' {
			return false, nil
		}
	}
	p.index = len(p.s)
	return true, v
}

func (p *parser) parseJSON() any {
	if len(p.deferred) > 0 {
		d := p.deferred
		p.deferred = nil
		for _, c := range d {
			p.set(c)
		}
		v := p.parseJSON()
		for range d {
			p.reset()
		}
		return v
	}
	checkInitialQuote := p.index == 0 && p.empty()
	for {
		c := p.at(0)
		if c == eof {
			return ""
		}
		if (c == '{' || c == '[') && p.initialContainerHasNonCommaTrailingContent() {
			if ok, v := p.tryValidSuffix(); ok {
				return v
			}
		}
		switch {
		case c == '{':
			p.index++
			return p.parseObject()
		case c == '[':
			p.index++
			return p.parseArray(']')
		case c == '(':
			if !p.empty() || p.topLevelParenthesizedCanStartValue() {
				return p.parseParenthesized()
			}
			p.index++
			continue
		case !p.empty() && (isDelim(c) || isAlpha(c)):
			return p.parseString()
		case !p.empty() && (isDigit(c) || c == '-' || c == '.'):
			return p.parseNumber()
		case c == '#' || c == '/':
			return p.parseComment()
		}
		if isDelim(c) && checkInitialQuote {
			checkInitialQuote = false
			if ok, v := p.tryMissingOpeningObject(c); ok {
				return v
			}
		}
		p.index++
		if p.empty() {
			i := p.index
			for ; i < len(p.s); i++ {
				r := p.s[i]
				if r == '{' || r == '[' || r == '(' || r == '#' || r == '/' || (checkInitialQuote && isDelim(r)) {
					break
				}
			}
			p.index = i
		}
	}
}

func (p *parser) parseParenthesized() any {
	explicit := p.parenthesizedIsExplicitTuple()
	p.index++
	values := p.parseArray(')')
	if explicit || len(values) != 1 {
		return values
	}
	return values[0]
}
