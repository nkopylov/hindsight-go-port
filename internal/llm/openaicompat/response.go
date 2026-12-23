package openaicompat

import (
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var completedFinishReasons = []string{"stop", "tool_calls", "function_call", "end_turn"}

func get(v any, key string) any {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		x, _ := m.Get(key)
		return x
	}
	return nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case float64:
		return x != 0
	case *big.Int:
		return x.Sign() != 0
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	}
	return true
}

// pyStr is str() of a decoded JSON value, as an f-string renders it.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	r, err := pyfmt.Repr(toPlain(v))
	if err != nil {
		return fmt.Sprint(v)
	}
	return r
}

func toPlain(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		d := pyfmt.Dict{}
		for k, e := range x.All() {
			d = append(d, pyfmt.Item{Key: k, Value: toPlain(e)})
		}
		return d
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toPlain(e)
		}
		return out
	}
	return v
}

func summarizeErrorPayload(e any) string {
	if e == nil {
		return "<none>"
	}
	var summary string
	if m, ok := e.(*pyjson.OrderedMap); ok {
		msg := get(m, "message")
		if !truthy(msg) {
			msg = get(m, "error")
		}
		if !truthy(msg) {
			msg = m
		}
		summary = pyStr(msg)
		var details []string
		if t := get(m, "type"); truthy(t) {
			details = append(details, "type="+pyStr(t))
		}
		if p := get(m, "param"); truthy(p) {
			details = append(details, "param="+pyStr(p))
		}
		if len(details) > 0 {
			summary = fmt.Sprintf("%s (%s)", summary, strings.Join(details, ", "))
		}
	} else {
		summary = pyStr(e)
	}
	if pyfmt.Len(summary) > 400 {
		summary = pyfmt.Slice(summary, 0, 400) + "...TRUNCATED"
	}
	return summary
}

func servedBy(resp any) *string {
	if s, ok := get(resp, "provider").(string); ok {
		return &s
	}
	return nil
}

func reprOpt(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

// finishReason renders a choice's finish_reason as an f-string does.
func finishReason(choice any) string {
	if r := get(choice, "finish_reason"); r != nil {
		return pyStr(r)
	}
	return "None"
}

func (l *LLM) firstChoice(resp any, scope string) (any, error) {
	where := fmt.Sprintf("%s/%s, scope=%s", l.opts.Provider, l.opts.Model, scope)
	if e := get(resp, "error"); truthy(e) {
		return nil, &llm.ResponseError{Msg: fmt.Sprintf("Provider returned error payload (%s): %s", where, summarizeErrorPayload(e))}
	}
	choices, _ := get(resp, "choices").([]any)
	if len(choices) == 0 {
		return nil, &llm.ResponseError{Msg: fmt.Sprintf("Provider returned no choices (%s)", where), Retryable: true}
	}
	choice := choices[0]
	fields := get(choice, "provider_specific_fields")
	if get(choice, "finish_reason") == "error" || get(fields, "native_finish_reason") == "error" {
		sb := servedBy(resp)
		payload := get(choice, "error")
		if !truthy(payload) {
			payload = get(fields, "error")
		}
		return nil, &llm.ResponseError{
			Msg: fmt.Sprintf("Provider ended generation with an error (%s, finish_reason=error, served_by=%s): %s",
				where, reprOpt(sb), summarizeErrorPayload(payload)),
			Retryable: true, ServedBy: sb,
		}
	}
	return choice, nil
}

// content extracts message.content, turning unusable success shapes into errors.
func (l *LLM) content(resp any, scope string, rf llm.ResponseFormat) (string, any, error) {
	choice, err := l.firstChoice(resp, scope)
	if err != nil {
		return "", nil, err
	}
	where := fmt.Sprintf("%s/%s, scope=%s", l.opts.Provider, l.opts.Model, scope)
	msg := get(choice, "message")
	if msg == nil {
		return "", nil, &llm.ResponseError{
			Msg:       fmt.Sprintf("Provider returned a choice without message (%s, finish_reason=%s)", where, finishReason(choice)),
			Retryable: true,
		}
	}
	if get(choice, "finish_reason") == "length" {
		return "", nil, &llm.OutputTooLongError{Msg: fmt.Sprintf("LLM output exceeded token limits (%s). "+
			"Input may need to be split into smaller chunks.", where)}
	}
	text, present := messageText(msg)
	if !present || text == "" {
		_, toolTurn := rf.(*toolschema.Format)
		if native := toolschema.NativeCallReply(toolTurn, get(msg, "tool_calls")); native != nil {
			return *native, choice, nil
		}
		if get(choice, "finish_reason") == "content_filter" {
			return "", nil, &llm.ContentPolicyError{Msg: fmt.Sprintf("Provider blocked the request (%s, "+
				"finish_reason=content_filter); not retrying", where)}
		}
		return "", nil, &llm.ResponseError{
			Msg: fmt.Sprintf("Provider returned empty message content (%s, finish_reason=%s, has_tool_calls=%s, refusal=%s)",
				where, finishReason(choice), pyBool(truthy(get(msg, "tool_calls"))), pyBool(truthy(get(msg, "refusal")))),
			Retryable: true,
		}
	}
	return text, choice, nil
}

// messageText is a message's content; of typed blocks only the text ones count.
func messageText(msg any) (text string, ok bool) {
	switch c := get(msg, "content").(type) {
	case string:
		return c, true
	case []any:
		var b strings.Builder
		for _, block := range c {
			if get(block, "type") == "text" {
				if t, ok := get(block, "text").(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String(), true
	}
	return "", false
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func intOf(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	case *big.Int:
		return x.Int64()
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

// visibleUsage reads an OpenAI-shaped usage block as visible output plus reasoning, whether or
// not the upstream folds reasoning into completion_tokens.
func visibleUsage(resp any) llm.TokenUsage {
	u := get(resp, "usage")
	input := intOf(get(u, "prompt_tokens"))
	completion := intOf(get(u, "completion_tokens"))
	total := intOf(get(u, "total_tokens"))
	cached := intOf(get(get(u, "prompt_tokens_details"), "cached_tokens"))
	thoughts := intOf(get(get(u, "completion_tokens_details"), "reasoning_tokens"))
	return VisibleUsage(input, completion, total, cached, thoughts)
}

// VisibleUsage splits the reasoning tokens off the completion tokens, unless total shows they were counted apart.
func VisibleUsage(input, completion, total, cached, thoughts int64) llm.TokenUsage {
	folded := max(0, completion-thoughts)
	var output int64
	switch {
	case thoughts == 0:
		output = completion
	case total > 0:
		output = min(completion, max(folded, (total-thoughts)-input))
	default:
		output = folded
	}
	return llm.TokenUsage{InputTokens: input, OutputTokens: output, TotalTokens: input + output,
		CachedTokens: cached, ThoughtsTokens: thoughts}
}

type tagPair struct {
	open, close string
	closed      *regexp.Regexp
	unclosed    *regexp.Regexp
}

var reasoningTags = func() []tagPair {
	pairs := [][2]string{{"<think>", "</think>"}, {"<thinking>", "</thinking>"}, {"<thought>", "</thought>"},
		{"<reasoning>", "</reasoning>"}, {"|startthink|", "|endthink|"}}
	out := make([]tagPair, len(pairs))
	for i, p := range pairs {
		o, c := regexp.QuoteMeta(p[0]), regexp.QuoteMeta(p[1])
		out[i] = tagPair{open: p[0], close: p[1],
			closed:   regexp.MustCompile(`(?s)` + o + `.*?` + c),
			unclosed: regexp.MustCompile(`(?s)(?:^|\n)[ \t]*` + o + `.*`)}
	}
	return out
}()

// stripReasoningTags removes thinking blocks: everything before an orphan close tag (unless the
// reply opens with JSON or a fence), closed blocks, and a line-start unclosed block to the end.
func stripReasoningTags(text string) string {
	if text == "" {
		return text
	}
	for _, t := range reasoningTags {
		if at := strings.Index(text, t.close); at != -1 {
			head := text[:at]
			lead := pyfmt.LStrip(head)
			if !strings.Contains(head, t.open) && !strings.HasPrefix(lead, "{") && !strings.HasPrefix(lead, "[") &&
				!strings.HasPrefix(lead, "```") {
				text = text[at+len(t.close):]
			}
		}
		if strings.Contains(text, t.open) {
			text = t.closed.ReplaceAllLiteralString(text, "")
			text = t.unclosed.ReplaceAllLiteralString(text, "")
		}
	}
	return pyfmt.Strip(text)
}

func isJSON(text string) bool {
	_, err := pyjson.LoadsString(text)
	return err == nil
}

func outerJSONSpan(content string) (string, bool) {
	start, end := -1, -1
	for _, i := range []int{strings.Index(content, "{"), strings.Index(content, "[")} {
		if i >= 0 && (start < 0 || i < start) {
			start = i
		}
	}
	for _, i := range []int{strings.LastIndex(content, "}"), strings.LastIndex(content, "]")} {
		if i >= 0 && i > end {
			end = i
		}
	}
	if start < 0 || end < 0 || end <= start {
		return "", false
	}
	c := pyfmt.Strip(content[start : end+1])
	return c, isJSON(c)
}

// stripCodeFences returns the body of the first line-delimited fence when that parses, else
// the outermost parseable JSON span, else the fence body (or the content unchanged).
func stripCodeFences(content string) string {
	candidate := content
	if strings.Contains(content, "```") {
		lines := strings.Split(content, "\n")
		start := -1
		for i, line := range lines {
			if strings.HasPrefix(line, "```") {
				start = i
				break
			}
		}
		if start >= 0 {
			for j := start + 1; j < len(lines); j++ {
				if pyfmt.Strip(lines[j]) == "```" {
					candidate = pyfmt.Strip(strings.Join(lines[start+1:j], "\n"))
					break
				}
			}
		}
	}
	if isJSON(candidate) {
		return candidate
	}
	if span, ok := outerJSONSpan(content); ok {
		return span
	}
	return candidate
}

// toolUseFailed reads the call of Groq's tool_use_failed 400 (body is the unwrapped "error"
// object) as a tool turn's reply; nil outside a tool turn or for an unreadable call.
func toolUseFailed(rf llm.ResponseFormat, body any) any {
	if get(body, "code") != "tool_use_failed" {
		return nil
	}
	gen, _ := get(body, "failed_generation").(string)
	if gen == "" {
		return nil
	}
	call, err := pyjson.LoadsString(gen)
	if err != nil {
		return nil
	}
	_, toolTurn := rf.(*toolschema.Format)
	fn := pyjson.NewOrderedMap()
	fn.Set("function", call)
	native := toolschema.NativeCallReply(toolTurn, []any{fn})
	if native == nil {
		return nil
	}
	v, err := pyjson.LoadsString(*native)
	if err != nil {
		return nil
	}
	return v
}
