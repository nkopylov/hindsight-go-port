package jsonparse

import "github.com/nkopylov/hindsight-go-port/internal/pyjson"

func (p *parser) parseArray(closing rune) []any {
	arrayIsObjectValue := p.current() == ctxObjectValue
	closedBeforeParentMember := false
	arr := []any{}
	p.set(ctxArray)
	for {
		p.skipWSAndComments()
		c := p.at(0)
		if c == eof || c == closing || c == '}' {
			break
		}
		if c == ',' {
			p.index++
			continue
		}
		var value any
		if isDelim(c) {
			i := p.skipTo(one(c), 1)
			i = p.scrollWS(i + 1)
			if p.at(i) == ':' {
				if arrayIsObjectValue && len(arr) > 0 && allScalars(arr) {
					closedBeforeParentMember = true
					break
				}
				value = p.parseObject()
			} else {
				value = p.parseString()
			}
		} else {
			value = p.parseJSON()
		}
		if strictlyEmpty(value) && p.at(0) != closing && p.at(0) != ',' {
			p.index++
		} else if s, ok := value.(string); ok && s == "..." && p.at(-1) == '.' {
		} else {
			arr = append(arr, value)
		}
	}
	if !closedBeforeParentMember {
		p.index++
	}
	p.reset()
	return arr
}

func allScalars(arr []any) bool {
	for _, item := range arr {
		switch item.(type) {
		case []any, *pyjson.OrderedMap:
			return false
		}
	}
	return true
}
