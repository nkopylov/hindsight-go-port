package llm

import (
	"context"
	"errors"
	"io"
	"net"
	"time"
)

// PyClasser names the Python exception class an error stands for (P2-DV-8 error_message text).
type PyClasser interface{ PyClass() string }

// PyClassOf is the class of the outermost link that names one, else "Exception".
func PyClassOf(err error) string {
	var c PyClasser
	if errors.As(err, &c) {
		return c.PyClass()
	}
	return "Exception"
}

// OutputTooLongError: the reply hit the output token limit.
type OutputTooLongError struct{ Msg string }

func (e *OutputTooLongError) Error() string   { return e.Msg }
func (e *OutputTooLongError) PyClass() string { return "OutputTooLongError" }

// ContentPolicyError: the provider refused the content; permanent.
type ContentPolicyError struct {
	Msg string
	Err error
}

func (e *ContentPolicyError) Error() string   { return e.Msg }
func (e *ContentPolicyError) Unwrap() error   { return e.Err }
func (e *ContentPolicyError) PyClass() string { return "ProviderContentPolicyError" }

// AuthError: the provider rejected the credentials (401/403); permanent.
type AuthError struct {
	Msg string
	Err error
}

func (e *AuthError) Error() string   { return e.Msg }
func (e *AuthError) Unwrap() error   { return e.Err }
func (e *AuthError) PyClass() string { return "ProviderAuthError" }

// UnavailableError: the provider cannot serve until someone signs in again.
type UnavailableError struct{ Msg string }

func (e *UnavailableError) Error() string   { return e.Msg }
func (e *UnavailableError) PyClass() string { return "ProviderUnavailableError" }

// RuntimeError is a RuntimeError raised from Err.
type RuntimeError struct {
	Msg string
	Err error
}

func (e *RuntimeError) Error() string   { return e.Msg }
func (e *RuntimeError) Unwrap() error   { return e.Err }
func (e *RuntimeError) PyClass() string { return "RuntimeError" }

// RateLimitResetError: the upstream said its quota reopens at RetryAt.
type RateLimitResetError struct {
	RetryAt time.Time
	Msg     string
}

func (e *RateLimitResetError) Error() string   { return e.Msg }
func (e *RateLimitResetError) PyClass() string { return "ProviderRateLimitResetError" }

// ResponseError: a success response without usable content.
type ResponseError struct {
	Msg       string
	Retryable bool
	// ServedBy is the upstream a gateway routed the call to, when it said.
	ServedBy *string
}

func (e *ResponseError) Error() string   { return e.Msg }
func (e *ResponseError) PyClass() string { return "ProviderResponseError" }

// StatusError is an HTTP error response from an upstream. Class is the SDK exception class it
// maps to (BadRequestError, AuthenticationError, RateLimitError, InternalServerError, ...), SDK the
// client library that class belongs to ("": openai).
type StatusError struct {
	Status int
	Class  string
	SDK    string
	Msg    string
	Err    error
}

func (e *StatusError) Error() string   { return e.Msg }
func (e *StatusError) Unwrap() error   { return e.Err }
func (e *StatusError) PyClass() string { return e.Class }
func (e *StatusError) StatusCode() int { return e.Status }

// TransportError is a failure with no HTTP response (connection, timeout, protocol). Class is the
// SDK exception class it maps to (APIConnectionError, APITimeoutError, ...).
type TransportError struct {
	Class string
	Msg   string
	Err   error
}

func (e *TransportError) Error() string   { return e.Msg }
func (e *TransportError) Unwrap() error   { return e.Err }
func (e *TransportError) PyClass() string { return e.Class }

// pyOuter is the outermost link that stands for a Python exception (it names a class or carries a
// status); plain Go wrappers around it are transparent.
func pyOuter(err error) error {
	for link := err; link != nil; link = errors.Unwrap(link) {
		switch link.(type) {
		case PyClasser, interface{ StatusCode() int }:
			return link
		}
	}
	return nil
}

// StatusCodeOf is the HTTP status in 100..599 that the outermost Python-visible link carries itself.
func StatusCodeOf(err error) (int, bool) {
	if s, ok := pyOuter(err).(interface{ StatusCode() int }); ok {
		if c := s.StatusCode(); c >= 100 && c <= 599 {
			return c, true
		}
	}
	return 0, false
}

func isTransientStatus(c int) bool {
	return c >= 500 || c == 408 || c == 409 || c == 425 || c == 429
}

// IsTransientRemoteError reports whether err is worth retrying. Walking the chain from the
// outside, the first link with a verdict decides: a permanent type (content policy, auth) says
// no; a status code says yes for 5xx and 408/409/425/429; a transport failure says yes.
func IsTransientRemoteError(err error) bool {
	for link := err; link != nil; link = causeOf(link) {
		switch e := link.(type) {
		case *ContentPolicyError, *AuthError:
			return false
		case interface{ StatusCode() int }:
			if c := e.StatusCode(); c >= 100 && c <= 599 {
				return isTransientStatus(c)
			}
		}
		if isTransportFailure(link) {
			return true
		}
	}
	return false
}

// causeOf is the error link was raised from: its Cause(), for a type that keeps the cause from
// errors.Is and errors.As, else what it unwraps to.
func causeOf(link error) error {
	if c, ok := link.(interface{ Cause() error }); ok {
		return c.Cause()
	}
	return errors.Unwrap(link)
}

func isTransportFailure(err error) bool {
	if _, ok := err.(*TransportError); ok {
		return true
	}
	if _, ok := err.(net.Error); ok {
		return true
	}
	return err == context.DeadlineExceeded || err == io.ErrUnexpectedEOF
}

// IsNonRetryable reports the LLM part of the worker's deterministic-failure rule, judged on the
// outermost Python-visible link: a content refusal, a rejected credential, or its own 401/403.
func IsNonRetryable(err error) bool {
	switch pyOuter(err).(type) {
	case *ContentPolicyError, *AuthError:
		return true
	}
	c, ok := StatusCodeOf(err)
	return ok && (c == 401 || c == 403)
}
