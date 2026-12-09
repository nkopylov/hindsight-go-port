package jsonparse

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func (p *parser) parenthesizedIsExplicitTuple() bool {
	n := len(p.s)
	nested, squares, braces := 0, 0, 0
	inQuote := eof
	backslashes := 0
	sawTop := false
	for i := p.index + 1; i < n; i++ {
		ch := p.s[i]
		if ch == '\\' {
			backslashes++
			continue
		}
		if inQuote != eof {
			if ch == inQuote && backslashes%2 == 0 {
				inQuote = eof
			}
			backslashes = 0
			continue
		}
		if isDelim(ch) && backslashes%2 == 0 {
			inQuote = ch
			sawTop = sawTop || (nested == 0 && squares == 0 && braces == 0)
			backslashes = 0
			continue
		}
		backslashes = 0
		top := nested == 0 && squares == 0 && braces == 0
		if !isSpace(ch) && ch != ',' && ch != ')' && top {
			sawTop = true
		}
		switch {
		case ch == '(':
			nested++
		case ch == ')':
			if top {
				return !sawTop
			}
			if nested > 0 {
				nested--
			}
		case ch == '[':
			squares++
		case ch == ']' && squares > 0:
			squares--
		case ch == '{':
			braces++
		case ch == '}' && braces > 0:
			braces--
		case ch == ',' && top:
			return true
		}
	}
	return !sawTop
}

func (p *parser) topLevelParenthesizedCanStartValue() bool {
	for i := p.index - 1; i >= 0; i-- {
		ch := p.s[i]
		if ch == '\n' || ch == '\r' {
			break
		}
		if !isSpace(ch) {
			return false
		}
	}
	idx := p.scrollWS(1)
	first := p.at(idx)
	if first == eof {
		return false
	}
	inner := pyfmt.Lower(str(pySlice(p.s, p.index+idx, p.index+idx+5)))
	innerRunes := []rune(inner)
	head := func(k int) string { return string(innerRunes[:min(k, len(innerRunes))]) }
	if !strings.ContainsRune("){[(", first) && !isDelim(first) && !isDigit(first) && first != '-' && first != '.' &&
		head(4) != "true" && head(4) != "null" && head(4) != "none" && head(5) != "false" {
		return false
	}
	n := len(p.s)
	nested, squares, braces := 0, 0, 0
	inQuote := eof
	backslashes := 0
	for i := p.index + 1; i < n; i++ {
		ch := p.s[i]
		if ch == '\\' {
			backslashes++
			continue
		}
		if inQuote != eof {
			if ch == inQuote && backslashes%2 == 0 {
				inQuote = eof
			}
			backslashes = 0
			continue
		}
		if isDelim(ch) && backslashes%2 == 0 {
			inQuote = ch
			backslashes = 0
			continue
		}
		backslashes = 0
		switch {
		case ch == '(':
			nested++
		case ch == ')':
			if nested == 0 && squares == 0 && braces == 0 {
				for i++; i < n; i++ {
					t := p.s[i]
					if t == '\n' || t == '\r' {
						return true
					}
					if !isSpace(t) {
						return false
					}
				}
				return true
			}
			nested--
		case ch == '[':
			squares++
		case ch == ']' && squares > 0:
			squares--
		case ch == '{':
			braces++
		case ch == '}' && braces > 0:
			braces--
		}
	}
	return true
}
