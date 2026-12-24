package gemini

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const (
	uploadChunk    = 8 << 20
	uploadAttempts = 3
)

var batchName = regexp.MustCompile(`^batches/[^/]+$`)

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// SupportsBatch implements llm.Batcher: batches of Vertex AI go through Cloud Storage, which the original
// does not do either.
func (l *LLM) SupportsBatch() bool { return l.name == Provider }

// BatchAccount implements llm.Batcher.
func (l *LLM) BatchAccount() string {
	return llm.BatchAccountKey(l.name, l.opts.AccountURL, l.opts.APIKey)
}

// SubmitBatch implements llm.Batcher: the requests are uploaded as a JSONL file.
func (l *LLM) SubmitBatch(ctx context.Context, requests []llm.BatchRequest) (string, error) {
	lines, err := openaicompat.JSONLines(requests, func(r llm.BatchRequest) *pyjson.OrderedMap {
		return object("key", r.CustomID, "request", batchRequest(r.Body))
	})
	if err != nil {
		return "", err
	}
	file, err := l.upload(ctx, []byte(lines))
	if err != nil {
		return "", err
	}
	create := object("batch", object("inputConfig", object("fileName", file), "displayName", "hindsight-batch"))
	url := strings.TrimSuffix(l.endpoint, ":generateContent") + ":batchGenerateContent"
	job, err := l.batchJSON(ctx, http.MethodPost, url, create)
	if err != nil {
		return "", err
	}
	return openaicompat.PyStr(get(job, "name")), nil
}

// batchRequest is an OpenAI chat-completions body as a generateContent request. The schema is both in the
// prompt and enforced, whether or not the caller asks for a strict one.
func batchRequest(body *pyjson.OrderedMap) *pyjson.OrderedMap {
	var system []string
	contents := []any{}
	list, _ := get(body, "messages").([]any)
	for _, m := range list {
		text, _ := get(m, "content").(string)
		if get(m, "role") == "system" {
			system = append(system, text)
			continue
		}
		contents = append(contents, object("role", "user", "parts", []any{object("text", text)}))
	}
	settings := pyjson.NewOrderedMap()
	if t := get(body, "temperature"); t != nil {
		settings.Set("temperature", t)
	}
	if n := get(body, "max_completion_tokens"); n != nil {
		settings.Set("maxOutputTokens", n)
	}
	schema := get(get(get(body, "response_format"), "json_schema"), "schema")
	settings.Set("responseMimeType", "application/json")
	settings.Set("responseJsonSchema", schema)
	system = append(system, "You must respond with valid JSON matching this schema:\n"+openaicompat.CompactJSON(schema))
	return object("contents", contents, "systemInstruction", object("parts", []any{object("text", strings.Join(system, "\n\n"))}),
		"generationConfig", settings)
}

// upload sends data by the resumable protocol of the Files API and returns the file's name.
func (l *LLM) upload(ctx context.Context, data []byte) (string, error) {
	start := object("file", object("display_name", "hindsight-batch-input", "mime_type", "jsonl", "size_bytes", len(data)))
	resp, _, err := l.batchExchange(ctx, http.MethodPost, l.root+"/upload/"+l.version+"/files", start, map[string]string{
		"X-Goog-Upload-Protocol": "resumable", "X-Goog-Upload-Command": "start",
		"X-Goog-Upload-Header-Content-Length": strconv.Itoa(len(data)), "X-Goog-Upload-Header-Content-Type": "jsonl"})
	if err != nil {
		return "", err
	}
	url := resp.Header.Get("X-Goog-Upload-URL")
	if url == "" {
		return "", openaicompat.PyError("KeyError", "'Failed to create file. Upload URL was not returned from the create file request.'")
	}
	for offset := 0; ; offset += uploadChunk {
		end, command := offset+uploadChunk, "upload"
		if end >= len(data) {
			end, command = len(data), "upload, finalize"
		}
		resp, body, err := l.uploadPart(ctx, url, command, offset, len(data), data[offset:end])
		if err != nil {
			return "", err
		}
		switch status := resp.Header.Get("X-Goog-Upload-Status"); {
		case status == "active" && end < len(data):
			continue
		case status == "active":
			return "", openaicompat.PyError("ValueError", "All content has been uploaded, but the upload status is not finalized.")
		case resp.StatusCode != http.StatusOK:
			return "", apiError(resp, body)
		case status != "final":
			return "", openaicompat.PyError("ValueError", "Failed to upload file: Upload status is not finalized.")
		}
		file, err := pyjson.Loads(body)
		if err != nil {
			return "", openaicompat.Classed(err)
		}
		return openaicompat.PyStr(get(get(file, "file"), "name")), nil
	}
}

// uploadPart sends one part again, after 1 and 2 s, while the answer does not tell where the upload is.
func (l *LLM) uploadPart(ctx context.Context, url, command string, offset, size int, part []byte) (resp *http.Response, body []byte, err error) {
	header := http.Header{"X-Goog-Upload-Command": {command}, "X-Goog-Upload-Offset": {strconv.Itoa(offset)},
		"X-Goog-Upload-Header-Content-Length": {strconv.Itoa(size)}, "X-Goog-Upload-Header-Content-Type": {"jsonl"},
		"Content-Type": {"application/json"}, "X-Goog-Upload-Protocol": {"resumable"}}
	for attempt := range uploadAttempts {
		if resp, body, err = l.exchange(ctx, http.MethodPost, url, header, part); err != nil || resp.Header.Get("X-Goog-Upload-Status") != "" {
			return resp, body, err
		}
		if err := l.sleep(ctx, float64(int(1)<<attempt)); err != nil {
			return nil, nil, err
		}
	}
	return resp, body, nil
}

// BatchStatus implements llm.Batcher. The SDK reads neither counts nor the error of a job of this API, so
// the original has none of them.
func (l *LLM) BatchStatus(ctx context.Context, id string) (llm.BatchStatus, error) {
	job, err := l.batchJob(ctx, id)
	_, status := jobState(job)
	return llm.BatchStatus{Status: status}, err
}

func (l *LLM) batchJob(ctx context.Context, id string) (any, error) {
	if !batchName.MatchString(id) {
		return nil, openaicompat.PyError("ValueError", "Invalid batch job name: "+id+".")
	}
	return l.batchJSON(ctx, http.MethodGet, l.root+"/"+l.version+"/"+id, nil)
}

var jobStates = map[string]string{"SUCCEEDED": "completed", "FAILED": "failed", "CANCELLED": "cancelled", "EXPIRED": "expired",
	"PENDING": "in_progress", "RUNNING": "in_progress", "UNSPECIFIED": "in_progress"}

// jobState is the state as the SDK names it, and what it means. A state the SDK does not know is one of a running job.
func jobState(job any) (name, status string) {
	name, _ = get(get(job, "metadata"), "state").(string)
	short, isBatch := strings.CutPrefix(name, "BATCH_STATE_")
	if status = jobStates[short]; !isBatch || status == "" {
		return name, "in_progress"
	}
	return "JOB_STATE_" + short, status
}

// BatchResults implements llm.Batcher.
func (l *LLM) BatchResults(ctx context.Context, id string) ([]llm.BatchResult, error) {
	job, err := l.batchJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if state, status := jobState(job); status != "completed" {
		return nil, openaicompat.PyError("ValueError", fmt.Sprintf("Gemini batch %s is not completed yet (state: %s)", id, state))
	}
	file, _ := get(get(get(job, "metadata"), "output"), "responsesFile").(string)
	if file == "" {
		return nil, openaicompat.PyError("ValueError", fmt.Sprintf("Gemini batch %s completed but reported no output file "+
			"(submit_batch always uses file mode, so this is unexpected)", id))
	}
	_, data, err := l.batchExchange(ctx, http.MethodGet, l.root+"/"+l.version+"/"+file+":download?alt=media", nil, nil)
	if err != nil {
		return nil, err
	}
	return openaicompat.ParseLines(string(data), batchLine)
}

func batchLine(line any) (llm.BatchResult, error) {
	id := get(line, "key")
	if id == nil {
		id = get(line, "custom_id")
	}
	r := llm.BatchResult{CustomID: openaicompat.PyStr(id)}
	if e := get(line, "error"); pyval.Truthy(e) {
		r.Error = openaicompat.PyStr(e)
		return r, nil
	}
	response := get(line, "response")
	parts, _ := get(get(firstCandidate(response), "content"), "parts").([]any)
	var text strings.Builder
	for _, p := range parts {
		s, _ := get(p, "text").(string)
		text.WriteString(s)
	}
	content := text.String()
	r.Content, r.Usage = &content, usageOf(response)
	return r, nil
}

func (l *LLM) batchJSON(ctx context.Context, method, url string, body *pyjson.OrderedMap) (any, error) {
	_, data, err := l.batchExchange(ctx, method, url, body, nil)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, openaicompat.Classed(err)
	}
	return v, nil
}

func (l *LLM) batchExchange(ctx context.Context, method, url string, body *pyjson.OrderedMap, extra map[string]string) (*http.Response, []byte, error) {
	header, err := l.header(ctx)
	if err != nil {
		return nil, nil, err
	}
	for k, v := range extra {
		header.Set(k, v)
	}
	var payload []byte
	if body != nil {
		text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, nil, err
		}
		payload = []byte(text)
	}
	resp, data, err := l.exchange(ctx, method, url, header, payload)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = apiError(resp, data)
	}
	return resp, data, err
}

// exchange sends one request. Like the original's, it has no timeout of its own.
func (l *LLM) exchange(ctx context.Context, method, url string, header http.Header, payload []byte) (*http.Response, []byte, error) {
	resp, err := l.sendTo(ctx, method, url, header, payload)
	var data []byte
	if err == nil {
		data, err = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			err = &llm.TransportError{Class: "ClientPayloadError", Msg: "Response payload is not completed: " + err.Error(), Err: err}
		}
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	return resp, data, err
}
