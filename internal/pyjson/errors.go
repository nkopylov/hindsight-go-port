package pyjson

import (
	"fmt"
	"strings"
)

// Error is a Python exception other than JSONDecodeError: Class is the exception type name
// (TypeError, ValueError, UnicodeDecodeError) and Msg its str() where the port reproduces it.
type Error struct {
	Class string
	Msg   string
}

func (e *Error) Error() string { return e.Class + ": " + e.Msg }

// DecodeError is json.JSONDecodeError; Pos, Lineno and Colno count code points like Python.
type DecodeError struct {
	Msg    string
	Pos    int
	Lineno int
	Colno  int
	doc    []rune
}

// Doc is the document that failed to parse (JSONDecodeError.doc).
func (e *DecodeError) Doc() string {
	b := make([]byte, 0, len(e.doc))
	for _, c := range e.doc {
		b = appendRune(b, c)
	}
	return string(b)
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("%s: line %d column %d (char %d)", e.Msg, e.Lineno, e.Colno, e.Pos)
}

func newDecodeError(msg string, doc []rune, pos int) *DecodeError {
	lastNL := -1
	lines := 1
	for i, c := range doc[:pos] {
		if c == '\n' {
			lines++
			lastNL = i
		}
	}
	return &DecodeError{Msg: msg, Pos: pos, Lineno: lines, Colno: pos - lastNL, doc: doc}
}

func typeError(format string, a ...any) *Error {
	return &Error{Class: "TypeError", Msg: fmt.Sprintf(format, a...)}
}

func codecError(enc string, pos int, reason string) *Error {
	return &Error{Class: "UnicodeDecodeError", Msg: fmt.Sprintf("'%s' codec can't decode bytes in position %d: %s", strings.ToLower(enc), pos, reason)}
}
