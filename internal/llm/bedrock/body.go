package bedrock

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	answerToolName    = "json_tool_call"
	schemaInstruction = "\n\nYou must respond with valid JSON matching this schema:\n"
	lateSystemNote    = "Operator note (not from the user): the following was originally a mid-conversation system-role reminder."
)

type schemaFormat interface {
	Strict() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

// request is a call's body and, when that uses native output, the body for a model that refuses it.
type request struct {
	body, fallback *pyjson.OrderedMap
}

func (l *LLM) buildRequest(p llm.CallParams) (request, error) {
	e, err := l.model.effort(l.opts.Effort)
	if err != nil {
		return request{}, err
	}
	messages := make([]any, len(p.Messages))
	for i, m := range p.Messages {
		messages[i] = object("role", m.Role, "content", m.ContentValue())
	}
	var answer schema
	if f, ok := p.ResponseFormat.(schemaFormat); ok {
		answer = f.Provider()
		if p.StrictSchema {
			answer = f.Strict()
		}
		if l.opts.SchemaInPrompt {
			_, toolTurn := p.ResponseFormat.(*toolschema.Format)
			messages = withSchema(messages, schemaInstruction+openaicompat.CompactJSON(answer), toolTurn)
			answer = nil
		}
	}
	if l.CachesMarkedPrefix() {
		messages = withCachedSystem(messages)
	}

	fields := pyjson.NewOrderedMap()
	for k, v := range e.fields().All() {
		if k != "output_config" {
			fields.Set(k, v)
		}
	}
	system, turns, err := l.conversation(messages)
	if err != nil {
		return request{}, err
	}
	body := object("inferenceConfig", l.inference(p, e, fields), "messages", turns)
	if len(system) > 0 {
		body.Set("system", system)
	}
	if t := l.opts.ServiceTier; t != "" {
		body.Set("serviceTier", object("type", t))
	}
	if e.Usage {
		body.Set("additionalModelResponseFieldPaths", []any{"/usage/output_tokens_details"})
	}
	l.addExtra(body, fields)
	if v := get(e.fields(), "output_config"); v != nil {
		fields.Set("output_config", v)
	}
	if fields.Len() > 0 {
		body.Set("additionalModelRequestFields", fields)
	}
	if answer == nil {
		return request{body: body}, nil
	}

	withTool := copied(body)
	config := object("tools", []any{answerTool(answer, l.model.class, e.Tool == "asked")})
	switch e.Tool {
	case "forced":
		config.Set("toolChoice", object("tool", object("name", answerToolName)))
	case "auto":
		config.Set("toolChoice", object("auto", object()))
	}
	withTool.Set("toolConfig", config)
	native := l.nativeSchema(answer, e.Native)
	if native == nil {
		return request{body: withTool}, nil
	}
	body.Set("outputConfig", object("textFormat", object("type", "json_schema", "structure", object("jsonSchema",
		object("schema", pyval.Dumps(native, true), "name", p.ResponseFormat.FormatName())))))
	return request{body: body, fallback: withTool}, nil
}

func (l *LLM) nativeSchema(s schema, mode string) schema {
	switch {
	case mode == "":
		return nil
	case l.model.anthropic && fitsNative(s, mode == "small"):
		return claudeOutput(s)
	case mode == "always":
		return closed(s)
	}
	return nil
}

func copied(m *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		out.Set(k, v)
	}
	return out
}

func withSchema(messages []any, text string, toolTurn bool) []any {
	if out := toolschema.WithSchemaOnTurn(toolTurn, messages, text); out != nil {
		return out
	}
	if len(messages) > 0 && get(messages[0], "role") == "system" {
		if s, ok := get(messages[0], "content").(string); ok {
			return append([]any{object("role", "system", "content", s+text)}, messages[1:]...)
		}
	}
	return append([]any{object("role", "system", "content", pyfmt.Strip(text))}, messages...)
}

func withCachedSystem(messages []any) []any {
	if len(messages) == 0 || get(messages[0], "role") != "system" {
		return messages
	}
	s, ok := get(messages[0], "content").(string)
	if !ok {
		return messages
	}
	part := object("type", "text", "text", s, "cache_control", object("type", "ephemeral"))
	return append([]any{object("role", "system", "content", []any{part})}, messages[1:]...)
}

// conversation is the leading system messages as system blocks and the rest as turns. Messages of one role in a
// row are one turn, and a later system message is the user's, with a note.
func (l *LLM) conversation(messages []any) (system, turns []any, err error) {
	lead := 0
	for lead < len(messages) && get(messages[lead], "role") == "system" {
		blocks, err := l.blocks(get(messages[lead], "content"))
		if err != nil {
			return nil, nil, err
		}
		system = append(system, blocks...)
		lead++
	}
	if lead == len(messages) {
		return nil, nil, badRequest("litellm.BadRequestError: Invalid Message bedrock requires at least one non-system message")
	}
	turns = []any{}
	var role string
	for _, m := range messages[lead:] {
		from, _ := get(m, "role").(string)
		blocks, err := l.blocks(get(m, "content"))
		if err != nil {
			return nil, nil, err
		}
		switch from {
		case "system":
			from = "user"
			if len(blocks) > 0 {
				blocks = append([]any{object("text", lateSystemNote)}, blocks...)
			}
		case "assistant":
			blocks = slices.DeleteFunc(blocks, func(b any) bool {
				text, ok := get(b, "text").(string)
				return ok && pyfmt.Strip(text) == ""
			})
		}
		if len(blocks) == 0 {
			continue
		}
		if from == role {
			turn := turns[len(turns)-1].(*pyjson.OrderedMap)
			turn.Set("content", append(get(turn, "content").([]any), blocks...))
			continue
		}
		role = from
		turns = append(turns, object("role", role, "content", blocks))
	}
	if role == "assistant" && l.model.claude {
		blocks := get(turns[len(turns)-1], "content").([]any)
		if last := blocks[len(blocks)-1].(*pyjson.OrderedMap); has(last, "text") {
			last.Set("text", pyfmt.RStrip(get(last, "text").(string)))
		}
	}
	return system, turns, nil
}

// blocks are the content blocks of a message's text or parts; empty text has none.
func (l *LLM) blocks(content any) (out []any, err error) {
	if s, ok := content.(string); ok {
		content = []any{object("text", s)}
	}
	parts, _ := content.([]any)
	for _, part := range parts {
		var url any
		switch get(part, "type") {
		case "image_url":
			url = get(get(part, "image_url"), "url")
		case "file":
			url = get(get(part, "file"), "file_data")
		default:
			text, _ := get(part, "text").(string)
			if text == "" {
				continue
			}
			out = append(out, object("text", text))
			if get(part, "cache_control") != nil && l.model.class.Cache {
				out = append(out, object("cachePoint", object("type", "default")))
			}
			continue
		}
		s, _ := url.(string)
		block, err := mediaBlock(s)
		if err != nil {
			return nil, err
		}
		out = append(out, block)
	}
	return out, nil
}

var documentFormats = map[string]string{
	"application/pdf": "pdf", "text/csv": "csv", "application/msword": "doc", "application/vnd.ms-excel": "xls", "text/html": "html",
	"text/plain": "txt", "text/markdown": "md",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":       "xlsx",
}

var (
	videoFormats = []string{"mp4", "mov", "mkv", "webm", "flv", "mpeg", "mpg", "wmv", "3gp"}
	imageFormats = []string{"png", "jpeg", "gif", "webp"}
)

// mediaBlock is an attachment's data URI as the image, video or document block its media type names.
func mediaBlock(uri string) (*pyjson.OrderedMap, error) {
	media, data, ok := llm.ParseDataURI(uri)
	if !ok {
		return nil, connectionError("Unsupported image type. Expected either image url or base64 encoded string")
	}
	source := object("bytes", data)
	if strings.HasPrefix(media, "application") || strings.HasPrefix(media, "text") {
		format := documentFormats[strings.ToLower(media)]
		if format == "" {
			return nil, connectionError("No supported extensions for MIME type: " + media + ". Supported formats: " +
				"['pdf', 'csv', 'doc', 'docx', 'xls', 'xlsx', 'html', 'txt', 'md']")
		}
		sum := sha256.Sum256([]byte(data[:min(len(data), 64<<10)] + strconv.Itoa(len(data))))
		name := "DocumentPDFmessages_" + hex.EncodeToString(sum[:])[:16] + "_" + format
		return object("document", object("source", source, "format", format, "name", name)), nil
	}
	_, format, _ := strings.Cut(media, "/")
	switch {
	case slices.Contains(imageFormats, format):
		return object("image", object("source", source, "format", format)), nil
	case format == "3gp":
		return object("video", object("source", source, "format", "three_gp")), nil
	case slices.Contains(videoFormats, format):
		return object("video", object("source", source, "format", format)), nil
	}
	return nil, connectionError("Unsupported image format: " + format + ". Supported formats: " +
		"['mp4', 'mov', 'mkv', 'webm', 'flv', 'mpeg', 'mpg', 'wmv', '3gp', 'png', 'jpeg', 'gif', 'webp']")
}

func (l *LLM) inference(p llm.CallParams, e effort, fields *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := object()
	extra := func(name string) any { return get(l.opts.ExtraBody, name) }
	temperature, topP := extra("temperature"), extra("top_p")
	if p.Temperature != nil {
		temperature = *p.Temperature
	}
	if e.Temperature || (l.model.anthropic && isOne(temperature)) {
		setIf(out, "temperature", temperature)
	}
	if e.Temperature {
		setIf(out, "topP", topP)
	}
	stop := extra("stop")
	if s, ok := stop.(string); ok {
		stop = []any{s}
	}
	if l.model.class.Stop {
		setIf(out, "stopSequences", stop)
	}
	budget, thinks := get(get(fields, "thinking"), "budget_tokens").(int64)
	switch {
	case p.MaxCompletionTokens != nil:
		n := *p.MaxCompletionTokens
		if m := l.model.maxTokens; m > 0 {
			n = min(n, m)
		}
		out.Set("maxTokens", n)
	case extra("max_tokens") != nil:
		out.Set("maxTokens", extra("max_tokens"))
	case thinks:
		out.Set("maxTokens", budget+4096)
	}
	if n, ok := get(out, "maxTokens").(int64); ok && minMaxTokens.MatchString(l.model.id) {
		out.Set("maxTokens", max(n, 16))
	}
	return out
}

// isOne reports whether a sampling value is the default, which Claude models without sampling still accept.
func isOne(v any) bool { return v == 1.0 || v == int64(1) }

func setIf(m *pyjson.OrderedMap, key string, v any) {
	if v != nil {
		m.Set(key, v)
	}
}

// ignoredExtra are the chat parameters Converse has no field for.
var ignoredExtra = []string{"temperature", "top_p", "stop", "max_tokens", "frequency_penalty", "presence_penalty", "logit_bias", "logprobs",
	"top_logprobs", "n", "seed", "user", "metadata", "store", "parallel_tool_calls"}

// addExtra puts the configured extra body where Converse takes it: its own blocks in body, the rest in the model's fields.
func (l *LLM) addExtra(body, fields *pyjson.OrderedMap) {
	if l.opts.ExtraBody == nil {
		return
	}
	for k, v := range l.opts.ExtraBody.All() {
		switch {
		case slices.Contains(ignoredExtra, k):
		case k == "guardrailConfig":
			body.Set(k, v)
			guardLastTurn(get(body, "messages").([]any))
		case k == "performanceConfig" || k == "requestMetadata":
			body.Set(k, v)
		case k == "top_k":
			if l.model.nova {
				fields.Set("inferenceConfig", object("topK", v))
			} else if l.model.anthropic && l.model.class.Efforts[l.opts.Effort].Temperature {
				fields.Set(k, v)
			}
		default:
			fields.Set(k, v)
		}
	}
}

// guardLastTurn marks the user's last turn as the text a guardrail checks.
func guardLastTurn(turns []any) {
	if len(turns) == 0 || get(turns[len(turns)-1], "role") != "user" {
		return
	}
	blocks := get(turns[len(turns)-1], "content").([]any)
	for i, b := range blocks {
		if has(b.(*pyjson.OrderedMap), "text") {
			blocks[i] = object("guardContent", object("text", b))
		}
	}
}
