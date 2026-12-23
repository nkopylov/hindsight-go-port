// Package errmap maps handler errors to HTTP responses the way the reference API does: the typed
// errors the engine raises, the catch-all of every route (Internal) and the app-level handlers for
// errors that escape a route (WriteEscaped).
package errmap

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// HTTPError is an error response: a status, the "detail" value and extra response headers.
type HTTPError struct {
	Status  int
	Detail  any
	Headers [][2]string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%d: %v", e.Status, e.Detail) }

// New builds an HTTPError.
func New(status int, detail any, headers ...[2]string) *HTTPError {
	return &HTTPError{Status: status, Detail: detail, Headers: headers}
}

// OperationValidationError is a refusal before any work; it answers Status with Reason.
type OperationValidationError struct {
	Reason string
	Status int
}

func (e *OperationValidationError) Error() string { return "Operation validation failed: " + e.Reason }

// AuthenticationError is a failed tenant authentication; it escapes routes and answers 401.
type AuthenticationError struct{ Reason string }

func (e *AuthenticationError) Error() string { return "Authentication failed: " + e.Reason }

// StoreWriteUnavailable means the store sheds writes for the bank right now; 503 + Retry-After.
type StoreWriteUnavailable struct {
	Msg string
	// RetryAfter is in seconds; 0 means the default 30.
	RetryAfter int
}

func (e *StoreWriteUnavailable) Error() string { return e.Msg }

func (e *StoreWriteUnavailable) retryAfter() int {
	if e.RetryAfter == 0 {
		return 30
	}
	return e.RetryAfter
}

// ProviderContentPolicyError is an LLM provider's content-policy refusal; 422.
type ProviderContentPolicyError struct{ Msg string }

func (e *ProviderContentPolicyError) Error() string { return e.Msg }

// SurrogateEncodeError is a lone surrogate (Pos is its code point index) that cannot be sent to
// the database as UTF-8; End > Pos+1 covers a run of them.
type SurrogateEncodeError struct {
	Char     rune
	Pos, End int
}

func (e *SurrogateEncodeError) Error() string {
	if e.End > e.Pos+1 {
		return fmt.Sprintf("'utf-8' codec can't encode characters in position %d-%d: surrogates not allowed", e.Pos, e.End-1)
	}
	return fmt.Sprintf("'utf-8' codec can't encode character '\\u%04x' in position %d: surrogates not allowed", e.Char, e.Pos)
}

const reembedGuardSQLState = "HS503"

var unstorableSQLStates = map[string]bool{"22021": true, "22P05": true}

// Internal is the catch-all of a route handler: the four failures that keep their own status
// (validator refusal, store unavailable, unstorable text, content refusal), else 500 with the
// error text. where names the route for the log.
func Internal(err error, where string) *HTTPError {
	if ove, ok := err.(*OperationValidationError); ok {
		return New(ove.Status, ove.Reason)
	}
	if e := StoreUnavailable(err); e != nil {
		slog.Warn(fmt.Sprintf("Store unavailable in %s, answering 503: %s", where, pyStr(err)))
		return e
	}
	if e := unstorableText(err); e != nil {
		return e
	}
	if e := contentRefused(err); e != nil {
		slog.Warn(fmt.Sprintf("Content refused by the LLM provider in %s, answering 422: %s", where, pyStr(err)))
		return e
	}
	slog.Error(fmt.Sprintf("Error in %s: %s", where, pyStr(err)), "error", err)
	return New(http.StatusInternalServerError, pyStr(err))
}

// Expected is the 503, 400 or 422 for a failure that is not a server bug, or nil.
func Expected(err error) *HTTPError {
	if e := StoreUnavailable(err); e != nil {
		return e
	}
	if e := unstorableText(err); e != nil {
		return e
	}
	return contentRefused(err)
}

// StoreUnavailable is the 503 for a store that sheds writes or is being re-embedded, or nil.
func StoreUnavailable(err error) *HTTPError {
	var out *HTTPError
	chain(err, func(cur error) bool {
		if s, ok := cur.(*StoreWriteUnavailable); ok {
			out = New(http.StatusServiceUnavailable, s.Msg, [2]string{"Retry-After", strconv.Itoa(s.retryAfter())})
			return true
		}
		if isEmbeddingModelMismatch(cur) {
			out = New(http.StatusServiceUnavailable, pyStr(cur), [2]string{"Retry-After", "30"})
			return true
		}
		return false
	})
	return out
}

func isEmbeddingModelMismatch(err error) bool {
	if pg, ok := err.(*pgconn.PgError); ok && pg.Code == reembedGuardSQLState {
		return true
	}
	text := pyStr(err)
	return strings.Contains(text, "different vector dimensions") ||
		(strings.Contains(text, " dimensions, not ") && strings.Contains(text, "expected "))
}

func unstorableText(err error) *HTTPError {
	var out *HTTPError
	chain(err, func(cur error) bool {
		pg, isPg := cur.(*pgconn.PgError)
		_, isSurrogate := cur.(*SurrogateEncodeError)
		if (isPg && unstorableSQLStates[pg.Code]) || isSurrogate {
			out = New(http.StatusBadRequest, "Input contains text that cannot be stored: "+pyStr(cur))
			return true
		}
		return false
	})
	return out
}

func contentRefused(err error) *HTTPError {
	var out *HTTPError
	chain(err, func(cur error) bool {
		switch c := cur.(type) {
		case *ProviderContentPolicyError:
			out = New(http.StatusUnprocessableEntity, c.Msg)
			return true
		case *llm.ContentPolicyError:
			out = New(http.StatusUnprocessableEntity, c.Msg)
			return true
		}
		return false
	})
	return out
}

// chain visits err and everything it wraps, depth first, until visit returns true.
func chain(err error, visit func(error) bool) bool {
	if err == nil {
		return false
	}
	if visit(err) {
		return true
	}
	switch u := err.(type) {
	case interface{ Unwrap() error }:
		return chain(u.Unwrap(), visit)
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if chain(e, visit) {
				return true
			}
		}
	}
	return false
}

// pyStr is the error's text as the driver-level exception would print it: a Postgres error
// without pgx's "ERROR: ... (SQLSTATE x)" decoration.
func pyStr(err error) string {
	if pg, ok := err.(*pgconn.PgError); ok {
		return pg.Message
	}
	return err.Error()
}

// WriteEscaped answers an error that escaped a route handler: an HTTPError as is, the
// app-level handlers for authentication (401) and store-unavailable (503), else a plain 500.
func WriteEscaped(w http.ResponseWriter, err error) {
	var he *HTTPError
	var ae *AuthenticationError
	var su *StoreWriteUnavailable
	switch {
	case errors.As(err, &he):
		Write(w, he)
	case errors.As(err, &ae):
		Write(w, New(http.StatusUnauthorized, ae.Error()))
	case errors.As(err, &su):
		Write(w, New(http.StatusServiceUnavailable, su.Msg, [2]string{"Retry-After", strconv.Itoa(su.retryAfter())}))
	default:
		slog.Error("unhandled error", "error", err)
		WriteBody(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
	}
}

// Write renders e as the reference error handler does: {"detail": ...} as compact JSON, no body for
// statuses that forbid one.
func Write(w http.ResponseWriter, e *HTTPError) {
	for _, h := range e.Headers {
		w.Header().Set(h[0], h[1])
	}
	if e.Status < 200 || e.Status == http.StatusNoContent || e.Status == http.StatusResetContent ||
		e.Status == http.StatusNotModified {
		w.WriteHeader(e.Status)
		return
	}
	body := pyjson.NewOrderedMap()
	body.Set("detail", e.Detail)
	WriteJSON(w, e.Status, body)
}

// WriteJSON writes v as a JSONResponse does (json.dumps with ensure_ascii=False and compact
// separators).
func WriteJSON(w http.ResponseWriter, status int, v any) {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		slog.Error("encode JSON response", "error", err)
		WriteBody(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
		return
	}
	WriteBody(w, status, "application/json", []byte(s))
}

// WriteBody writes a complete response with Content-Type (if not empty) and Content-Length.
func WriteBody(w http.ResponseWriter, status int, contentType string, body []byte) {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
