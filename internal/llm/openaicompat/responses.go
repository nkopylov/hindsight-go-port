package openaicompat

import (
	"context"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// responsesProvider is OpenAI through its Responses API instead of chat completions.
const responsesProvider = "openai-responses"

// responsesRequest is one call's request to /responses.
func (l *LLM) responsesRequest(ctx context.Context, p llm.CallParams) request {
	reasoning := l.login != nil || containsAny(pyfmt.Lower(l.opts.Model), "gpt-5", "gpt-6", "o1", "o3")
	input := bodyFromMessages(p.Messages)
	for _, item := range input {
		m := item.(*pyjson.OrderedMap)
		if parts, ok := get(m, "content").([]any); ok {
			m.Set("content", responsesContent(parts, get(m, "role")))
		}
	}
	body := pyjson.NewOrderedMap()
	body.Set("model", l.opts.Model)
	body.Set("input", input)
	body.Set("store", false)
	if p.MaxCompletionTokens != nil {
		n := *p.MaxCompletionTokens
		if reasoning {
			n = max(n, 16000)
		}
		body.Set("max_output_tokens", int64(n))
	}
	if p.Temperature != nil && !reasoning {
		body.Set("temperature", *p.Temperature)
	}
	if reasoning && l.opts.ReasoningEffort != nil {
		effort := pyjson.NewOrderedMap()
		effort.Set("effort", *l.opts.ReasoningEffort)
		body.Set("reasoning", effort)
	}
	if t := l.opts.OpenAIServiceTier; t != nil && *t != "" {
		body.Set("service_tier", *t)
	}
	if sf, ok := p.ResponseFormat.(schemaFormat); ok {
		format := pyjson.NewOrderedMap()
		if p.StrictSchema {
			format.Set("type", "json_schema")
			format.Set("name", "response")
			format.Set("strict", true)
			format.Set("schema", sf.Strict())
		} else {
			_, toolTurn := p.ResponseFormat.(*toolschema.Format)
			input = ensureJSONWord(withSchemaText(toolTurn, input, sf.Provider()))
			body.Set("input", input)
			format.Set("type", "json_object")
		}
		text := pyjson.NewOrderedMap()
		text.Set("format", format)
		body.Set("text", text)
	}
	extra := MergeExtra(body, copyMap(l.opts.ExtraBody))
	headers := l.attribute(ctx, body, extra, input)
	for k, v := range extra.All() {
		body.Set(k, v)
	}
	return request{path: "responses", body: body, headers: headers}
}

func withSchemaText(toolTurn bool, input []any, schema *pyjson.OrderedMap) []any {
	msg := "\n\nYou must respond with valid JSON matching this schema:\n" + compact(schema)
	if onTurn := toolschema.WithSchemaOnTurn(toolTurn, input, msg); onTurn != nil {
		return onTurn
	}
	for _, item := range input {
		m := item.(*pyjson.OrderedMap)
		content, isText := get(m, "content").(string)
		if !isText {
			continue
		}
		if get(m, "role") == "system" {
			m.Set("content", content+msg)
		} else {
			m.Set("content", msg+"\n\n"+content)
		}
		break
	}
	return input
}

// responsesContent is chat content parts as Responses input parts.
func responsesContent(parts []any, role any) []any {
	out := make([]any, len(parts))
	for i, part := range parts {
		switch get(part, "type") {
		case "text":
			kind := "input_text"
			if role == "assistant" {
				kind = "output_text"
			}
			out[i] = llm.Object("type", kind, "text", get(part, "text"))
		case "image_url":
			out[i] = llm.Object("type", "input_image", "image_url", get(get(part, "image_url"), "url"), "detail", "auto")
		case "file":
			file := llm.Object("type", "input_file", "file_data", get(get(part, "file"), "file_data"))
			if name := get(get(part, "file"), "filename"); name != nil {
				file.Set("filename", name)
			}
			out[i] = file
		default:
			out[i] = part
		}
	}
	return out
}

func responsesUsage(resp any) llm.TokenUsage {
	u := get(resp, "usage")
	input := intOf(get(u, "input_tokens"))
	thoughts := intOf(get(get(u, "output_tokens_details"), "reasoning_tokens"))
	output := max(0, intOf(get(u, "output_tokens"))-thoughts)
	return llm.TokenUsage{InputTokens: input, OutputTokens: output, TotalTokens: input + output,
		CachedTokens: intOf(get(get(u, "input_tokens_details"), "cached_tokens")), ThoughtsTokens: thoughts}
}

// responsesReply is the text and status of a response. Of several messages the last one marked final_answer is the
// reply, else the last: codex models put a commentary message first.
func responsesReply(resp any) (text, status string, err error) {
	status, _ = get(resp, "status").(string)
	if status == "incomplete" {
		switch get(get(resp, "incomplete_details"), "reason") {
		case "max_output_tokens":
			return "", "", &llm.OutputTooLongError{Msg: "LLM output exceeded token limits. Input may need to be split into smaller chunks."}
		case "content_filter":
			return "", "", &llm.ContentPolicyError{Msg: "Provider blocked the request (reason=content_filter); not retrying"}
		}
	}
	output, _ := get(resp, "output").([]any)
	var reply any
	final := false
	for _, item := range output {
		if get(item, "type") != "message" {
			continue
		}
		if isFinal := get(item, "phase") == "final_answer"; isFinal || !final {
			reply, final = item, isFinal
		}
	}
	parts, _ := get(reply, "content").([]any)
	var b strings.Builder
	for _, part := range parts {
		if s, ok := get(part, "text").(string); ok && get(part, "type") == "output_text" {
			b.WriteString(s)
		}
	}
	return b.String(), status, nil
}
