package jsonparse

import (
	"errors"
	"math/big"
	"strconv"
	"strings"
)

const maxIntDigits = 4300

func isNumberChar(c rune) bool { return (c >= '0' && c <= '9') || strings.ContainsRune("-.eE/,_", c) }

func (p *parser) parseNumber() any {
	start := p.index
	var ns []rune
	c := p.at(0)
	isArray := p.current() == ctxArray
	for c != eof && (isNumberChar(c) || (c == '+' && len(ns) > 0 && (ns[len(ns)-1] == 'e' || ns[len(ns)-1] == 'E'))) && (!isArray || c != ',') {
		if p.current() == ctxObjectValue && c == ',' && p.at(1) == ',' {
			off := 2
			for isSpace(p.at(off)) {
				off++
			}
			digitStart := off
			for nc := p.at(off); nc >= '0' && nc <= '9'; nc = p.at(off) {
				off++
			}
			if off > digitStart {
				for isSpace(p.at(off)) {
					off++
				}
				if p.at(off) == ',' {
					next := off + 1
					for isSpace(p.at(next)) {
						next++
					}
					if nc := p.at(next); nc == '"' || nc == '\'' {
						p.index += off
					}
				}
			}
			break
		}
		if c != '_' {
			ns = append(ns, c)
		}
		p.index++
		c = p.at(0)
	}
	if isAlpha(p.at(0)) {
		p.index = start
		return p.parseString()
	}
	trailingComma := len(ns) > 0 && ns[len(ns)-1] == ','
	if trailingComma {
		ns = ns[:len(ns)-1]
		p.index--
	}
	expStart := len(ns) - 1
	if len(ns) > 0 && (ns[len(ns)-1] == '+' || ns[len(ns)-1] == '-') {
		expStart--
	}
	repairedExp := false
	if expStart > 0 && (ns[expStart] == 'e' || ns[expStart] == 'E') {
		if _, ok := pyFloat(string(ns[:expStart])); ok {
			ns = ns[:expStart]
			repairedExp = true
		}
	}
	if !repairedExp && !trailingComma && len(ns) > 0 && strings.ContainsRune("+-eE/", ns[len(ns)-1]) {
		ns = ns[:len(ns)-1]
		p.index--
	}
	s := string(ns)
	if strings.ContainsRune(s, ',') {
		return s
	}
	if strings.ContainsAny(s, ".eE") {
		if f, ok := pyFloat(s); ok {
			return f
		}
		return s
	}
	if v, ok := pyInt(s); ok {
		return v
	}
	return s
}

// pyFloat is float(s) for s made of ASCII digits, signs, '.', 'e', 'E', '/' and ','.
func pyFloat(s string) (float64, bool) {
	if strings.ContainsAny(s, "/,") {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return f, true
}

// pyInt is int(s) for s made of ASCII digits, '-' and '/', with CPython's 4300-digit limit.
func pyInt(s string) (any, bool) {
	digits := strings.TrimPrefix(s, "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" || len(digits) > maxIntDigits {
		return nil, false
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v, true
	}
	b, ok := new(big.Int).SetString(s, 10)
	return b, ok
}
