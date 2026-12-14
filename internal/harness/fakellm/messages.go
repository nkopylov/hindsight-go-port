package fakellm

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// anthropicSchemaInstruction precedes the schema text of a soft structured call to the Messages
// API, in its own system block.
const anthropicSchemaInstruction = "You must respond with valid JSON matching this schema:\n"

// answer is a handler's response kept in memory.
type answer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answer) Header() http.Header         { return a.header }
func (a *answer) Write(b []byte) (int, error) { return a.body.Write(b) }
func (a *answer) WriteHeader(status int)      { a.status = status }

// Messages serves the Anthropic Messages API over chat, a handler of chat completions: the request
// is translated (system blocks to a system message, text parts joined by blank lines, the schema
// of output_config or of the prompt to a json_schema response_format) and the answer back.
func Messages(chat http.Handler) http.Handler {
	return translated(chat, func(_ *http.Request, raw []byte) ([]byte, error) { return chatFromMessages(raw) },
		messageFromChat, writeMessagesError)
}

// translated serves another API over chat, a handler of chat completions: request makes the chat
// body, reply the API's answer from chat's, and fail its error.
func translated(chat http.Handler, request func(*http.Request, []byte) ([]byte, error), reply func(chat obj) []byte,
	fail func(w http.ResponseWriter, status int, message string)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var body []byte
		if err == nil {
			body, err = request(r, raw)
		}
		if err != nil {
			fail(w, http.StatusBadRequest, "fake: "+err.Error())
			return
		}
		cr := r.Clone(r.Context())
		cr.URL.Path = "/v1/chat/completions"
		cr.Body, cr.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		a := &answer{header: http.Header{}, status: http.StatusOK}
		chat.ServeHTTP(a, cr)
		if r.Context().Err() != nil {
			return
		}
		if v := a.header.Get("Retry-After"); v != "" {
			w.Header().Set("Retry-After", v)
		}
		v, err := pyjson.Loads(a.body.Bytes())
		if err != nil {
			fail(w, http.StatusBadGateway, "fake: chat answer: "+err.Error())
			return
		}
		out, _ := v.(obj)
		if a.status != http.StatusOK {
			fail(w, a.status, getStr(getObj(out, "error"), "message"))
			return
		}
		writeJSON(w, http.StatusOK, reply(out))
	})
}

func writeMessagesError(w http.ResponseWriter, status int, message string) {
	typ, _ := errorBody(status)
	b, _ := pyjson.Dumps(dict("type", "error", "error", dict("type", typ, "message", message)), pyjson.Options{})
	writeJSON(w, status, []byte(b))
}

func dict(kv ...any) obj {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// partsText is a content value as one text: a string, or its text parts joined by blank lines.
func partsText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	parts, _ := content.([]any)
	var texts []string
	for _, p := range parts {
		if o, ok := p.(obj); ok && getStr(o, "type") == "text" {
			texts = append(texts, getStr(o, "text"))
		}
	}
	return strings.Join(texts, "\n\n")
}

func chatFromMessages(raw []byte) ([]byte, error) {
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	req, _ := v.(obj)
	out := dict("model", get(req, "model"))
	var messages []any
	var schema any
	strict := false
	blocks, isList := get(req, "system").([]any)
	if !isList && get(req, "system") != nil {
		blocks = []any{dict("type", "text", "text", get(req, "system"))}
	}
	var system []any
	for _, b := range blocks {
		o, _ := b.(obj)
		if text, soft := strings.CutPrefix(getStr(o, "text"), anthropicSchemaInstruction); soft {
			if schema, err = pyjson.LoadsString(text); err != nil {
				return nil, err
			}
			continue
		}
		system = append(system, b)
	}
	if len(system) > 0 {
		messages = append(messages, dict("role", "system", "content", partsText(system)))
	}
	turns, _ := get(req, "messages").([]any)
	for _, t := range turns {
		o, _ := t.(obj)
		messages = append(messages, dict("role", get(o, "role"), "content", partsText(get(o, "content"))))
	}
	out.Set("messages", messages)
	if n := get(req, "max_tokens"); n != nil {
		out.Set("max_tokens", n)
	}
	if s := get(getObj(getObj(req, "output_config"), "format"), "schema"); s != nil {
		schema, strict = s, true
	}
	if schema != nil {
		out.Set("response_format", dict("type", "json_schema",
			"json_schema", dict("name", "response", "strict", strict, "schema", schema)))
	}
	s, err := pyjson.Dumps(out, pyjson.Options{})
	return []byte(s), err
}

func messageFromChat(chat obj) []byte {
	var c struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message      struct{ Content string } `json:"message"`
			FinishReason string                   `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	text, err := pyjson.Dumps(chat, pyjson.Options{})
	if err != nil || json.Unmarshal([]byte(text), &c) != nil || len(c.Choices) == 0 {
		return []byte("{}")
	}
	stop := "end_turn"
	switch c.Choices[0].FinishReason {
	case "length":
		stop = "max_tokens"
	case "content_filter":
		stop = "refusal"
	}
	content := []any{}
	if t := c.Choices[0].Message.Content; t != "" {
		content = append(content, dict("type", "text", "text", t))
	}
	out, _ := pyjson.Dumps(dict("id", "msg-"+strings.TrimPrefix(c.ID, "chatcmpl-"), "type", "message", "role", "assistant",
		"model", c.Model, "content", content, "stop_reason", stop, "stop_sequence", nil,
		"usage", dict("input_tokens", c.Usage.PromptTokens, "output_tokens", c.Usage.CompletionTokens)), pyjson.Options{})
	return []byte(out)
}

// Relay passes every request to the chat-completions upstream at base (ending in /v1) and serves
// the Anthropic Messages API and Gemini's generateContent from its chat answers.
func Relay(base string) (http.Handler, error) {
	u, err := url.Parse(strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1"))
	if err != nil {
		return nil, err
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	mux := http.NewServeMux()
	mux.Handle("/", proxy)
	mux.Handle("POST /v1/messages", Messages(proxy))
	mux.Handle("POST /v1/models/{call}", Generate(proxy))
	return mux, nil
}
