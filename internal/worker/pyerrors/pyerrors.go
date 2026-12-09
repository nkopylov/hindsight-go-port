// Package pyerrors reads a Go error as the Python exception it stands for: its class, its str(),
// its __cause__/__context__ chain, and isinstance against the class tables of the production venv.
//
// A link of an error chain is Python-visible when it names a class (PyClass), carries an HTTP
// status (StatusCode) or is a Postgres error; plain Go wrappers around it are transparent.
package pyerrors

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// Classer names the Python class an error stands for.
type Classer interface{ PyClass() string }

// Contexter is an exception raised while another was being handled: Context is its __context__.
// Unwrap stays the __cause__.
type Contexter interface{ Context() error }

type statusCoder interface{ StatusCode() int }

// maxChain bounds a chain walk; Go errors are not always comparable, so cycles are cut by length.
const maxChain = 1000

// Error is a Python exception of Class with no Go type of its own.
type Error struct {
	Class string
	Msg   string
	Cause error
	Ctx   error
}

func (e *Error) Error() string   { return e.Msg }
func (e *Error) PyClass() string { return e.Class }
func (e *Error) Unwrap() error   { return e.Cause }
func (e *Error) Context() error  { return e.Ctx }

func visible(err error) bool {
	switch err.(type) {
	case Classer, statusCoder, *pgconn.PgError:
		return true
	}
	return false
}

// Outer is the outermost Python-visible link of err, or nil when it has none.
func Outer(err error) error {
	for i, link := 0, err; link != nil && i < maxChain; i, link = i+1, errors.Unwrap(link) {
		if visible(link) {
			return link
		}
	}
	return nil
}

// next is the link Python reaches with `cur.__cause__ or cur.__context__`.
func next(err error) error {
	if u := errors.Unwrap(err); u != nil {
		return u
	}
	if c, ok := err.(Contexter); ok {
		return c.Context()
	}
	return nil
}

// Walk visits the exceptions of err's chain along __cause__, else __context__, until visit
// answers true; it reports whether one did. A Go wrapper around a Python-visible link is skipped;
// a Go error with none below it is visited as the Exception it stands for.
func Walk(err error, visit func(error) bool) bool {
	for i, link := 0, err; link != nil && i < maxChain; i, link = i+1, next(link) {
		if !visible(link) && Outer(link) != nil {
			continue
		}
		if visit(link) {
			return true
		}
	}
	return false
}

// ClassOf is the class of one link: its PyClass, the asyncpg class of a Postgres error, else "".
func ClassOf(link error) string {
	switch e := link.(type) {
	case Classer:
		return e.PyClass()
	case *pgconn.PgError:
		if c, ok := asyncpgClasses[e.Code]; ok {
			return c
		}
		return "UnknownPostgresError"
	}
	return ""
}

// Class is type(e).__name__ of the exception err stands for; "Exception" for a Go error that
// stands for none.
func Class(err error) string {
	if o := Outer(err); o != nil {
		if c := ClassOf(o); c != "" {
			return c
		}
	}
	return "Exception"
}

// StrOf is str() of one link; a Postgres error prints as asyncpg does, with DETAIL and HINT.
func StrOf(link error) string {
	if pg, ok := link.(*pgconn.PgError); ok {
		msg := pg.Message
		if pg.Detail != "" {
			msg += "\nDETAIL:  " + pg.Detail
		}
		if pg.Hint != "" {
			msg += "\nHINT:  " + pg.Hint
		}
		return msg
	}
	return link.Error()
}

// Str is str(e) of the exception err stands for; the Go text when it stands for none.
func Str(err error) string {
	if o := Outer(err); o != nil {
		return StrOf(o)
	}
	return err.Error()
}

// FormatTaskError is format_task_error(e): "<Class>: <str>", or the class alone when str is empty.
func FormatTaskError(err error) string {
	if msg := Str(err); msg != "" {
		return Class(err) + ": " + msg
	}
	return Class(err)
}

// IsInstanceClass reports whether class is name or a subclass of it in the venv's class tables;
// a class the tables do not know matches only itself and Exception.
func IsInstanceClass(class, name string) bool {
	if class == name || name == "Exception" {
		return true
	}
	for _, base := range mro[class] {
		if base == name {
			return true
		}
	}
	return false
}

// IsInstance is isinstance(e, name) for the exception err stands for.
func IsInstance(err error, name string) bool { return IsInstanceClass(Class(err), name) }

// StatusCodeOf is remote_retry.status_code_of(e): the HTTP status in 100..599 the outermost
// Python-visible link carries.
func StatusCodeOf(err error) (int, bool) {
	return linkStatus(Outer(err))
}

func linkStatus(link error) (int, bool) {
	if s, ok := link.(statusCoder); ok {
		if c := s.StatusCode(); c >= 100 && c <= 599 {
			return c, true
		}
	}
	return 0, false
}

// LinkStatusCode is status_code_of(cur) for one link of a Walk.
func LinkStatusCode(link error) (int, bool) { return linkStatus(link) }

// SQLState is the SQLSTATE of the outermost Python-visible link when it is a Postgres error.
func SQLState(err error) string {
	if pg, ok := Outer(err).(*pgconn.PgError); ok {
		return pg.Code
	}
	return ""
}
