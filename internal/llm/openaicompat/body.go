package openaicompat

import (
	"context"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// schemaFormat is a response format that carries its JSON schemas (jsonschema.Schema).
type schemaFormat interface {
	Strict() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

// request is one call's path, body and the headers it adds to the client's.
type request struct {
	path    string
	body    *pyjson.OrderedMap
	headers [][2]string
}

func (l *LLM) isReasoningModel() bool {
	m := pyfmt.Lower(l.opts.Model)
	if strings.Contains(m, "deepseek") {
		return containsAny(m, "v4-pro", "reasoner", "r1", "thinking")
	}
	return containsAny(m, "gpt-5", "gpt-6", "o1", "o3")
}

func (l *LLM) rejectsReasoningEffort() bool {
	return containsAny(pyfmt.Lower(l.opts.Model), "gpt-4o", "gpt-4.1", "gpt-4-", "gpt-3.5")
}

func (l *LLM) sendsReasoningEffort() bool {
	return l.opts.ReasoningEffort != nil && !l.rejectsReasoningEffort()
}

func (l *LLM) maxTokensCap() int {
	m := pyfmt.Lower(l.opts.Model)
	switch {
	case containsAny(m, "gpt-4.1", "gpt-4-"):
		return 32000
	case strings.Contains(m, "gpt-4o"):
		return 16384
	}
	return 0
}

func (l *LLM) maxTokensParam() string {
	switch {
	case l.isReasoningModel(), l.opts.Provider == "groq":
		return "max_completion_tokens"
	case l.opts.Provider == "openai" && l.baseURL == "":
		return "max_completion_tokens"
	case l.opts.Provider == "openai" && strings.Contains(l.baseURL, ".openai.azure.com"):
		return "max_completion_tokens"
	}
	return "max_tokens"
}

func (l *LLM) supportsJSONMode(scope string) bool {
	if strings.HasPrefix(scope, "retain") && l.opts.RetainJSONMode != nil {
		return *l.opts.RetainJSONMode
	}
	if l.opts.JSONMode != nil {
		return *l.opts.JSONMode
	}
	switch l.opts.Provider {
	case "lmstudio", "ollama", "volcano", "zai":
		return false
	}
	return true
}

func (l *LLM) isOpenRouter() bool {
	return l.opts.Provider == "openrouter" || hostname(l.baseURL) == "openrouter.ai"
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func copyMap(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if m != nil {
		for k, v := range m.All() {
			out.Set(k, v)
		}
	}
	return out
}

func bodyFromMessages(messages []llm.Message) []any {
	out := make([]any, len(messages))
	for i, m := range messages {
		om := pyjson.NewOrderedMap()
		om.Set("role", m.Role)
		om.Set("content", m.ContentValue())
		out[i] = om
	}
	return out
}

// buildRequest builds the body once per call, before the retry loop.
func (l *LLM) buildRequest(ctx context.Context, p llm.CallParams) request {
	body := pyjson.NewOrderedMap()
	body.Set("model", l.opts.Model)
	messages := bodyFromMessages(p.Messages)
	body.Set("messages", messages)

	reasoning := l.isReasoningModel()
	if p.MaxCompletionTokens != nil {
		n := *p.MaxCompletionTokens
		if c := l.maxTokensCap(); c != 0 && n > c {
			n = c
		}
		if reasoning && n < 16000 {
			n = 16000
		}
		body.Set(l.maxTokensParam(), int64(n))
	}
	if p.Temperature != nil && !reasoning {
		t := *p.Temperature
		if l.opts.Provider == "minimax" {
			t = max(0.01, min(t, 1.0))
		}
		body.Set("temperature", t)
	}
	if l.sendsReasoningEffort() {
		body.Set("reasoning_effort", *l.opts.ReasoningEffort)
	}

	extra := copyMap(l.opts.ExtraBody)
	if l.opts.Provider == "minimax" {
		if _, ok := extra.Get("thinking"); !ok {
			kind := "disabled"
			if strings.Contains(pyfmt.Lower(l.opts.Model), "m3.1") {
				kind = "adaptive"
			}
			th := pyjson.NewOrderedMap()
			th.Set("type", kind)
			extra.Set("thinking", th)
		}
	}
	if l.opts.Provider == "openai" && l.opts.OpenAIServiceTier != nil && *l.opts.OpenAIServiceTier != "" {
		body.Set("service_tier", *l.opts.OpenAIServiceTier)
	}
	if l.opts.Provider == "groq" {
		body.Set("seed", int64(defaultSeed))
		if t := l.opts.GroqServiceTier; t != nil && *t != "" {
			extra.Set("service_tier", *t)
		}
		if reasoning {
			extra.Set("include_reasoning", false)
		}
	}
	hasExtra := extra.Len() > 0

	if p.ResponseFormat != nil {
		strict := p.StrictSchema && l.opts.Provider != "deepseek"
		sf, hasSchema := p.ResponseFormat.(schemaFormat)
		var schema *pyjson.OrderedMap
		if hasSchema {
			if strict {
				schema = sf.Strict()
			} else {
				schema = sf.Provider()
			}
		}
		if strict && schema != nil {
			body.Set("response_format", jsonSchemaFormat(schema, true))
		} else {
			jsonMode := l.supportsJSONMode(p.Scope)
			enforce := schema != nil && jsonMode && l.opts.EnforceSchema
			if schema != nil && len(messages) > 0 {
				msg := "\n\n" + schemaInstruction + "\n" + compact(schema)
				_, toolTurn := p.ResponseFormat.(*toolschema.Format)
				if onTurn := toolschema.WithSchemaOnTurn(toolTurn, messages, msg); onTurn != nil {
					messages = onTurn
					body.Set("messages", messages)
				} else {
					first := messages[0].(*pyjson.OrderedMap)
					content, _ := first.Get("content")
					if text, isText := content.(string); isText {
						if role, _ := first.Get("role"); role == "system" {
							first.Set("content", text+msg)
						} else {
							first.Set("content", msg+"\n\n"+text)
						}
					}
				}
			}
			if enforce {
				body.Set("response_format", jsonSchemaFormat(schema, false))
			} else if jsonMode {
				messages = ensureJSONWord(messages)
				body.Set("messages", messages)
				rf := pyjson.NewOrderedMap()
				rf.Set("type", "json_object")
				body.Set("response_format", rf)
			}
		}
	}

	if _, ok := body.Get("response_format"); ok && l.isOpenRouter() {
		routing := pyjson.NewOrderedMap()
		routing.Set("require_parameters", true)
		if prev, ok := extra.Get("provider"); ok {
			if pm, ok := prev.(*pyjson.OrderedMap); ok {
				for k, v := range pm.All() {
					routing.Set(k, v)
				}
			}
		}
		extra.Set("provider", routing)
		hasExtra = true
	}

	headers := l.attribute(ctx, body, extra, messages)
	if hasExtra {
		for k, v := range extra.All() {
			body.Set(k, v)
		}
	}
	return request{path: "chat/completions", body: body, headers: headers}
}

// attribute adds the bank and the cache-affinity key of the call to body, unless extra sets the key, and returns
// the session headers.
func (l *LLM) attribute(ctx context.Context, body, extra *pyjson.OrderedMap, messages []any) (headers [][2]string) {
	if l.opts.SendBankAsUser {
		if _, ok := body.Get("user"); !ok {
			if b := llm.BankIDFrom(ctx); b != nil && *b != "" {
				body.Set("user", *b)
			}
		}
	}
	opencode := isOpencodeHost(l.baseURL, l.opts.OpencodeDomains)
	if l.affinity == affinityXAI || l.affinity == affinityOpenAIKey || opencode {
		if id, ok := affinityID(ctx, messages); ok {
			switch l.affinity {
			case affinityXAI:
				headers = append(headers, [2]string{"x-grok-conv-id", id})
			case affinityOpenAIKey:
				if _, inExtra := extra.Get("prompt_cache_key"); !inExtra {
					if _, set := body.Get("prompt_cache_key"); !set {
						body.Set("prompt_cache_key", id)
					}
				}
			}
			if opencode {
				headers = append(headers, [2]string{"x-opencode-session", id})
			}
		}
	}
	return headers
}

func jsonSchemaFormat(schema *pyjson.OrderedMap, strict bool) *pyjson.OrderedMap {
	js := pyjson.NewOrderedMap()
	js.Set("name", "response")
	js.Set("strict", strict)
	js.Set("schema", schema)
	rf := pyjson.NewOrderedMap()
	rf.Set("type", "json_schema")
	rf.Set("json_schema", js)
	return rf
}

func compact(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		panic(err)
	}
	return s
}

// ensureJSONWord appends the json hint to the last user message when no user message mentions
// "json" (after its text, so the prefix a tool loop resends stays cached), or appends a user
// message with it when there is none.
func ensureJSONWord(messages []any) []any {
	out := make([]any, len(messages))
	var users []int
	for i, m := range messages {
		om := copyMap(m.(*pyjson.OrderedMap))
		out[i] = om
		role, _ := om.Get("role")
		if c, _ := om.Get("content"); role == "user" {
			switch c.(type) {
			case string, []any:
				users = append(users, i)
			}
		}
	}
	if len(users) == 0 {
		hint := pyjson.NewOrderedMap()
		hint.Set("role", "user")
		hint.Set("content", jsonModeUserHint)
		return append(out, hint)
	}
	for _, i := range users {
		if c, _ := out[i].(*pyjson.OrderedMap).Get("content"); strings.Contains(contentText(c), "json") {
			return out
		}
	}
	last := out[users[len(users)-1]].(*pyjson.OrderedMap)
	c, _ := last.Get("content")
	last.Set("content", appendText(c, jsonModeUserHint))
	return out
}

func isTextPart(part any) bool {
	kind := get(part, "type")
	return kind == "text" || kind == "input_text"
}

// contentText is the text of a message's content, a string or a list of parts.
func contentText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	parts, _ := content.([]any)
	var texts []string
	for _, p := range parts {
		if isTextPart(p) {
			s, _ := get(p, "text").(string)
			texts = append(texts, s)
		}
	}
	return strings.Join(texts, " ")
}

// appendText puts text after a message's text: in its last text part, or in a new one when the
// message is attachments only.
func appendText(content any, text string) any {
	if s, ok := content.(string); ok {
		return s + "\n\n" + text
	}
	parts := slices.Clone(content.([]any))
	kind := "text"
	for i := len(parts) - 1; i >= 0; i-- {
		if isTextPart(parts[i]) {
			part := copyMap(parts[i].(*pyjson.OrderedMap))
			s, _ := get(part, "text").(string)
			part.Set("text", s+"\n\n"+text)
			parts[i] = part
			return parts
		}
		if s, _ := get(parts[i], "type").(string); strings.HasPrefix(s, "input_") {
			kind = "input_text"
		}
	}
	return append(parts, llm.Object("type", kind, "text", text))
}

// SupportsVision is unknown for every provider but OpenAI: the others serve models of both kinds.
func (l *LLM) SupportsVision() *bool {
	if l.opts.Provider != "openai" && l.opts.Provider != responsesProvider && l.login == nil {
		return nil
	}
	yes := true
	return &yes
}
