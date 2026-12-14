package fakellm

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// geminiSchemaInstruction precedes the schema text a Gemini call appends to its system instruction
// after a reply that was not JSON.
const geminiSchemaInstruction = "\n\nYou must respond with valid JSON matching this schema:\n"

// Generate serves Gemini's models/{model}:generateContent over chat, a handler of chat completions:
// the system instruction becomes a system message, the model role assistant, and the response
// schema (the API's schema message, a full JSON schema, or the prompt's) a json_schema
// response_format.
func Generate(chat http.Handler) http.Handler {
	return translated(chat, chatFromGenerate, generateFromChat, writeGenerateError)
}

func isGenerate(path string) bool {
	model, ok := strings.CutPrefix(path, "/models/")
	return ok && strings.HasSuffix(model, ":generateContent")
}

func generateText(content obj) string {
	parts, _ := get(content, "parts").([]any)
	var b strings.Builder
	for _, p := range parts {
		if o, ok := p.(obj); ok {
			b.WriteString(getStr(o, "text"))
		}
	}
	return b.String()
}

func chatFromGenerate(r *http.Request, raw []byte) ([]byte, error) {
	_, path, _ := strings.Cut(r.URL.Path, "/models/")
	model, ok := strings.CutSuffix(path, ":generateContent")
	if !ok {
		return nil, errors.New("not a generateContent call: " + r.URL.Path)
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	req, _ := v.(obj)
	config := getObj(req, "generationConfig")
	var schema any
	var messages []any
	system, text, inPrompt := strings.Cut(generateText(getObj(req, "systemInstruction")), geminiSchemaInstruction)
	if inPrompt {
		if schema, err = pyjson.LoadsString(text); err != nil {
			return nil, err
		}
	}
	if system != "" {
		messages = append(messages, dict("role", "system", "content", system))
	}
	turns, _ := get(req, "contents").([]any)
	for _, t := range turns {
		o, _ := t.(obj)
		role := "user"
		if getStr(o, "role") == "model" {
			role = "assistant"
		}
		messages = append(messages, dict("role", role, "content", generateText(o)))
	}
	out := dict("model", model, "messages", messages)
	if n := get(config, "maxOutputTokens"); n != nil {
		out.Set("max_tokens", n)
	}
	if n := get(config, "temperature"); n != nil {
		out.Set("temperature", n)
	}
	if s := getObj(config, "responseSchema"); s != nil {
		schema = jsonSchemaOf(s)
	}
	if s := get(config, "responseJsonSchema"); s != nil {
		schema = s
	}
	if schema != nil {
		out.Set("response_format", dict("type", "json_schema",
			"json_schema", dict("name", "response", "strict", false, "schema", schema)))
	}
	s, err := pyjson.Dumps(out, pyjson.Options{})
	return []byte(s), err
}

// jsonSchemaOf is the JSON schema of the API's schema message: lower-case types, a nullable schema
// as a union with null.
func jsonSchemaOf(m obj) obj {
	s := pyjson.NewOrderedMap()
	nullable := false
	for k, v := range m.All() {
		switch k {
		case "nullable":
			nullable, _ = v.(bool)
		case "property_ordering":
		case "type":
			s.Set(k, strings.ToLower(v.(string)))
		case "items":
			s.Set(k, jsonSchemaOf(v.(obj)))
		case "any_of":
			alts := slices.Clone(v.([]any))
			for i, a := range alts {
				alts[i] = jsonSchemaOf(a.(obj))
			}
			s.Set("anyOf", alts)
		case "properties":
			props := pyjson.NewOrderedMap()
			for name, p := range v.(obj).All() {
				props.Set(name, jsonSchemaOf(p.(obj)))
			}
			s.Set(k, props)
		default:
			s.Set(k, v)
		}
	}
	if nullable {
		return dict("anyOf", []any{s, dict("type", "null")}, "default", nil)
	}
	return s
}

func generateFromChat(chat obj) []byte {
	var c struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message      struct{ Content string } `json:"message"`
			FinishReason string                   `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			Prompt            int64 `json:"prompt_tokens"`
			Completion        int64 `json:"completion_tokens"`
			Total             int64 `json:"total_tokens"`
			CompletionDetails struct {
				Reasoning int64 `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	text, err := pyjson.Dumps(chat, pyjson.Options{})
	if err != nil || json.Unmarshal([]byte(text), &c) != nil || len(c.Choices) == 0 {
		return []byte("{}")
	}
	finish := "STOP"
	switch c.Choices[0].FinishReason {
	case "length":
		finish = "MAX_TOKENS"
	case "content_filter":
		finish = "SAFETY"
	}
	content := dict("role", "model")
	if t := c.Choices[0].Message.Content; t != "" {
		content = dict("parts", []any{dict("text", t)}, "role", "model")
	}
	usage := dict("promptTokenCount", c.Usage.Prompt, "candidatesTokenCount", c.Usage.Completion-c.Usage.CompletionDetails.Reasoning,
		"totalTokenCount", c.Usage.Total)
	if n := c.Usage.CompletionDetails.Reasoning; n > 0 {
		usage.Set("thoughtsTokenCount", n)
	}
	out, _ := pyjson.Dumps(dict("candidates", []any{dict("content", content, "finishReason", finish, "index", int64(0))},
		"usageMetadata", usage, "modelVersion", c.Model, "responseId", strings.TrimPrefix(c.ID, "chatcmpl-")), pyjson.Options{})
	return []byte(out)
}

var generateStatuses = map[int]string{
	400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND", 429: "RESOURCE_EXHAUSTED",
	500: "INTERNAL", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED",
}

func writeGenerateError(w http.ResponseWriter, status int, message string) {
	name, ok := generateStatuses[status]
	if !ok {
		name = "UNKNOWN"
	}
	b, _ := pyjson.Dumps(dict("error", dict("code", int64(status), "message", message, "status", name)), pyjson.Options{})
	writeJSON(w, status, []byte(b))
}
