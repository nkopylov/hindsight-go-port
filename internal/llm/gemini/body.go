package gemini

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// modelFormat is a response model with the schemas a request can carry.
type modelFormat interface {
	Native() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

type setting struct {
	name, wire string
	// valid checks the value extra_body gives the setting; nil: extra_body may not name it.
	valid func(v any) bool
}

// settings are the generation settings in wire order.
var settings = []setting{
	{"temperature", "temperature", isNumber}, {"top_p", "topP", isNumber}, {"top_k", "topK", isNumber},
	{"candidate_count", "candidateCount", isInteger}, {"max_output_tokens", "maxOutputTokens", isInteger},
	{"stop_sequences", "stopSequences", isStrings}, {"response_logprobs", "responseLogprobs", isBool},
	{"logprobs", "logprobs", isInteger}, {"presence_penalty", "presencePenalty", isNumber},
	{"frequency_penalty", "frequencyPenalty", isNumber}, {"seed", "seed", isInteger},
	{"response_mime_type", "responseMimeType", isString}, {"response_schema", "responseSchema", nil},
	{"response_json_schema", "responseJsonSchema", nil}, {"thinking_config", "thinkingConfig", isThinkingConfig},
}

func isNumber(v any) bool {
	_, f := v.(float64)
	return f || isInteger(v)
}
func isInteger(v any) bool { _, ok := v.(int64); return ok }
func isString(v any) bool  { _, ok := v.(string); return ok }
func isBool(v any) bool    { _, ok := v.(bool); return ok }
func isStrings(v any) bool {
	list, ok := v.([]any)
	return ok && !slices.ContainsFunc(list, func(e any) bool { return !isString(e) })
}

func snake(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// extraSettings checks the configured extra_body: each key must be a generation setting, in
// snake_case or camelCase.
func extraSettings(extra *pyjson.OrderedMap) (map[string]any, error) {
	if extra == nil || extra.Len() == 0 {
		return nil, nil
	}
	out := map[string]any{}
	for k, v := range extra.All() {
		name := snake(k)
		if v == nil {
			continue
		}
		i := slices.IndexFunc(settings, func(s setting) bool { return s.name == name && s.valid != nil })
		if i < 0 {
			return nil, fmt.Errorf("HINDSIGHT_API_LLM_EXTRA_BODY: %q is not a generation setting this provider supports", k)
		}
		if !settings[i].valid(v) {
			return nil, fmt.Errorf("HINDSIGHT_API_LLM_EXTRA_BODY: %q has an unsupported value", k)
		}
		switch x := v.(type) {
		case *pyjson.OrderedMap:
			v = thinkingConfig(x)
		case int64:
			if settings[i].valid(0.5) {
				v = float64(x)
			}
		}
		out[name] = v
	}
	return out, nil
}

var thinkingFields = []setting{
	{name: "include_thoughts", valid: isBool}, {name: "thinking_budget", valid: isInteger}, {name: "thinking_level", valid: isString},
}

func isThinkingConfig(v any) bool {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return false
	}
	for k, e := range m.All() {
		if !slices.ContainsFunc(thinkingFields, func(f setting) bool { return f.name == snake(k) && (e == nil || f.valid(e)) }) {
			return false
		}
	}
	return true
}

func thinkingConfig(in *pyjson.OrderedMap) *pyjson.OrderedMap {
	set := map[string]any{}
	for k, v := range in.All() {
		if s, ok := v.(string); ok {
			v = pyfmt.Upper(s)
		}
		set[snake(k)] = v
	}
	out := pyjson.NewOrderedMap()
	for _, f := range thinkingFields {
		if v := set[f.name]; v != nil {
			out.Set(f.name, v)
		}
	}
	return out
}

func textContent(role, text string) *pyjson.OrderedMap {
	part := pyjson.NewOrderedMap()
	part.Set("text", text)
	c := pyjson.NewOrderedMap()
	c.Set("parts", []any{part})
	c.Set("role", role)
	return c
}

// userContent is a user turn; its attachments go as inline data.
func userContent(m llm.Message) *pyjson.OrderedMap {
	if m.Parts == nil {
		return textContent("user", m.Content)
	}
	parts := []any{}
	for _, p := range m.Parts {
		var url string
		switch get(p, "type") {
		case "text":
			parts = append(parts, llm.Object("text", get(p, "text")))
			continue
		case "image_url":
			url, _ = get(get(p, "image_url"), "url").(string)
		case "file":
			url, _ = get(get(p, "file"), "file_data").(string)
		default:
			continue
		}
		media, data, ok := llm.ParseDataURI(url)
		if !ok {
			parts = append(parts, llm.Object("text", "[image at "+url+"]"))
			continue
		}
		parts = append(parts, llm.Object("inlineData", llm.Object("data", data, "mime_type", media)))
	}
	return llm.Object("parts", parts, "role", "user")
}

// buildBody is the request of one call; with schemaInPrompt the response schema goes into the
// system instruction instead of the generation config, and cached names the content that replaces it.
func (l *LLM) buildBody(ctx context.Context, p llm.CallParams, schemaInPrompt bool, cached string) (*pyjson.OrderedMap, error) {
	system := systemText(p.Messages)
	if cached != "" {
		system = ""
	}
	var contents []any
	for _, m := range p.Messages {
		switch m.Role {
		case "system":
		case "assistant":
			contents = append(contents, textContent("model", m.Content))
		default:
			contents = append(contents, userContent(m))
		}
	}

	if len(contents) == 0 {
		return nil, &valueError{"contents are required."}
	}

	config := map[string]any{}
	for k, v := range l.extra {
		config[k] = v
	}
	if p.ResponseFormat != nil {
		f, ok := p.ResponseFormat.(modelFormat)
		if !ok {
			return nil, fmt.Errorf("gemini: response format %s has no schema", p.ResponseFormat.FormatName())
		}
		if schemaInPrompt {
			text, err := pyjson.Dumps(f.Provider(), pyjson.Options{Separators: &[2]string{",", ":"}})
			if err != nil {
				return nil, err
			}
			system += "\n\nYou must respond with valid JSON matching this schema:\n" + text
		} else {
			config["response_mime_type"] = "application/json"
			name, schema, err := responseSchema(p.ResponseFormat, f, l.signIn != nil)
			if err != nil {
				return nil, err
			}
			config[name] = schema
		}
	}
	if p.Temperature != nil {
		config["temperature"] = *p.Temperature
	}
	if p.MaxCompletionTokens != nil {
		config["max_output_tokens"] = int64(*p.MaxCompletionTokens)
	}
	safety := llm.SafetySettingsFrom(ctx)
	if safety == nil {
		safety = l.opts.SafetySettings
	}
	tier := l.opts.ServiceTier != nil && *l.opts.ServiceTier != ""

	body := pyjson.NewOrderedMap()
	body.Set("contents", contents)
	if system == "" && cached == "" && len(config) == 0 && safety == nil && !tier {
		return body, nil
	}
	if system != "" {
		body.Set("systemInstruction", textContent("user", system))
	}
	if safety != nil {
		list, err := safetySettings(safety)
		if err != nil {
			return nil, err
		}
		body.Set("safetySettings", list)
	}
	if cached != "" {
		body.Set("cachedContent", cached)
	}
	gen := pyjson.NewOrderedMap()
	for _, s := range settings {
		if v, ok := config[s.name]; ok {
			gen.Set(s.wire, v)
		}
	}
	body.Set("generationConfig", gen)
	if tier {
		body.Set("service_tier", *l.opts.ServiceTier)
	}
	return body, nil
}

// responseSchema is the generation setting that carries f's schema: a tool turn's schema goes out
// as full JSON Schema, a model's as the API's own schema message. A model with a tagged union is
// sent as its union-free schema, without additionalProperties, which the API has no field for.
func responseSchema(format llm.ResponseFormat, f modelFormat, vertex bool) (string, any, error) {
	if _, ok := format.(*toolschema.Format); ok {
		return "response_json_schema", f.Provider(), nil
	}
	schema := f.Native()
	if schema == nil {
		schema = withoutAdditionalProperties(f.Provider()).(*pyjson.OrderedMap)
	}
	s, err := apiSchema(schema, vertex)
	return "response_schema", s, err
}

func safetySettings(v any) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, &valueError{"llm_gemini_safety_settings must be a list"}
	}
	out := make([]any, len(list))
	for i, e := range list {
		s := pyjson.NewOrderedMap()
		for _, k := range []string{"category", "threshold"} {
			name, ok := get(e, k).(string)
			if !ok {
				return nil, &valueError{"llm_gemini_safety_settings: an entry needs the string " + k}
			}
			s.Set(k, name)
		}
		out[i] = s
	}
	return out, nil
}

// SupportsVision implements llm.VisionReporter.
func (l *LLM) SupportsVision() *bool { yes := true; return &yes }
