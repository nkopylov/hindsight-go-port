package jsonparse

func (p *parser) skipComment() {
	c := p.at(0)
	switch {
	case c == '#' || (c == '/' && p.at(1) == '/'):
		term := []rune{'\n', '\r'}
		if c == '#' {
			if p.inCtx(ctxArray) {
				term = append(term, ']')
			}
			if p.inCtx(ctxObjectValue) {
				term = append(term, '}')
			}
			if p.inCtx(ctxObjectKey) {
				term = append(term, ':')
			}
		}
		for c != eof && !containsRune(term, c) {
			p.index++
			c = p.at(0)
		}
	case c == '/' && p.at(1) == '*':
		p.index += 2
		prev := '*'
		for {
			c = p.at(0)
			if c == eof {
				break
			}
			p.index++
			if prev == '*' && c == '/' {
				break
			}
			prev = c
		}
	case c == '/':
		p.index++
	}
}

func (p *parser) parseComment() any {
	for {
		p.skipComment()
		if !p.empty() {
			return ""
		}
		p.skipWS()
		if c := p.at(0); c != '#' && c != '/' {
			return p.parseJSON()
		}
	}
}
