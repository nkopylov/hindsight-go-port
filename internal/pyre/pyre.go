// Package pyre reproduces the Unicode character classes of CPython 3.12's re module (\w \d \s \b)
// and runs Python patterns, lookarounds included, on regexp2 with those classes.
package pyre

import (
	"strings"
	"unicode"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

//go:generate go run ./internal/gentables

// IsWord reports whether \w matches r.
func IsWord(r rune) bool { return unicode.Is(pyWord, r) }

// IsDigit reports whether \d matches r.
func IsDigit(r rune) bool { return unicode.Is(pyDigit, r) }

// IsSpace reports whether \s matches r.
func IsSpace(r rune) bool { return unicode.Is(pySpace, r) }

// FindAllWords is re.findall(r"\w+", s).
func FindAllWords(s string) []string { return findRuns(s, IsWord) }

func findRuns(s string, in func(rune) bool) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return !in(r) })
}

// SubNonWord is re.sub(r"[^\w\s]", " ", s).
func SubNonWord(s string) string {
	return strings.Map(func(r rune) rune {
		if IsWord(r) || IsSpace(r) {
			return r
		}
		return ' '
	}, s)
}

// TokenizeQuery splits a query into BM25 tokens: lowercased, punctuation blanked, split on whitespace.
func TokenizeQuery(q string) []string {
	return strings.FieldsFunc(SubNonWord(pyfmt.Lower(q)), IsSpace)
}
