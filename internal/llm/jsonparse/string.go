package jsonparse

import (
	"sort"
	"strings"
)

const lowSmartQuoteSentinel rune = 0

type lookahead struct{ start, match int }

type stringState struct {
	missingQuotes      bool
	doubledQuotes      bool
	lDelim             rune
	rDelim             []rune
	acc                []rune
	unmatchedDelimiter bool
	pendingInline      bool
	inlineStack        []rune
	noFutureDelimiter  bool
	lookahead          map[string]lookahead
	unmatchedBraces    int
	regexClassStart    int
}

func newStringState() *stringState {
	return &stringState{lDelim: '"', rDelim: []rune{'"'}, lookahead: map[string]lookahead{}, regexClassStart: -1}
}

func (st *stringState) outer() rune     { return st.rDelim[0] }
func (st *stringState) active() rune    { return st.rDelim[len(st.rDelim)-1] }
func (st *stringState) inLowSpan() bool { return st.active() == lowSmartQuoteSentinel }
func (st *stringState) pushLow()        { st.rDelim = append(st.rDelim, lowSmartQuoteSentinel) }
func (st *stringState) popLow()         { st.rDelim = st.rDelim[:len(st.rDelim)-1] }

func (st *stringState) last() rune {
	if len(st.acc) == 0 {
		return eof
	}
	return st.acc[len(st.acc)-1]
}

func (st *stringState) appendContent(content []rune) {
	start := len(st.acc)
	st.acc = append(st.acc, content...)
	for off, c := range content {
		switch {
		case c == '{':
			st.unmatchedBraces++
		case c == '}' && st.unmatchedBraces > 0:
			st.unmatchedBraces--
		case c == '[':
			st.regexClassStart = start + off + 1
		case c == ']':
			st.regexClassStart = -1
		}
	}
}

func (st *stringState) replaceTrailingBackslash(content []rune) {
	st.acc = st.acc[:len(st.acc)-1]
	st.appendContent(content)
}

func (p *parser) appendLiteral(st *stringState, c rune) rune {
	st.appendContent(one(c))
	p.index++
	return p.at(0)
}

func (p *parser) parseString() any {
	st, direct, isDirect := p.prepareStringEntry()
	if isDirect {
		return direct
	}
	c := p.scanStringBody(st)
	return p.finalizeString(st, c)
}

func (p *parser) trySimpleQuotedString() (string, bool) {
	if p.at(0) != '"' {
		return "", false
	}
	start := p.index + 1
	end := -1
	for i := max(start, 0); i < len(p.s); i++ {
		if p.s[i] == '"' {
			end = i
			break
		}
	}
	if end == -1 {
		return "", false
	}
	value := p.s[start:end]
	if containsRune(value, '\\') || containsRune(value, '\n') || containsRune(value, '\r') {
		return "", false
	}
	next := end + 1
	for next < len(p.s) && isSpace(p.s[next]) {
		next++
	}
	nc := p.abs(next)
	if next >= len(p.s) {
		nc = eof
	}
	switch p.current() {
	case ctxObjectKey:
		if nc != ':' {
			return "", false
		}
	case ctxObjectValue:
		if nc != ',' && nc != '}' && nc != eof {
			return "", false
		}
	case ctxArray:
		if nc != ',' && nc != ']' && nc != eof {
			return "", false
		}
	default:
		if nc != eof {
			return "", false
		}
	}
	p.index = end + 1
	return str(value), true
}

func (p *parser) parseBooleanOrNull() (any, bool) {
	c := p.at(0)
	start := p.index
	literals := []struct {
		text  string
		value any
	}{{"true", true}, {"false", false}, {"null", nil}, {"none", nil}}
	for _, lit := range literals {
		if !lowerIs(c, rune(lit.text[0])) {
			continue
		}
		p.index = start
		matched := true
		for _, want := range lit.text {
			if !lowerIs(p.at(0), want) {
				matched = false
				break
			}
			p.index++
		}
		if matched {
			if nc := p.at(0); nc == eof || isSpace(nc) || nc == ',' || nc == ')' || nc == ']' || nc == '}' {
				return lit.value, true
			}
		}
	}
	p.index = start
	return nil, false
}

// parseJSONLLMBlock returns false when there is no ```json block or the block parses to False.
func (p *parser) parseJSONLLMBlock() (any, bool) {
	if str(pySlice(p.s, p.index, p.index+7)) != "```json" {
		return nil, false
	}
	i := p.skipTo(one('`'), 7)
	if str(pySlice(p.s, p.index+i, p.index+i+3)) != "```" {
		return nil, false
	}
	p.index += 7
	v := p.parseJSON()
	if b, ok := v.(bool); ok && !b {
		return nil, false
	}
	return v, true
}

func (p *parser) onlyWhitespaceUntil(end int) bool {
	for j := 1; j < end; j++ {
		if c := p.at(j); c != eof && !isSpace(c) {
			return false
		}
	}
	return true
}

func (p *parser) prepareStringEntry() (*stringState, any, bool) {
	c := p.at(0)
	if c == '#' || c == '/' {
		return nil, p.parseComment(), true
	}
	for c != eof && !isDelim(c) && !isAlnum(c) {
		p.index++
		c = p.at(0)
	}
	if c == eof {
		return nil, "", true
	}
	if v, ok := p.trySimpleQuotedString(); ok {
		return nil, v, true
	}
	st := newStringState()
	switch {
	case c == '\'':
		st.lDelim, st.rDelim = '\'', []rune{'\''}
	case c == '“':
		st.lDelim, st.rDelim = '“', []rune{'”'}
	case isAlnum(c):
		if (lowerIs(c, 't') || lowerIs(c, 'f') || lowerIs(c, 'n')) && p.current() != ctxObjectKey {
			if v, found := p.parseBooleanOrNull(); found {
				return st, v, true
			}
		}
		st.missingQuotes = true
	}
	if !st.missingQuotes {
		p.index++
	}
	if p.at(0) == '`' {
		if v, ok := p.parseJSONLLMBlock(); ok {
			return st, v, true
		}
	}
	if p.at(0) == st.lDelim {
		cur := p.current()
		n1 := p.at(1)
		if (cur == ctxObjectKey && n1 == ':') || (cur == ctxObjectValue && (n1 == ',' || n1 == '}')) || (cur == ctxArray && (n1 == ',' || n1 == ']')) {
			p.index++
			return st, "", true
		}
		if n1 == st.lDelim {
			return st, "", true
		}
		r := st.rDelim[0]
		i := p.skipTo(one(r), 1)
		if p.at(i+1) == r {
			st.doubledQuotes = true
			p.index++
		} else {
			if p.at(i) == r {
				outerQuote := p.skipTo(one(r), i+1)
				after := p.at(p.scrollWS(outerQuote + 1))
				if cur == ctxObjectValue && !p.onlyWhitespaceUntil(i) && p.at(outerQuote) == r && (after == ',' || after == '}' || after == eof) {
					st.appendContent(one(st.lDelim))
					st.unmatchedDelimiter = true
					p.index++
					return st, nil, false
				}
			}
			i = p.scrollWS(1)
			nc := p.at(i)
			if isDelim(nc) || nc == '{' || nc == '[' {
				p.index++
				return st, "", true
			}
			if nc != ',' && nc != ']' && nc != '}' {
				p.index++
			}
		}
	}
	return st, nil, false
}

func (p *parser) normalizeEscape(st *stringState, c rune) (bool, rune) {
	active := st.active()
	if st.inLowSpan() && c == '"' {
		st.replaceTrailingBackslash(one(c))
		st.popLow()
		p.index++
		return true, p.at(0)
	}
	if c == '\\' {
		runStart := p.index - 1
		runEnd := p.index + 1
		for runEnd < len(p.s) && p.abs(runEnd) == '\\' {
			runEnd++
		}
		runLen := runEnd - runStart
		next := p.at(runEnd - p.index)
		after := p.at(p.scrollWS(runEnd - p.index + 1))
		if runLen%2 == 0 && (next != active || after == ',' || after == ':' || after == '}' || after == ']' || after == eof) {
			st.replaceTrailingBackslash([]rune(strings.Repeat(`\`, runLen/2)))
			p.index = runEnd
			return true, p.at(0)
		}
	}
	if c == active || c == 't' || c == 'n' || c == 'r' || c == 'b' || c == '\\' {
		m := c
		switch c {
		case 't':
			m = '\t'
		case 'n':
			m = '\n'
		case 'r':
			m = '\r'
		case 'b':
			m = '\b'
		}
		st.replaceTrailingBackslash(one(m))
		p.index++
		next := p.at(0)
		for next != eof && st.last() == '\\' && (next == active || next == '\\') {
			st.replaceTrailingBackslash(one(next))
			p.index++
			next = p.at(0)
		}
		return true, next
	}
	if c == 'u' || c == 'x' {
		n := 2
		if c == 'u' {
			n = 4
		}
		digits := pySlice(p.s, p.index+1, p.index+1+n)
		if len(digits) == n && allHex(digits) {
			var v rune
			for _, d := range digits {
				v = v<<4 | hexValue(d)
			}
			st.replaceTrailingBackslash(one(v))
			p.index += 1 + n
			return true, p.at(0)
		}
	} else if c == '„' || (isDelim(c) && c != active) {
		st.replaceTrailingBackslash(one(c))
		p.index++
		return true, p.at(0)
	}
	return false, c
}

func allHex(rs []rune) bool {
	for _, r := range rs {
		if hexValue(r) < 0 {
			return false
		}
	}
	return true
}

func hexValue(r rune) rune {
	switch {
	case r >= '0' && r <= '9':
		return r - '0'
	case r >= 'a' && r <= 'f':
		return r - 'a' + 10
	case r >= 'A' && r <= 'F':
		return r - 'A' + 10
	}
	return -1
}

func (p *parser) braceBeforeCodeFenceBelongsToString(st *stringState, fenceIdx int) bool {
	quoteSearch := fenceIdx + 3
	nextContent := p.scrollCommentPrefixedMemberStart(quoteSearch)
	keepPostFence := false
	if isOpener(p.at(nextContent)) {
		if end, ok := p.skipInlineContainer(nextContent); ok {
			if p.postFenceContainerStartsNextMember(end) {
				return false
			}
			keepPostFence = true
			quoteSearch = end
		}
	}
	outer := st.outer()
	q := p.skipTo(one(outer), quoteSearch)
	for p.at(q) == outer {
		after := p.at(p.scrollWS(q + 1))
		if after == ',' || after == '}' || after == ']' || after == eof {
			if keepPostFence {
				st.pendingInline = true
			}
			return true
		}
		q = p.skipTo(one(outer), q+1)
	}
	return false
}

func matchingDelimiter(d rune) rune {
	if d == '“' {
		return '”'
	}
	return d
}

func (p *parser) bareKeyFollowedByColon(idx int) bool {
	c := p.at(idx)
	if c == eof || (!isAlnum(c) && c != '_') {
		return false
	}
	for {
		c = p.at(idx)
		if c == eof || (!isAlnum(c) && c != '_' && c != '-') {
			break
		}
		idx++
	}
	return p.at(p.scrollWS(idx)) == ':'
}

func (p *parser) postFenceContainerStartsNextMember(end int) bool {
	afterIdx := p.scrollWS(end)
	after := p.at(afterIdx)
	if after == '}' || after == eof {
		return true
	}
	if after != ',' {
		return false
	}
	next := p.scrollCommentPrefixedMemberStart(afterIdx + 1)
	if c := p.at(next); c == '}' || c == eof {
		return true
	}
	return p.objectMemberStartsAt(next)
}

func (p *parser) startsNestedInlineContainer(idx int) bool {
	opening := p.at(idx)
	for prev := idx - 1; prev >= 0; prev-- {
		pc := p.at(prev)
		if pc == eof {
			return true
		}
		if isSpace(pc) {
			continue
		}
		if isOpener(pc) {
			return true
		}
		if pc != ',' && pc != ':' {
			return false
		}
		nextIdx := p.scrollWS(idx + 1)
		nc := p.at(nextIdx)
		if opening == '[' || opening == '(' {
			return nc == ']' || nc == ')' || isDelim(nc) || nc == '-' || isOpener(nc) || nc == 't' || nc == 'f' || nc == 'n' || isDigit(nc)
		}
		if opening != '{' {
			return false
		}
		if nc == '}' || isDelim(nc) {
			return true
		}
		return pc == ':' && p.bareKeyFollowedByColon(nextIdx)
	}
	return true
}

func (p *parser) skipInlineContainer(idx int) (int, bool) {
	opening := p.at(idx)
	if !isOpener(opening) {
		return idx, true
	}
	stack := []rune{closerOf(opening)}
	i := idx + 1
	for len(stack) > 0 {
		c := p.at(i)
		if c == eof {
			return 0, false
		}
		switch {
		case isDelim(c):
			end := matchingDelimiter(c)
			i = p.skipTo(one(end), i+1)
			if p.at(i) != end {
				return 0, false
			}
		case isOpener(c) && p.startsNestedInlineContainer(i):
			stack = append(stack, closerOf(c))
		case c == stack[len(stack)-1]:
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1, true
			}
		}
		i++
	}
	return 0, false
}

func (p *parser) scrollCommentPrefixedMemberStart(idx int) int {
	idx = p.scrollWS(idx)
	for {
		c := p.at(idx)
		if c == '#' {
			for c != eof && c != '\n' && c != '\r' {
				idx++
				c = p.at(idx)
			}
			idx = p.scrollWS(idx)
			continue
		}
		if c == '/' {
			next := p.at(idx + 1)
			if next == '/' {
				idx += 2
				c = p.at(idx)
				for c != eof && c != '\n' && c != '\r' {
					idx++
					c = p.at(idx)
				}
				idx = p.scrollWS(idx)
				continue
			}
			if next == '*' {
				idx += 2
				for {
					c = p.at(idx)
					if c == eof {
						return idx
					}
					if c == '*' && p.at(idx+1) == '/' {
						idx += 2
						break
					}
					idx++
				}
				idx = p.scrollWS(idx)
				continue
			}
		}
		return idx
	}
}

func (p *parser) quotedObjectMemberFollows(quoteIdx int) bool {
	comma := p.scrollWS(quoteIdx + 1)
	if p.at(comma) != ',' {
		return false
	}
	return p.objectMemberStartsAt(p.scrollCommentPrefixedMemberStart(comma + 1))
}

func (p *parser) objectMemberStartsAt(idx int) bool {
	c := p.at(idx)
	if c == '}' || c == eof {
		return false
	}
	if isDelim(c) {
		end := matchingDelimiter(c)
		keyEnd := p.skipTo(one(end), idx+1)
		if p.at(keyEnd) != end {
			return false
		}
		return p.at(p.scrollWS(keyEnd+1)) == ':'
	}
	if isAlnum(c) || c == '_' {
		return p.bareKeyFollowedByColon(idx)
	}
	return false
}

// handleRightDelimiterCandidate returns (handled, char, shouldBreak).
func (p *parser) handleRightDelimiterCandidate(st *stringState, c rune) (bool, rune, bool) {
	outer := st.outer()
	if st.doubledQuotes && p.at(1) == outer {
		p.index++
		return true, c, false
	}
	if st.missingQuotes && p.current() == ctxObjectValue {
		i := 1
		nc := p.at(i)
		for nc != eof && nc != outer && nc != st.lDelim {
			i++
			nc = p.at(i)
		}
		if nc != eof {
			i = p.scrollWS(i + 1)
			if p.at(i) == ':' {
				p.index--
				return false, p.at(0), true
			}
		}
		return false, c, false
	}
	if st.unmatchedDelimiter {
		st.unmatchedDelimiter = false
		return true, p.appendLiteral(st, c), false
	}
	i := 1
	nc := p.at(i)
	checkComma := true
	for nc != eof && nc != outer && nc != st.lDelim {
		if checkComma && isAlpha(nc) {
			checkComma = false
		}
		if (p.inCtx(ctxObjectKey) && (nc == ':' || nc == '}')) ||
			(p.inCtx(ctxObjectValue) && nc == '}') ||
			(p.inCtx(ctxArray) && (nc == ']' || nc == ',')) ||
			(checkComma && p.current() == ctxObjectValue && nc == ',') {
			break
		}
		i++
		nc = p.at(i)
	}
	if nc == ',' && p.current() == ctxObjectValue {
		i++
		i = p.skipTo(one(outer), i)
		i++
		i = p.scrollWS(i)
		if nc = p.at(i); nc == '}' || nc == ',' {
			return true, p.appendLiteral(st, c), false
		}
	} else if nc == outer && p.at(i-1) != '\\' {
		if p.onlyWhitespaceUntil(i) && (p.current() != ctxObjectValue || !p.quotedObjectMemberFollows(i)) {
			return false, c, true
		}
		switch p.current() {
		case ctxObjectValue:
			if p.quotedObjectMemberFollows(i) {
				return true, p.appendLiteral(st, c), false
			}
			i = p.skipTo(one(outer), i+1)
			i++
			nc = p.at(i)
			for nc != eof && nc != ':' {
				if nc == ',' || nc == ']' || nc == '}' || (nc == outer && p.at(i-1) != '\\') {
					break
				}
				i++
				nc = p.at(i)
			}
			if nc != ':' {
				st.unmatchedDelimiter = !st.unmatchedDelimiter
				return true, p.appendLiteral(st, c), false
			}
		case ctxArray:
			if p.arrayQuotesPairUp(outer, i) {
				st.unmatchedDelimiter = !st.unmatchedDelimiter
				return true, p.appendLiteral(st, c), false
			}
			return false, c, true
		case ctxObjectKey:
			return true, p.appendLiteral(st, c), false
		}
	}
	return false, c, false
}

func (p *parser) cachedSkipTo(st *stringState, targets []rune, idx int) int {
	key := string(targets)
	start := p.index + idx
	if c, ok := st.lookahead[key]; ok {
		if c.match < 0 && start >= c.start {
			return len(p.s) - p.index
		}
		if c.match >= 0 && c.start <= start && start <= c.match {
			return c.match - p.index
		}
	}
	off := p.skipTo(targets, idx)
	if p.at(off) == eof {
		st.lookahead[key] = lookahead{start, -1}
		return off
	}
	m := p.index + off
	if m == 0 || p.abs(m-1) != '\\' {
		st.lookahead[key] = lookahead{start, m}
	}
	return off
}

func isPlainStringRune(r rune) bool {
	return !strings.ContainsRune("\"'\\„“”{}[](),:`", r)
}

func (p *parser) scanStringBody(st *stringState) rune {
	outer := st.outer()
	cached := func(targets []rune, idx int) int { return p.cachedSkipTo(st, targets, idx) }
	c := p.at(0)
	for c != eof && (c != outer || st.inLowSpan()) {
		if st.missingQuotes {
			if p.current() == ctxObjectKey && (c == ':' || isSpace(c)) {
				break
			}
			if p.current() == ctxArray && (c == ']' || c == ',') {
				break
			}
		}
		if c == '„' && st.last() != '\\' {
			st.pushLow()
			c = p.appendLiteral(st, c)
			continue
		}
		if st.inLowSpan() && c == '”' {
			st.popLow()
			c = p.appendLiteral(st, c)
			continue
		}
		if (st.pendingInline || (p.current() == ctxObjectValue && c == '{' && p.at(-1) != '\\' && p.bareKeyFollowedByColon(p.scrollWS(1)))) &&
			isOpener(c) && st.last() != '\\' {
			if end, ok := p.skipInlineContainer(0); ok {
				st.pendingInline = false
				st.inlineStack = nil
				st.appendContent(pySlice(p.s, p.index, p.index+end))
				p.index += end
				c = p.at(0)
				continue
			}
		}
		if p.current() == ctxObjectValue && c == ',' && !st.pendingInline && len(st.inlineStack) == 0 {
			class := "string"
			if !st.noFutureDelimiter {
				class = p.classifyObjectValueComma(cached)
			}
			if class == "member" {
				break
			}
			if class == "string_no_future_delimiter" {
				st.noFutureDelimiter = true
			}
			st.pendingInline = class == "container"
			c = p.appendLiteral(st, c)
			continue
		}
		var keep bool
		st.pendingInline, keep = updateInlineContainerStack(c, st.pendingInline, &st.inlineStack)
		if keep {
			c = p.appendLiteral(st, c)
			continue
		}
		if p.current() == ctxObjectValue && c == '}' && st.last() != outer {
			if st.unmatchedBraces > 0 {
				c = p.appendLiteral(st, c)
				continue
			}
			missing := true
			p.skipWS()
			if p.at(1) == '\\' {
				missing = false
			}
			i := cached(one(outer), 1)
			if nc := p.at(i); nc != eof {
				i = p.scrollWS(i + 1)
				nc = p.at(i)
				if nc == eof || nc == ',' || nc == '}' {
					missing = false
				} else {
					i = p.skipTo(one(st.lDelim), i)
					if nc = p.at(i); nc == eof {
						missing = false
					} else {
						i = p.scrollWS(i + 1)
						if nc = p.at(i); nc != eof && nc != ':' {
							missing = false
						}
					}
				}
			} else {
				i = cached(one(':'), 1)
				if p.at(i) != eof {
					break
				}
				i = p.scrollWS(1)
				if j := p.skipTo(one('}'), i); j-i > 1 {
					missing = false
				}
			}
			if missing {
				break
			}
		}
		if c == ']' && p.inCtx(ctxArray) && st.last() != outer {
			if p.at(cached(one(outer), 0)) == eof {
				break
			}
		}
		if p.current() == ctxObjectValue && c == '}' {
			i := p.scrollWS(1)
			nc := p.at(i)
			if nc == '`' && p.at(i+1) == '`' && p.at(i+2) == '`' {
				if p.braceBeforeCodeFenceBelongsToString(st, i) {
					c = p.appendLiteral(st, c)
					continue
				}
				break
			}
			if nc == eof {
				break
			}
		}
		st.appendContent(one(c))
		p.index++
		if c != '\\' && (!st.missingQuotes || p.current() != ctxObjectKey) {
			end := p.index
			for end < len(p.s) && isPlainStringRune(p.s[end]) {
				end++
			}
			if end > p.index {
				st.acc = append(st.acc, p.s[p.index:end]...)
				p.index = end
			}
		}
		c = p.at(0)
		if c == eof {
			break
		}
		if st.last() == '\\' {
			var handled bool
			handled, c = p.normalizeEscape(st, c)
			if handled {
				continue
			}
		}
		if c == ':' && !st.missingQuotes && p.current() == ctxObjectKey {
			i := p.skipTo(one(st.lDelim), 1)
			if p.at(i) != eof {
				i = p.skipTo(one(outer), i+1)
				if p.at(i) != eof {
					i = p.scrollWS(i + 1)
					if ch := p.at(i); ch == ',' || ch == '}' {
						break
					}
				}
			} else {
				break
			}
		}
		if st.inLowSpan() && c == '"' {
			st.popLow()
			c = p.appendLiteral(st, c)
			continue
		}
		if c == outer && p.current() == ctxObjectValue && p.quoteBelongsToRegexCharacterClass(st) {
			c = p.appendLiteral(st, c)
			continue
		}
		if c == outer && len(st.acc) > 0 && st.last() != '\\' {
			var brk bool
			_, c, brk = p.handleRightDelimiterCandidate(st, c)
			if brk {
				break
			}
		}
	}
	return c
}

func (p *parser) quoteBelongsToRegexCharacterClass(st *stringState) bool {
	start := st.regexClassStart
	if start < 0 {
		return false
	}
	for _, c := range pySlice(st.acc, start, len(st.acc)) {
		if isSpace(c) {
			return false
		}
	}
	return p.at(p.skipTo(one(']'), 1)) == ']'
}

func updateInlineContainerStack(c rune, pending bool, stack *[]rune) (bool, bool) {
	if c == '{' || c == '[' {
		if pending {
			*stack = append(*stack, c)
			return false, false
		}
		if len(*stack) > 0 {
			*stack = append(*stack, c)
		}
	}
	if n := len(*stack); n > 0 && ((c == '}' && (*stack)[n-1] == '{') || (c == ']' && (*stack)[n-1] == '[')) {
		*stack = (*stack)[:n-1]
		return pending, true
	}
	return pending, false
}

func (p *parser) finalizeString(st *stringState, c rune) any {
	outer := st.outer()
	if c != eof && st.missingQuotes && p.current() == ctxObjectKey && isSpace(c) {
		p.skipWS()
		if nc := p.at(0); nc != ':' && nc != ',' {
			return ""
		}
	}
	acc := st.acc
	if c != outer {
		acc = rstrip(acc)
	} else {
		p.index++
	}
	if st.missingQuotes || (len(acc) > 0 && acc[len(acc)-1] == '\n') {
		acc = rstrip(acc)
	}
	return str(acc)
}

func (p *parser) arrayQuotesPairUp(delim rune, quoteIdx int) bool {
	quoteIndex := p.index + quoteIdx
	scan := p.arrayQuoteScan
	if scan == nil || scan.version != p.version || scan.delim != delim || quoteIndex < scan.start || quoteIndex >= scan.end {
		var positions []int
		i := quoteIdx
		for {
			i = p.skipTo([]rune{delim, ']'}, i+1)
			if p.at(i) != delim {
				break
			}
			positions = append(positions, p.index+i)
		}
		scan = &quoteScan{p.version, delim, quoteIndex, p.index + i, positions}
		p.arrayQuoteScan = scan
	}
	following := len(scan.positions) - sort.SearchInts(scan.positions, quoteIndex+1)
	return following%2 == 1
}

func (p *parser) classifyObjectValueComma(skip func([]rune, int) int) string {
	nextIdx := p.scrollWS(1)
	nc := p.at(nextIdx)
	if nc == '}' || nc == eof {
		return "member"
	}
	if isDelim(nc) {
		keyEnd := p.skipTo(one(nc), nextIdx+1)
		if p.at(keyEnd) == eof {
			return "string"
		}
		if p.at(p.scrollWS(keyEnd+1)) == ':' {
			return "member"
		}
		return "string"
	}
	bareKeyEnd := func(i int) int {
		for {
			k := p.at(i)
			if k == eof || (!isAlnum(k) && k != '_' && k != '-') {
				return i
			}
			i++
		}
	}
	if nc == '`' {
		if p.at(p.scrollWS(bareKeyEnd(nextIdx+1))) == ':' {
			return "member"
		}
		return "string"
	}
	if isAlnum(nc) || nc == '_' {
		k := p.scrollWS(bareKeyEnd(nextIdx))
		if p.at(k) == ':' && p.bareMemberHasRecoverableValue(k+1, skip) {
			return "member"
		}
	}
	if nc == '{' || nc == '[' {
		return "container"
	}
	specialIdx := skip([]rune{'"', '\'', '“', '”', '{', '['}, nextIdx)
	special := p.at(specialIdx)
	if special == eof {
		return "string_no_future_delimiter"
	}
	if special == '{' || special == '[' {
		return "string"
	}
	keyEnd := skip(one(special), specialIdx+1)
	if p.at(keyEnd) == eof {
		return "string"
	}
	if p.at(p.scrollWS(keyEnd+1)) == ':' {
		return "member"
	}
	return "string"
}

func (p *parser) bareMemberHasRecoverableValue(valueIdx int, skip func([]rune, int) int) bool {
	start := p.scrollWS(valueIdx)
	c := p.at(start)
	if isDelim(c) || c == '{' || c == '[' || c == '-' || isDigit(c) {
		return true
	}
	for _, lit := range []string{"true", "false", "null"} {
		match := true
		for off, ch := range lit {
			if p.at(start+off) != ch {
				match = false
				break
			}
		}
		if match {
			if end := p.at(start + len(lit)); end == eof || isSpace(end) || end == ',' || end == '}' || end == ']' {
				return true
			}
		}
	}
	return p.at(skip([]rune{'"', '\'', '“', '”', '}'}, start)) == '}'
}
