package replay

import "encoding/json"

// Usage is the token accounting of one answer, for the spend report.
type Usage struct {
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens,omitempty"`
	TotalTokens      int64   `json:"total_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens,omitempty"`
	Cost             float64 `json:"cost,omitempty"` // OpenRouter's usage.cost, USD
}

func (u *Usage) add(o *Usage) {
	u.PromptTokens += o.PromptTokens
	u.CompletionTokens += o.CompletionTokens
	u.TotalTokens += o.TotalTokens
	u.ReasoningTokens += o.ReasoningTokens
	u.Cost += o.Cost
}

// parseUsage reads an OpenAI-style or Anthropic usage object; nil if absent or malformed.
func parseUsage(raw []byte) *Usage {
	var u struct {
		PromptTokens            int64   `json:"prompt_tokens"`
		CompletionTokens        int64   `json:"completion_tokens"`
		TotalTokens             int64   `json:"total_tokens"`
		InputTokens             int64   `json:"input_tokens"`
		OutputTokens            int64   `json:"output_tokens"`
		CacheReadInputTokens    int64   `json:"cache_read_input_tokens"`
		CacheWriteInputTokens   int64   `json:"cache_creation_input_tokens"`
		Cost                    float64 `json:"cost"`
		CompletionTokensDetails *struct {
			ReasoningTokens int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &u) != nil {
		return nil
	}
	if in := u.InputTokens + u.CacheReadInputTokens + u.CacheWriteInputTokens; in+u.OutputTokens > 0 {
		u.PromptTokens, u.CompletionTokens, u.TotalTokens = in, u.OutputTokens, in+u.OutputTokens
	}
	out := &Usage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, TotalTokens: u.TotalTokens, Cost: u.Cost}
	if u.CompletionTokensDetails != nil {
		out.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	return out
}

// usageOfBody reads the usage member of a chat answer.
func usageOfBody(body []byte) *Usage {
	var r struct {
		Usage    json.RawMessage `json:"usage"`
		Metadata *struct {
			Prompt     int64 `json:"promptTokenCount"`
			Candidates int64 `json:"candidatesTokenCount"`
			Thoughts   int64 `json:"thoughtsTokenCount"`
			Total      int64 `json:"totalTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	if m := r.Metadata; m != nil {
		return &Usage{PromptTokens: m.Prompt, CompletionTokens: m.Candidates + m.Thoughts, ReasoningTokens: m.Thoughts, TotalTokens: m.Total}
	}
	return parseUsage(r.Usage)
}
