package llm

import "github.com/nkopylov/hindsight-go-port/internal/pyjson"

// Tool is one function a tool-calling turn offers.
type Tool struct {
	Name        string
	Description string
	Parameters  *pyjson.OrderedMap
}

// ToolChoiceMode is what a tool-calling turn may call.
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceNamed    ToolChoiceMode = "named"
)

// ToolChoice is a turn's tool selection; FunctionName is set only in ToolChoiceNamed mode.
type ToolChoice struct {
	Mode         ToolChoiceMode
	FunctionName string
}

// ToolCall is one call the model asked for.
type ToolCall struct {
	ID        string
	Name      string
	Arguments *pyjson.OrderedMap
}

// ToolCallResult is a tool-calling turn's reply. Content is nil when the model sent no text.
type ToolCallResult struct {
	Content      *string
	ToolCalls    []ToolCall
	FinishReason string
	InputTokens  int64
	OutputTokens int64
}

// ToolCallParams is one tool-calling turn.
type ToolCallParams struct {
	Messages            []Message
	Tools               []Tool
	MaxCompletionTokens *int
	Temperature         *float64
	Scope               string
	ToolChoice          ToolChoice
}
