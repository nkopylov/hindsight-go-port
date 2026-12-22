package llm

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Tool is one function a tool-calling turn offers.
type Tool struct {
	Name        string
	Description string
	Parameters  *pyjson.OrderedMap
}

// Definition is the tool as an OpenAI-format definition: {"type": "function", "function":
// {"name", "description", "parameters"}}; parameters are left out when nil.
func (t Tool) Definition() *pyjson.OrderedMap {
	fn := pyjson.NewOrderedMap()
	fn.Set("name", t.Name)
	fn.Set("description", t.Description)
	if t.Parameters != nil {
		fn.Set("parameters", t.Parameters)
	}
	d := pyjson.NewOrderedMap()
	d.Set("type", "function")
	d.Set("function", fn)
	return d
}

// ToolChoiceMode is what a tool-calling turn may call.
type ToolChoiceMode = toolschema.ToolChoiceMode

const (
	ToolChoiceAuto     = toolschema.ToolChoiceAuto
	ToolChoiceRequired = toolschema.ToolChoiceRequired
	ToolChoiceNamed    = toolschema.ToolChoiceNamed
)

// ToolChoice is a turn's tool selection; FunctionName is set only in ToolChoiceNamed mode.
type ToolChoice = toolschema.ToolChoice

// ToolCall is one call the model asked for.
type ToolCall = toolschema.ToolCall

// ToolCallResult is a tool-calling turn's reply. Content is nil when the model sent no text.
type ToolCallResult struct {
	Content        *string
	ToolCalls      []ToolCall
	FinishReason   string
	InputTokens    int64
	OutputTokens   int64
	CachedTokens   int64
	ThoughtsTokens int64
}

// ToolCallParams is one tool-calling turn. Messages may hold earlier calls (an assistant message
// with ToolCalls) and their results (role "tool" with ToolCallID). DeclaredTools, when set, are
// the functions the system prompt declares while Tools are the ones this turn may call.
// StrictSchema nil means true. Nil retry values fall back to the provider defaults.
type ToolCallParams struct {
	Messages            []Message
	Tools               []Tool
	DeclaredTools       []Tool
	MaxCompletionTokens *int
	Temperature         *float64
	Scope               string
	ToolChoice          ToolChoice
	MaxRetries          *int
	InitialBackoff      *float64
	MaxBackoff          *float64
	StrictSchema        *bool
	// AcceptReply is Request.AcceptReply for the turn's reply.
	AcceptReply func(*ToolCallResult) bool
}

// ToolCaller is an implementation that answers tool turns itself (the mock); every other
// implementation gets them as schema-held structured calls.
type ToolCaller interface {
	CallWithTools(ctx context.Context, p ToolCallParams) (*ToolCallResult, error)
}
