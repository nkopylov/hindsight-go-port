// Package none is the LLM of provider "none": retain stores chunks, and any call that still
// reaches the model is refused.
package none

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// Provider is the configured provider name this implementation serves.
const Provider = "none"

// NotAvailableError is a model call without a model.
type NotAvailableError struct{}

func (NotAvailableError) Error() string {
	return "LLM provider is set to 'none'. This operation requires an LLM. " +
		"Set HINDSIGHT_API_LLM_PROVIDER to a real provider (e.g., openai, anthropic, gemini)."
}

func (NotAvailableError) PyClass() string { return "LLMNotAvailableError" }

// LLM implements llm.Interface.
type LLM struct{}

func (LLM) Call(context.Context, llm.CallParams) (llm.Result, error) {
	return llm.Result{}, NotAvailableError{}
}
func (LLM) VerifyConnection(context.Context) error { return nil }
func (LLM) SupportsAttemptScopedConcurrency() bool { return false }
func (LLM) Cleanup() error                         { return nil }

// SupportsVision implements llm.VisionReporter.
func (LLM) SupportsVision() *bool { return new(bool) }

// Unavailable stands in for a provider whose login was missing at startup: every call and probe fails with Err.
type Unavailable struct{ Err error }

func (u Unavailable) Call(context.Context, llm.CallParams) (llm.Result, error) {
	return llm.Result{}, u.Err
}
func (u Unavailable) VerifyConnection(context.Context) error { return u.Err }
func (Unavailable) SupportsAttemptScopedConcurrency() bool   { return false }
func (Unavailable) Cleanup() error                           { return nil }
