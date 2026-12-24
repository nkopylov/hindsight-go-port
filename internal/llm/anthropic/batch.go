package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

// SupportsBatch implements llm.Batcher.
func (l *LLM) SupportsBatch() bool { return true }

// BatchAccount implements llm.Batcher.
func (l *LLM) BatchAccount() string {
	return llm.BatchAccountKey(provider, l.opts.BaseURL, l.opts.APIKey)
}

// SubmitBatch implements llm.Batcher with a message batch.
func (l *LLM) SubmitBatch(ctx context.Context, requests []llm.BatchRequest) (string, error) {
	items := make([]any, len(requests))
	for i, r := range requests {
		items[i] = object("custom_id", r.CustomID, "params", l.batchParams(r.Body))
	}
	body := openaicompat.CompactJSON(object("requests", items))
	batch, err := l.batchJSON(ctx, http.MethodPost, l.endpoint()+"/batches", []byte(body))
	if err != nil {
		return "", err
	}
	return openaicompat.PyStr(get(batch, "id")), nil
}

// batchParams is an OpenAI chat-completions body as a messages request. The system prompt has the cache
// markers of a live call: the requests of a batch share it.
func (l *LLM) batchParams(body *pyjson.OrderedMap) *pyjson.OrderedMap {
	var system string
	messages := []any{}
	list, _ := get(body, "messages").([]any)
	for _, m := range list {
		content, _ := get(m, "content").(string)
		switch {
		case get(m, "role") != "system":
			messages = append(messages, object("role", get(m, "role"), "content", content))
		case system != "":
			system += "\n\n" + content
		default:
			system = content
		}
	}
	maxTokens := get(body, "max_completion_tokens")
	if maxTokens == nil {
		maxTokens = int64(defaultMaxTokens)
	}
	params := object("model", get(body, "model"), "messages", messages, "max_tokens", maxTokens)
	schema := get(body, "response_format", "json_schema", "schema")
	schemaText := ""
	if get(body, "response_format", "json_schema", "strict") == true {
		params.Set("output_config", object("format", object("type", "json_schema", "schema", nativeSchema(schema))))
	} else {
		schemaText = "You must respond with valid JSON matching this schema:\n" + openaicompat.CompactJSON(schema)
	}
	if blocks := systemBlocks(system, schemaText); blocks != nil {
		params.Set("system", blocks)
	}
	if l.opts.ExtraBody != nil {
		for k, v := range openaicompat.MergeExtra(params, l.opts.ExtraBody).All() {
			params.Set(k, v)
		}
	}
	return params
}

// BatchStatus implements llm.Batcher.
func (l *LLM) BatchStatus(ctx context.Context, id string) (llm.BatchStatus, error) {
	batch, err := l.batchJSON(ctx, http.MethodGet, l.endpoint()+"/batches/"+id, nil)
	if err != nil {
		return llm.BatchStatus{}, err
	}
	s := llm.BatchStatus{Status: openaicompat.PyStr(get(batch, "processing_status"))}
	if s.Status == "ended" {
		s.Status = "completed"
	}
	for _, k := range []string{"succeeded", "errored", "canceled", "expired"} {
		s.Completed += intOf(get(batch, "request_counts", k))
	}
	s.Total = s.Completed + intOf(get(batch, "request_counts", "processing"))
	return s, nil
}

// BatchResults implements llm.Batcher.
func (l *LLM) BatchResults(ctx context.Context, id string) ([]llm.BatchResult, error) {
	batch, err := l.batchJSON(ctx, http.MethodGet, l.endpoint()+"/batches/"+id, nil)
	if err != nil {
		return nil, err
	}
	if s := get(batch, "processing_status"); s != "ended" {
		return nil, openaicompat.PyError("ValueError", fmt.Sprintf("Batch %s is not completed yet (status: %s)", id, openaicompat.PyStr(s)))
	}
	url, _ := get(batch, "results_url").(string)
	if url == "" {
		return nil, openaicompat.PyError("AnthropicError", "No `results_url` for the given batch; Has it finished processing? "+
			openaicompat.PyStr(get(batch, "processing_status")))
	}
	data, err := l.batchExchange(ctx, http.MethodGet, url, "application/binary", nil)
	if err != nil {
		return nil, err
	}
	return openaicompat.ParseLines(string(data), func(line any) (llm.BatchResult, error) {
		r := llm.BatchResult{CustomID: openaicompat.PyStr(get(line, "custom_id"))}
		result := get(line, "result")
		if kind := get(result, "type"); kind != "succeeded" {
			r.Error = "batch request " + openaicompat.PyStr(kind)
			if e, ok := get(result, "error").(*pyjson.OrderedMap); ok {
				r.Error = "error: " + errorResponseText(e)
			}
			return r, nil
		}
		text, err := contentOf(get(result, "message"))
		if err != nil {
			return r, err
		}
		r.Content, r.Usage = &text, usageOf(get(result, "message"))
		return r, nil
	})
}

var errorObjects = map[any]string{
	"authentication_error": "AuthenticationErrorObject", "billing_error": "BillingErrorObject", "permission_error": "PermissionErrorObject",
	"not_found_error": "NotFoundErrorObject", "rate_limit_error": "RateLimitErrorObject", "timeout_error": "GatewayTimeoutErrorObject",
	"api_error": "APIErrorObject", "overloaded_error": "OverloadedErrorObject",
}

// errorResponseText is str() of the SDK's ErrorResponse, which the original quotes whole.
func errorResponseText(e *pyjson.OrderedMap) string {
	out := pyjson.NewOrderedMap()
	for k, v := range e.All() {
		out.Set(k, v)
	}
	if inner, ok := get(e, "error").(*pyjson.OrderedMap); ok {
		class := errorObjects[get(inner, "type")]
		if class == "" {
			class = "InvalidRequestErrorObject"
		}
		out.Set("error", openaicompat.ModelRepr(class, inner, "message", "type"))
	}
	return string(openaicompat.ModelRepr("ErrorResponse", out, "error", "request_id", "type"))
}

func (l *LLM) batchJSON(ctx context.Context, method, url string, body []byte) (any, error) {
	data, err := l.batchExchange(ctx, method, url, "application/json", body)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, openaicompat.Classed(err)
	}
	return v, nil
}

// batchExchange sends one request of the Batch API, without retries. The timeout bounds each wait and not
// the whole exchange, since a batch's results can be large.
func (l *LLM) batchExchange(ctx context.Context, method, url, accept string, body []byte) ([]byte, error) {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hr, err := l.newRequest(rctx, method, url, accept, body)
	if err != nil {
		return nil, err
	}
	if err := l.opts.federation.authorize(hr); err != nil {
		return nil, err
	}
	resp, err := l.batches.Do(hr)
	var data []byte
	if err == nil {
		data, err = remote.ReadBody(resp.Body, seconds(l.opts.Timeout), cancel)
		_ = resp.Body.Close()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if te := (*llm.TransportError)(nil); errors.As(err, &te) && te.Class == "SocketTimeoutError" {
		return nil, &llm.TransportError{Class: "APITimeoutError", Msg: timeoutMessage, Err: err}
	}
	return data, failure(resp, data, err)
}

func (l *LLM) newRequest(ctx context.Context, method, url, accept string, payload []byte) (*http.Request, error) {
	hr, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Accept", accept)
	if payload != nil {
		hr.Header.Set("Content-Type", "application/json")
	}
	hr.Header.Set("User-Agent", userAgent)
	hr.Header.Set("anthropic-version", apiVersion)
	if l.opts.federation == nil {
		hr.Header.Set("Authorization", "Bearer "+l.opts.APIKey)
	}
	for _, h := range l.opts.DefaultHeaders {
		hr.Header.Set(h[0], h[1])
	}
	return hr, nil
}

// failure is the SDK's error of an exchange; err is what sending the request or reading the answer gave.
func failure(resp *http.Response, data []byte, err error) error {
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return &llm.TransportError{Class: "APITimeoutError", Msg: timeoutMessage, Err: err}
		}
		return &llm.TransportError{Class: "APIConnectionError", Msg: "Connection error.", Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return newStatusError(resp.StatusCode, data)
	}
	return nil
}
