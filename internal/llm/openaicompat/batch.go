package openaicompat

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const batchEndpoint = "/v1/chat/completions"

// SupportsBatch implements llm.Batcher.
func (l *LLM) SupportsBatch() bool {
	return l.opts.Provider == "openai" || l.opts.Provider == "groq" || l.opts.Provider == "fireworks"
}

// BatchAccount implements llm.Batcher.
func (l *LLM) BatchAccount() string {
	return llm.BatchAccountKey(l.opts.Provider, l.baseURL, l.opts.APIKey)
}

// BatchServiceTier is the service_tier of this provider's batch requests, "" for none.
func (l *LLM) BatchServiceTier() string {
	if l.opts.Provider != "openai" || l.opts.OpenAIServiceTier == nil {
		return ""
	}
	return *l.opts.OpenAIServiceTier
}

// BatchDropsTemperature is that a batch leaves the temperature out, as a live call does: the model refuses it.
func (l *LLM) BatchDropsTemperature() bool { return l.isReasoningModel() }

// SubmitBatch implements llm.Batcher: the requests are uploaded as a JSONL file.
func (l *LLM) SubmitBatch(ctx context.Context, requests []llm.BatchRequest) (string, error) {
	if l.opts.Provider == "fireworks" {
		return l.submitFireworks(ctx, requests)
	}
	lines, err := JSONLines(requests, func(r llm.BatchRequest) *pyjson.OrderedMap {
		return object("custom_id", r.CustomID, "method", "POST", "url", batchEndpoint, "body", r.Body)
	})
	if err != nil {
		return "", err
	}
	form, contentType, err := batchForm(lines, "application/octet-stream", [2]string{"purpose", "batch"})
	if err != nil {
		return "", err
	}
	file, err := l.batchJSON(ctx, http.MethodPost, "files", contentType, form)
	if err != nil {
		return "", err
	}
	create := object("completion_window", "24h", "endpoint", batchEndpoint, "input_file_id", get(file, "id"))
	batch, err := l.batchJSON(ctx, http.MethodPost, "batches", "application/json", []byte(compact(create)))
	if err != nil {
		return "", err
	}
	return pyStr(get(batch, "id")), nil
}

// BatchStatus implements llm.Batcher.
func (l *LLM) BatchStatus(ctx context.Context, id string) (llm.BatchStatus, error) {
	if l.opts.Provider == "fireworks" {
		return l.fireworksStatus(ctx, id)
	}
	batch, err := l.batchJSON(ctx, http.MethodGet, "batches/"+id, "", nil)
	if err != nil {
		return llm.BatchStatus{}, err
	}
	counts := get(batch, "request_counts")
	return llm.BatchStatus{Status: pyStr(get(batch, "status")), Total: intOf(get(counts, "total")),
		Completed: intOf(get(counts, "completed")), Error: batchErrors(get(batch, "errors"))}, nil
}

// BatchResults implements llm.Batcher: the lines of the output file, and those of the error file for the requests that
// failed. A batch in which none succeeded is an error.
func (l *LLM) BatchResults(ctx context.Context, id string) ([]llm.BatchResult, error) {
	if l.opts.Provider == "fireworks" {
		return l.fireworksResults(ctx, id)
	}
	batch, err := l.batchJSON(ctx, http.MethodGet, "batches/"+id, "", nil)
	if err != nil {
		return nil, err
	}
	if s := pyStr(get(batch, "status")); s != "completed" {
		return nil, PyError("ValueError", fmt.Sprintf("Batch %s is not completed yet (status: %s)", id, s))
	}
	var failed []llm.BatchResult
	if file, _ := get(batch, "error_file_id").(string); file != "" {
		if failed, err = l.batchFile(ctx, file); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Batch %s: the error file cannot be read: %v", id, err))
		}
	}
	file, _ := get(batch, "output_file_id").(string)
	if file == "" {
		reason := ""
		if len(failed) > 0 {
			reason = fmt.Sprintf(": %s: %s", failed[0].CustomID, failed[0].Error)
		}
		return nil, PyError("ValueError", fmt.Sprintf("Batch %s has no output file%s", id, reason))
	}
	results, err := l.batchFile(ctx, file)
	return append(results, failed...), err
}

func (l *LLM) batchFile(ctx context.Context, id string) ([]llm.BatchResult, error) {
	data, err := l.batchExchange(ctx, http.MethodGet, "files/"+id+"/content", "", nil)
	if err != nil {
		return nil, err
	}
	return ParseLines(string(data), func(line any) (llm.BatchResult, error) {
		m, _ := line.(*pyjson.OrderedMap)
		if m == nil {
			return llm.BatchResult{}, PyError("AttributeError", "'"+pyval.TypeName(line)+"' object has no attribute 'get'")
		}
		customID, ok := m.Get("custom_id")
		if !ok {
			return llm.BatchResult{}, PyError("KeyError", "'custom_id'")
		}
		return completionResult(pyStr(customID), get(get(line, "response"), "body"), get(line, "error")), nil
	})
}

// JSONLines is one line of json.dumps(line(r), ensure_ascii=False) per request.
func JSONLines(requests []llm.BatchRequest, line func(llm.BatchRequest) *pyjson.OrderedMap) (string, error) {
	out := make([]string, len(requests))
	for i, r := range requests {
		var err error
		if out[i], err = pyjson.Dumps(line(r), pyjson.Options{}); err != nil {
			return "", err
		}
	}
	return strings.Join(out, "\n"), nil
}

// ParseLines reads the results of a batch's JSONL output.
func ParseLines(text string, read func(line any) (llm.BatchResult, error)) ([]llm.BatchResult, error) {
	var out []llm.BatchResult
	for _, line := range strings.Split(pyfmt.Strip(text), "\n") {
		if pyfmt.Strip(line) == "" {
			continue
		}
		v, err := pyjson.LoadsString(line)
		if err != nil {
			return nil, classed(err)
		}
		r, err := read(v)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// completionResult is a line given as a chat completion or an error. A body without choices that holds an
// error is a failed request.
func completionResult(customID string, body, failure any) llm.BatchResult {
	choices, _ := get(body, "choices").([]any)
	if !truthy(failure) && len(choices) == 0 {
		failure = get(body, "error")
	}
	if truthy(failure) {
		return llm.BatchResult{CustomID: customID, Error: pyStr(failure)}
	}
	r := llm.BatchResult{CustomID: customID}
	if len(choices) > 0 {
		if text, ok := messageText(get(choices[0], "message")); ok {
			r.Content = &text
		}
	}
	if truthy(get(body, "usage")) {
		r.Usage = visibleUsage(body)
	}
	return r
}

// batchErrors is str() of the SDK's Errors model.
func batchErrors(v any) string {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		if !truthy(v) {
			return ""
		}
		return pyStr(v)
	}
	m = copyMap(m)
	if data, ok := get(m, "data").([]any); ok {
		items := make([]string, len(data))
		for i, e := range data {
			if em, ok := e.(*pyjson.OrderedMap); ok {
				items[i] = string(ModelRepr("BatchError", em, "code", "line", "message", "param"))
			} else {
				items[i] = pyval.Repr(e)
			}
		}
		m.Set("data", Repr("["+strings.Join(items, ", ")+"]"))
	}
	return string(ModelRepr("Errors", m, "data", "object"))
}

// Repr is a value that is already a Python repr.
type Repr string

// ModelRepr is the repr of an SDK model: its fields, None when missing, then what else m has.
func ModelRepr(class string, m *pyjson.OrderedMap, fields ...string) Repr {
	var parts []string
	add := func(k string, v any) {
		text, ok := v.(Repr)
		if !ok {
			text = Repr(pyval.Repr(v))
		}
		parts = append(parts, k+"="+string(text))
	}
	for _, f := range fields {
		add(f, get(m, f))
	}
	for k, v := range m.All() {
		if !slices.Contains(fields, k) {
			add(k, v)
		}
	}
	return Repr(class + "(" + strings.Join(parts, ", ") + ")")
}

func batchForm(lines, fileType string, fields ...[2]string) (body []byte, contentType string, err error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, f := range fields {
		if err := w.WriteField(f[0], f[1]); err != nil {
			return nil, "", err
		}
	}
	part, err := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="batch_input.jsonl"`}, "Content-Type": {fileType}})
	if err == nil {
		_, err = part.Write([]byte(lines))
	}
	if err = cmp.Or(err, w.Close()); err != nil {
		return nil, "", err
	}
	return b.Bytes(), w.FormDataContentType(), nil
}

func (l *LLM) batchJSON(ctx context.Context, method, path, contentType string, body []byte) (any, error) {
	data, err := l.batchExchange(ctx, method, path, contentType, body)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, classed(err)
	}
	return v, nil
}

// batchExchange sends one request of the Batch API, without retries. The timeout bounds each wait and not
// the whole exchange, since a batch's files can be large.
func (l *LLM) batchExchange(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hr, err := l.newRequest(rctx, method, path, contentType, l.opts.APIKey, body)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(path, "/content") {
		hr.Header.Set("Accept", "application/binary")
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
		return nil, &llm.TransportError{Class: "APITimeoutError", Msg: "Request timed out.", Err: err}
	}
	err = failure(resp, data, err)
	if sf := (*statusFailure)(nil); errors.As(err, &sf) {
		return nil, sf.err
	}
	return data, err
}

// BatchClient sends the requests of a Batch API: timeout and connect, in seconds, bound the phases of an
// exchange and not all of it.
func BatchClient(timeout, connect float64) *http.Client {
	tr := remote.Transport(seconds(timeout))
	if connect > 0 {
		tr.DialContext = (&net.Dialer{Timeout: seconds(min(connect, timeout)), KeepAlive: 30 * time.Second}).DialContext
	}
	return &http.Client{Transport: tr}
}
