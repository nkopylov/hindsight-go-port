// Package errspec builds the Go error that stands for an error spec of the worker oracle
// (tools/pyoracle/ns_worker.py), so a test can compare Go and Python on the same exception.
package errspec

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// Spec is one error spec; see tools/pyoracle/ns_worker.py.
type Spec struct {
	Cls       string `json:"cls"`
	Msg       string `json:"msg,omitempty"`
	Status    int    `json:"status,omitempty"`
	Code      string `json:"code,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Hint      string `json:"hint,omitempty"`
	At        string `json:"at,omitempty"`
	Retryable *bool  `json:"retryable,omitempty"`
	Body      string `json:"body,omitempty"`
	Cause     *Spec  `json:"cause,omitempty"`
	Context   *Spec  `json:"context,omitempty"`
}

var openaiStatus = map[string]bool{"BadRequestError": true, "AuthenticationError": true, "PermissionDeniedError": true,
	"NotFoundError": true, "ConflictError": true, "UnprocessableEntityError": true, "RateLimitError": true,
	"InternalServerError": true, "APIStatusError": true}

// Parse reads a spec from JSON.
func Parse(text string) (Spec, error) {
	var s Spec
	err := json.Unmarshal([]byte(text), &s)
	return s, err
}

func at(s Spec) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, s.At)
}

// Build is the Go error of s.
func Build(s Spec) (error, error) {
	var cause, ctx error
	var err error
	if s.Cause != nil {
		if cause, err = Build(*s.Cause); err != nil {
			return nil, err
		}
	}
	if s.Context != nil {
		if ctx, err = Build(*s.Context); err != nil {
			return nil, err
		}
	}
	simple := func(e error) (error, error) {
		if cause != nil || ctx != nil {
			return nil, fmt.Errorf("errspec: %s takes no cause or context", s.Cls)
		}
		return e, nil
	}
	switch {
	case s.Cls == "go-wrap":
		if ctx != nil || cause == nil {
			return nil, fmt.Errorf("errspec: go-wrap takes a cause only")
		}
		return fmt.Errorf("%s: %w", s.Msg, cause), nil
	case s.Cls == "pg":
		return simple(&pgconn.PgError{Code: s.Code, Message: s.Msg, Detail: s.Detail, Hint: s.Hint})
	case openaiStatus[s.Cls]:
		if ctx != nil {
			return nil, fmt.Errorf("errspec: %s takes no context", s.Cls)
		}
		return &llm.StatusError{Status: s.Status, Class: s.Cls, Msg: s.Msg, Err: cause}, nil
	case s.Cls == "APIConnectionError" || s.Cls == "APITimeoutError":
		msg := "Connection error."
		if s.Cls == "APITimeoutError" {
			msg = "Request timed out."
		}
		if ctx != nil {
			return nil, fmt.Errorf("errspec: %s takes no context", s.Cls)
		}
		return &llm.TransportError{Class: s.Cls, Msg: msg, Err: cause}, nil
	case s.Cls == "ProviderContentPolicyError" || s.Cls == "ProviderAuthError":
		if ctx != nil {
			return nil, fmt.Errorf("errspec: %s takes no context", s.Cls)
		}
		if s.Cls == "ProviderAuthError" {
			return &llm.AuthError{Msg: s.Msg, Err: cause}, nil
		}
		return &llm.ContentPolicyError{Msg: s.Msg, Err: cause}, nil
	case s.Cls == "ProviderRateLimitResetError" || s.Cls == "RetryTaskAt" || s.Cls == "DeferOperation":
		t, err := at(s)
		if err != nil {
			return nil, err
		}
		switch s.Cls {
		case "RetryTaskAt":
			return simple(&tasks.RetryTaskAt{At: t, Msg: s.Msg})
		case "DeferOperation":
			return simple(&tasks.DeferOperation{At: t, Reason: s.Msg})
		}
		return simple(&llm.RateLimitResetError{RetryAt: t, Msg: s.Msg})
	case s.Cls == "MentalModelRefreshError":
		r := s.Retryable == nil || *s.Retryable
		return simple(&tasks.MentalModelRefreshError{Msg: s.Msg, Outcome: "refresh_failed_error", Reason: "unexpected_error", Retryable: r})
	case s.Cls == "BankDeletedError":
		return simple(&banks.BankDeletedError{Msg: s.Msg})
	case s.Cls == "InvalidRetainRequestError":
		return simple(&entry.InvalidRetainRequestError{Msg: s.Msg})
	case s.Cls == "ConcurrentAppendConflict":
		return simple(&pipeline.ConcurrentAppendConflictError{Msg: s.Msg})
	case s.Cls == "pydantic":
		if cause != nil || ctx != nil {
			return nil, fmt.Errorf("errspec: pydantic takes no cause or context")
		}
		return factValidation(s.Msg)
	case s.Cls == "openai-raw":
		return nil, fmt.Errorf("errspec: %s has no Go builder here", s.Cls)
	}
	return &pyerrors.Error{Class: s.Cls, Msg: s.Msg, Cause: cause, Ctx: ctx}, nil
}
