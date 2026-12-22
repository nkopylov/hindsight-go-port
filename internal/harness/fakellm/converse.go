package fakellm

import (
	"bytes"
	"io"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func isConverse(path string) bool {
	return strings.HasPrefix(path, "/model/") && strings.HasSuffix(path, "/converse")
}

// Converse serves Bedrock's model/{model}/converse over chat, a handler of chat completions: the
// schema of outputConfig or of the first tool becomes a json_schema response_format, and an offered
// tool is called with the answer.
func Converse(chat http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			writeConverseError(w, http.StatusBadRequest, err.Error())
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		v, _ := pyjson.Loads(raw)
		req, _ := v.(obj)
		tool := converseTool(req)
		translated(chat, func(*http.Request, []byte) ([]byte, error) { return chatFromConverse(req, tool) },
			func(chat obj) []byte { return converseFromChat(chat, tool) }, writeConverseError).ServeHTTP(w, r)
	})
}

func converseTool(req obj) obj {
	tools, _ := get(getObj(req, "toolConfig"), "tools").([]any)
	if len(tools) == 0 {
		return nil
	}
	t, _ := tools[0].(obj)
	return getObj(t, "toolSpec")
}

func converseText(blocks any) string {
	list, _ := blocks.([]any)
	var texts []string
	for _, b := range list {
		if o, ok := b.(obj); ok && has(o, "text") {
			texts = append(texts, getStr(o, "text"))
		}
	}
	return strings.Join(texts, "\n\n")
}

func chatFromConverse(req, tool obj) ([]byte, error) {
	var messages []any
	if system := converseText(get(req, "system")); system != "" {
		messages = append(messages, dict("role", "system", "content", system))
	}
	turns, _ := get(req, "messages").([]any)
	for _, t := range turns {
		o, _ := t.(obj)
		messages = append(messages, dict("role", get(o, "role"), "content", converseText(get(o, "content"))))
	}
	out := dict("model", "bedrock", "messages", messages)
	schema := get(getObj(tool, "inputSchema"), "json")
	if text := getStr(getObj(getObj(getObj(getObj(req, "outputConfig"), "textFormat"), "structure"), "jsonSchema"), "schema"); text != "" {
		var err error
		if schema, err = pyjson.LoadsString(text); err != nil {
			return nil, err
		}
	}
	if schema != nil {
		out.Set("response_format", dict("type", "json_schema", "json_schema", dict("name", "response", "strict", false, "schema", schema)))
	}
	s, err := pyjson.Dumps(out, pyjson.Options{})
	return []byte(s), err
}

func converseFromChat(chat, tool obj) []byte {
	text, finish, usage := chatReply(chat)
	stop, block := "end_turn", dict("text", text)
	if input, err := pyjson.LoadsString(text); tool != nil && err == nil {
		stop, block = "tool_use", dict("toolUse", dict("toolUseId", "tooluse_fake", "name", get(tool, "name"), "input", input))
	}
	switch finish {
	case "length":
		stop = "max_tokens"
	case "content_filter":
		stop = "guardrail_intervened"
	}
	out, _ := pyjson.Dumps(dict("output", dict("message", dict("role", "assistant", "content", []any{block})), "stopReason", stop,
		"usage", dict("inputTokens", get(usage, "prompt_tokens"), "outputTokens", get(usage, "completion_tokens"),
			"totalTokens", get(usage, "total_tokens"))), pyjson.Options{})
	return []byte(out)
}

func writeConverseError(w http.ResponseWriter, status int, message string) {
	b, _ := pyjson.Dumps(dict("message", message), pyjson.Options{})
	writeJSON(w, status, []byte(b))
}
