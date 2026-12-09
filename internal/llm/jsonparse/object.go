package jsonparse

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func (p *parser) parseObject() any {
	obj := pyjson.NewOrderedMap()
	start := p.index
	parsingObjectValue := p.current() == ctxObjectValue
	for {
		p.skipWSAndComments()
		c := p.at(0)
		if c == eof || c == '}' {
			break
		}
		if c == ',' {
			p.index++
			continue
		}
		if c == ':' {
			p.index++
		}
		key, rollback := p.parseObjectKey(obj)
		if _, dup := obj.Get(key); dup && p.inCtx(ctxArray) && !parsingObjectValue && p.shouldSplitDuplicateObject(rollback) {
			p.index = rollback - 1
			s := slices.Concat(pySlice(p.s, 0, p.index+1), []rune{'{'}, pySlice(p.s, p.index+1, len(p.s)))
			p.mutate(s)
			break
		}
		p.skipWSAndComments()
		if c = p.at(0); c == eof || c == '}' {
			continue
		}
		p.index++
		obj.Set(key, p.parseObjectValue())
		if c = p.at(0); c == ',' || c == '\'' || c == '"' {
			p.index++
		}
		if p.at(0) == ']' && p.inCtx(ctxArray) {
			p.index--
			break
		}
	}
	p.index++
	if ok, v := p.repairEmptyObject(obj, start); ok {
		return v
	}
	return p.completeObject(obj)
}

func (p *parser) parseObjectKey(obj *pyjson.OrderedMap) (string, int) {
	key := ""
	rollback := p.index
	p.set(ctxObjectKey)
	defer p.reset()
	for p.at(0) != eof {
		rollback = p.index
		if p.at(0) == '[' && key == "" && p.mergeObjectArrayContinuation(obj) {
			continue
		}
		raw := p.parseString()
		s, ok := raw.(string)
		if !ok {
			raise("AssertionError", "")
		}
		key = s
		if key == "" {
			p.skipWSAndComments()
		}
		if key != "" || p.at(0) == ':' || p.at(0) == '}' {
			break
		}
	}
	return key, rollback
}

func sharedRowLength(rows []any) (int, bool) {
	length, seen := 0, false
	for _, item := range rows {
		if l, ok := item.([]any); ok {
			if !seen {
				length, seen = len(l), true
			} else if len(l) != length {
				return 0, false
			}
		}
	}
	return length, seen
}

func (p *parser) mergeObjectArrayContinuation(obj *pyjson.OrderedMap) bool {
	keys := obj.Keys()
	if len(keys) == 0 || keys[len(keys)-1] == "" {
		return false
	}
	prevKey := keys[len(keys)-1]
	prevAny, _ := obj.Get(prevKey)
	prev, ok := prevAny.([]any)
	if !ok {
		return false
	}
	p.index++
	newArray := p.parseArray(']')
	if expected, ok := sharedRowLength(prev); ok && expected != 0 {
		var tail []any
		for len(prev) > 0 {
			if _, isList := prev[len(prev)-1].([]any); isList {
				break
			}
			tail = append(tail, prev[len(prev)-1])
			prev = prev[:len(prev)-1]
		}
		if len(tail) > 0 {
			slices.Reverse(tail)
			if len(tail)%expected == 0 {
				for i := 0; i < len(tail); i += expected {
					prev = append(prev, slices.Clone(tail[i:i+expected]))
				}
			} else {
				prev = append(prev, tail...)
			}
		}
		if len(newArray) > 0 {
			if allLists(newArray) {
				prev = append(prev, newArray...)
			} else {
				prev = append(prev, newArray)
			}
		}
	} else if inner, isList := singleList(newArray); isList {
		prev = append(prev, inner...)
	} else {
		prev = append(prev, newArray...)
	}
	obj.Set(prevKey, slices.Clip(prev))
	p.skipWSAndComments()
	if p.at(0) == ',' {
		p.index++
	}
	p.skipWSAndComments()
	return true
}

func allLists(items []any) bool {
	for _, item := range items {
		if _, ok := item.([]any); !ok {
			return false
		}
	}
	return true
}

func singleList(items []any) ([]any, bool) {
	if len(items) != 1 {
		return nil, false
	}
	l, ok := items[0].([]any)
	return l, ok
}

func (p *parser) shouldSplitDuplicateObject(rollback int) bool {
	lookback := rollback - p.index - 1
	prev := p.at(lookback)
	for prev != eof && isSpace(prev) {
		lookback--
		prev = p.at(lookback)
	}
	keyStart := p.at(rollback - p.index)
	next := p.at(p.scrollWS(0))
	return !isDelim(keyStart) || prev != ',' || next != ':'
}

func (p *parser) parseObjectValue() any {
	p.set(ctxObjectValue)
	defer p.reset()
	p.skipWSAndComments()
	if c := p.at(0); c == ',' || c == '}' {
		return ""
	}
	return p.parseJSON()
}

func stripCommentsForEmptyObject(body []rune) []rune {
	var out []rune
	inQuote := eof
	backslashes := 0
	n := len(body)
	for i := 0; i < n; {
		c := body[i]
		next := eof
		if i+1 < n {
			next = body[i+1]
		}
		if c == '\\' {
			backslashes++
			out = append(out, c)
			i++
			continue
		}
		if inQuote != eof {
			out = append(out, c)
			if c == inQuote && backslashes%2 == 0 {
				inQuote = eof
			}
			backslashes = 0
			i++
			continue
		}
		if isDelim(c) && backslashes%2 == 0 {
			inQuote = c
			out = append(out, c)
			backslashes = 0
			i++
			continue
		}
		backslashes = 0
		if c == '#' || (c == '/' && next == '/') {
			if c == '/' {
				i += 2
			} else {
				i++
			}
			for i < n && body[i] != '\n' && body[i] != '\r' {
				i++
			}
			continue
		}
		if c == '/' && next == '*' {
			i += 2
			for i < n-1 && (body[i] != '*' || body[i+1] != '/') {
				i++
			}
			i = min(i+2, n)
			continue
		}
		out = append(out, c)
		i++
	}
	return out
}

func hasPrefixRunes(s []rune, prefix string) bool {
	pr := []rune(prefix)
	return len(s) >= len(pr) && slices.Equal(s[:len(pr)], pr)
}

func containsRunes(s []rune, sub string) bool {
	sr := []rune(sub)
	for i := 0; i+len(sr) <= len(s); i++ {
		if slices.Equal(s[i:i+len(sr)], sr) {
			return true
		}
	}
	return false
}

func replaceRunes(s []rune, old, repl string) []rune {
	or, rr := []rune(old), []rune(repl)
	var out []rune
	for i := 0; i < len(s); {
		if i+len(or) <= len(s) && slices.Equal(s[i:i+len(or)], or) {
			out = append(out, rr...)
			i += len(or)
			continue
		}
		out = append(out, s[i])
		i++
	}
	return out
}

// classifyEmptyObject returns "keep", "object" (with the normalized object text) or "array".
func (p *parser) classifyEmptyObject(start int) (string, []rune) {
	attempted := pySlice(p.s, start-1, p.index+1)
	body := pySlice(attempted, 1, len(attempted))
	if len(body) > 0 && body[len(body)-1] == '}' {
		body = body[:len(body)-1]
	}
	body = lstrip(body)
	if len(body) == 0 {
		return "keep", nil
	}
	if (hasPrefixRunes(body, `\"`) && containsRunes(body, `\":`)) || (hasPrefixRunes(body, `\'`) && containsRunes(body, `\':`)) {
		return "object", replaceRunes(replaceRunes(attempted, `\"`, `"`), `\'`, `'`)
	}
	body = lstrip(stripCommentsForEmptyObject(body))
	if len(body) == 0 {
		return "keep", nil
	}
	inQuote := eof
	backslashes := 0
	for _, c := range body {
		if c == '\\' {
			backslashes++
			continue
		}
		switch {
		case inQuote != eof:
			if c == inQuote && backslashes%2 == 0 {
				inQuote = eof
			}
		case isDelim(c) && backslashes%2 == 0:
			inQuote = c
		case c == ':' && backslashes%2 == 0:
			return "keep", nil
		}
		backslashes = 0
	}
	return "array", nil
}

func (p *parser) repairEmptyObject(obj *pyjson.OrderedMap, start int) (bool, any) {
	if obj.Len() > 0 || p.index-start <= 2 {
		return false, nil
	}
	body := pySlice(p.s, start, p.index-1)
	if p.at(-1) == '}' && len(lstrip(rstrip(stripCommentsForEmptyObject(body)))) == 0 {
		return false, nil
	}
	kind, normalized := p.classifyEmptyObject(start)
	switch kind {
	case "object":
		end := p.index + 1
		p.mutate(slices.Concat(pySlice(p.s, 0, start-1), normalized, pySlice(p.s, end, len(p.s))))
		p.index = start
		p.set(ctxObjectKey)
		v := p.parseObject()
		p.reset()
		p.deferred = append(p.deferred, ctxObjectKey)
		return true, v
	case "array":
		p.index = start
		p.set(ctxObjectKey)
		v := p.parseArray(']')
		p.reset()
		p.deferred = append(p.deferred, ctxObjectKey)
		return true, v
	}
	return false, nil
}

func (p *parser) completeObject(obj *pyjson.OrderedMap) any {
	if !p.empty() {
		if p.at(0) == '}' && p.current() != ctxObjectKey && p.current() != ctxObjectValue {
			p.index++
		}
		return obj
	}
	p.skipWS()
	if p.at(0) == ',' {
		p.index++
		p.skipWS()
		if isDelim(p.at(0)) {
			if more, ok := p.parseObject().(*pyjson.OrderedMap); ok {
				for k, v := range more.All() {
					obj.Set(k, v)
				}
			}
		}
	}
	return obj
}
