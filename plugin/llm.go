package plugin

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
)

// LLMRequest chooses the model and the credentials of every call to a language model.
type LLMRequest interface {
	// Resolve answers nil to send the call as the server is configured, and an error to refuse it. It is asked for
	// every call, so keep in memory what is slow to find out.
	Resolve(ctx context.Context, t LLMTarget) (*LLMChoice, error)
}

// LLMTarget is what a call is for.
type LLMTarget struct {
	Schema string
	// Bank is "" for a call outside any bank. Bank ids are unique within a schema only.
	Bank string
	// Operation is retain, reflect, consolidation and so on, or "".
	Operation string
	// Provider and Model are the server's own for this call.
	Provider, Model string
}

// LLMChoice is how to send a call. A provider that cannot send a call with the chosen credentials refuses it.
type LLMChoice struct {
	// LLM is another model; nil keeps the server's.
	LLM *LLM
	// APIKey replaces the key, "" keeps it. Headers are added to the request.
	APIKey  string
	Headers map[string]string
}

// LLM is a model. It gets none of the server's credentials.
type LLM struct {
	// Provider is a name that HINDSIGHT_API_LLM_PROVIDER takes.
	Provider, Model string
	// APIKey, BaseURL and ReasoningEffort may be empty.
	APIKey, BaseURL, ReasoningEffort string
}

// RegisterLLMRequest adds a plugin for HINDSIGHT_API_LLM_REQUEST_EXTENSION.
func RegisterLLMRequest(name string, constructor func(Settings) (LLMRequest, error)) {
	pluginreg.Add(pluginreg.LLMRequest, name, constructor)
}
