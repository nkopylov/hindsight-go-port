package fakellm

import (
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Responses serves OpenAI's Responses API over chat, a handler of chat completions.
func Responses(chat http.Handler) http.Handler {
	return translated(chat, func(_ *http.Request, raw []byte) ([]byte, error) { return chatFromResponses(raw) },
		responseFromChat, writeError)
}

func chatFromResponses(raw []byte) ([]byte, error) {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	req, _ := v.(obj)
	out := dict("model", get(req, "model"), "messages", get(req, "input"))
	if format := getObj(getObj(req, "text"), "format"); format != nil {
		if getStr(format, "type") == "json_schema" {
			format = dict("type", "json_schema", "json_schema",
				dict("name", get(format, "name"), "strict", get(format, "strict"), "schema", get(format, "schema")))
		}
		out.Set("response_format", format)
	}
	s, err := pyjson.Dumps(out, pyjson.Options{})
	return []byte(s), err
}

// chatReply is the text, finish reason and usage of a chat completion.
func chatReply(chat obj) (text, finish string, usage obj) {
	choices, _ := get(chat, "choices").([]any)
	if len(choices) > 0 {
		c, _ := choices[0].(obj)
		text, finish = getStr(getObj(c, "message"), "content"), getStr(c, "finish_reason")
	}
	return text, finish, getObj(chat, "usage")
}

func responseFromChat(chat obj) []byte {
	text, finish, usage := chatReply(chat)
	status, details := "completed", any(nil)
	if finish == "length" {
		status, details = "incomplete", dict("reason", "max_output_tokens")
	}
	content := []any{dict("type", "output_text", "text", text, "annotations", []any{})}
	out, _ := pyjson.Dumps(dict("id", "resp_fake", "object", "response", "model", get(chat, "model"), "status", status, "incomplete_details", details,
		"output", []any{dict("type", "message", "role", "assistant", "content", content)},
		"usage", dict("input_tokens", get(usage, "prompt_tokens"), "output_tokens", get(usage, "completion_tokens"),
			"total_tokens", get(usage, "total_tokens"))), pyjson.Options{})
	return []byte(out)
}
