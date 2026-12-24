package openaicompat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// ollamaNative says whether a call goes to Ollama's own /api/chat: /v1 has no field for the context window, and only
// the native endpoint enforces a schema.
func (l *LLM) ollamaNative(p llm.CallParams) bool {
	return l.opts.Provider == "ollama" && (p.ResponseFormat != nil || l.opts.OllamaNumCtx != nil)
}

func (l *LLM) ollamaURL() string {
	if base, ok := strings.CutSuffix(l.baseURL, "/v1"); ok {
		return base + "/api/chat"
	}
	return strings.TrimRight(l.baseURL, "/") + "/api/chat"
}

// ollamaBody is the native request. The configured extra body wins over it; its "options" go into Ollama's.
func (l *LLM) ollamaBody(p llm.CallParams) (*pyjson.OrderedMap, error) {
	body := pyjson.NewOrderedMap()
	body.Set("model", l.opts.Model)
	messages, err := ollamaMessages(bodyFromMessages(p.Messages))
	if err != nil {
		return nil, err
	}
	body.Set("messages", messages)
	body.Set("stream", false)
	body.Set("think", false)
	if sf, ok := p.ResponseFormat.(schemaFormat); ok {
		body.Set("format", sf.Provider())
	}
	options := pyjson.NewOrderedMap()
	options.Set("num_batch", int64(512))
	if n := l.opts.OllamaNumCtx; n != nil {
		options.Set("num_ctx", int64(*n))
	}
	if n := p.MaxCompletionTokens; n != nil && *n != 0 {
		options.Set("num_predict", int64(*n))
	}
	if p.Temperature != nil {
		options.Set("temperature", *p.Temperature)
	}
	if l.opts.ExtraBody != nil {
		for k, v := range l.opts.ExtraBody.All() {
			if k != "options" {
				body.Set(k, v)
				continue
			}
			m, ok := v.(*pyjson.OrderedMap)
			if !ok {
				return nil, &pyError{"TypeError", fmt.Errorf("the extra body's options must be an object, not '%s'", pyval.TypeName(v))}
			}
			for k, v := range m.All() {
				options.Set(k, v)
			}
		}
	}
	body.Set("options", options)
	return body, nil
}

// ollamaMessages is messages with each part list as Ollama's plain text and its list of base64 images.
func ollamaMessages(messages []any) ([]any, error) {
	for _, item := range messages {
		m := item.(*pyjson.OrderedMap)
		parts, ok := get(m, "content").([]any)
		if !ok {
			continue
		}
		var texts []string
		var images []any
		for _, part := range parts {
			switch kind, _ := get(part, "type").(string); kind {
			case "text":
				if s, _ := get(part, "text").(string); s != "" {
					texts = append(texts, s)
				}
			case "image_url":
				url, _ := get(get(part, "image_url"), "url").(string)
				_, data, ok := llm.ParseDataURI(url)
				if !ok {
					return nil, PyError("ValueError", "Ollama native API needs images as base64 data URIs, got a URL")
				}
				images = append(images, data)
			default:
				name := ""
				if s, _ := get(get(part, "file"), "filename").(string); s != "" {
					name = " (" + s + ")"
				}
				return nil, PyError("ValueError", "Ollama cannot read "+pyRepr(kind)+" attachments"+name+"; "+
					"only images are supported. Use a provider with document input (e.g. Gemini, Anthropic) "+
					"as the vision provider, or send the document's text instead.")
			}
		}
		m.Set("content", strings.Join(texts, "\n\n"))
		if images != nil {
			m.Set("images", images)
		}
	}
	return messages, nil
}

// callOllama is Call over /api/chat. It retries unusable replies, failed connections, 408, 429 and 5xx, with
// exponential backoff.
func (l *LLM) callOllama(ctx context.Context, p llm.CallParams) (llm.Result, error) {
	start := clock.MonoNow()
	body, err := l.ollamaBody(p)
	if err != nil {
		return llm.Result{}, err
	}
	text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return llm.Result{}, err
	}
	var stash *llm.TokenUsage
	for attempt := 0; ; attempt++ {
		attemptStart := clock.MonoNow()
		var reply []byte
		err := l.attempt(ctx, p, "ollama_native", attempt, func(ctx context.Context) (err error) {
			reply, err = l.postOllama(ctx, []byte(text))
			return err
		})
		var content any
		var reason string
		if err == nil {
			content, reason, err = l.ollamaReply(ctx, p, reply, &stash)
		}
		if err == nil {
			l.record(ctx, llm.CallRecord{Scope: p.Scope, Messages: bodyMessages(body, "messages"), ResponseContent: spanText(content), Usage: *stash,
				Duration: clock.Since(start), FinishReason: reason})
			return llm.Result{Content: content, Usage: *stash}, nil
		}
		if attempt >= p.MaxRetries || !ollamaRetryable(err) {
			return llm.Result{}, err
		}
		l.recordRetried(ctx, p, err, attemptStart, &stash)
		if err := l.sleep(ctx, exponential(attempt, p.InitialBackoff, p.MaxBackoff)); err != nil {
			return llm.Result{}, err
		}
	}
}

// errOllamaJSON marks a reply whose content is not the JSON asked for, unlike a body that is not JSON itself.
type errOllamaJSON struct{ error }

func (e errOllamaJSON) Unwrap() error { return e.error }

func ollamaRetryable(err error) bool {
	var te *llm.TransportError
	var se *llm.StatusError
	var re *llm.ResponseError
	switch {
	case errors.As(err, &se):
		return se.Status >= 500 || se.Status == http.StatusRequestTimeout || se.Status == http.StatusTooManyRequests
	case errors.As(err, &re):
		return re.Retryable
	}
	return errors.As(err, &te) || errors.As(err, new(errOllamaJSON))
}

func (l *LLM) postOllama(ctx context.Context, payload []byte) ([]byte, error) {
	target := l.ollamaURL()
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", "*/*")
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("User-Agent", "hindsight/"+version.API)
	if l.opts.APIKey != "local" {
		hr.Header.Set("Authorization", "Bearer "+l.opts.APIKey)
	}
	resp, err := l.client().Do(hr)
	if err != nil {
		return nil, ollamaTransportError(hr.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		text := string(data)
		if err != nil || !utf8.Valid(data) {
			text = ""
		}
		return nil, &llm.StatusError{Status: resp.StatusCode, Class: "UpstreamHTTPError", SDK: "aiohttp",
			Msg: fmt.Sprintf("HTTP %d from %s: %s", resp.StatusCode, target, pyfmt.Slice(text, 0, 500))}
	}
	if err != nil {
		return nil, ollamaTransportError(hr.URL, err)
	}
	return data, nil
}

// ollamaTransportError names the aiohttp exception of a failed exchange.
func ollamaTransportError(u *url.URL, err error) error {
	var op *net.OpError
	var ne net.Error
	switch {
	case errors.As(err, &op) && op.Op == "dial" && !op.Timeout():
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		return &llm.TransportError{Class: "ClientConnectorError", Msg: fmt.Sprintf("Cannot connect to host %s:%s ssl:default [%v]", u.Hostname(), port, op.Err), Err: err}
	case errors.As(err, &ne) && ne.Timeout():
		return &llm.TransportError{Class: "ConnectionTimeoutError", Msg: "Connection timeout to host " + u.String(), Err: err}
	case errors.Is(err, io.EOF):
		return &llm.TransportError{Class: "ServerDisconnectedError", Msg: "Server disconnected", Err: err}
	}
	return &llm.TransportError{Class: "ClientOSError", Msg: err.Error(), Err: err}
}

func attrGet(v any, key string) (any, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyError{"AttributeError", fmt.Errorf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
	}
	x, _ := m.Get(key)
	return x, nil
}

// ollamaReply reads a native reply: its content, decoded when p has a response format, and its done_reason. The
// usage goes to stash first, since a reply that is refused was billed too.
func (l *LLM) ollamaReply(ctx context.Context, p llm.CallParams, reply []byte, stash **llm.TokenUsage) (any, string, error) {
	v, err := pyjson.Loads(reply)
	if err != nil {
		return nil, "", classed(err)
	}
	done, err := attrGet(v, "done_reason")
	if err != nil {
		return nil, "", err
	}
	in, _ := get(v, "prompt_eval_count").(int64)
	out, _ := get(v, "eval_count").(int64)
	usage := llm.TokenUsage{InputTokens: in, OutputTokens: out, TotalTokens: in + out}
	*stash = &usage
	llm.SetResponseUsage(ctx, usage)

	var content string
	if message, ok := v.(*pyjson.OrderedMap).Get("message"); ok {
		c, err := attrGet(message, "content")
		if err != nil {
			return nil, "", err
		}
		content, _ = c.(string)
		if content == "" {
			_, schemaTurn := p.ResponseFormat.(*toolschema.Format)
			if s := toolschema.NativeCallReply(schemaTurn, get(message, "tool_calls")); s != nil {
				content = *s
			}
		}
	}
	reason, _ := done.(string)
	if reason == "length" {
		return nil, "", &llm.OutputTooLongError{Msg: fmt.Sprintf("LLM output exceeded token limits (ollama/%s, scope=%s). "+
			"Input may need to be split into smaller chunks.", l.opts.Model, p.Scope)}
	}
	if p.ResponseFormat != nil {
		result, err := ParseJSONReply(content, p, slices.Contains(completedFinishReasons, reason))
		if isDecodeError(err) {
			err = errOllamaJSON{err}
		}
		return result, reason, err
	}
	text := stripReasoningTags(content)
	if text == "" {
		shown := "None"
		if done != nil {
			shown = pyStr(done)
		}
		return nil, "", &llm.ResponseError{Retryable: true, Msg: fmt.Sprintf(
			"Provider returned empty message content (ollama/%s, scope=%s, done_reason=%s)", l.opts.Model, p.Scope, shown)}
	}
	return text, reason, nil
}
