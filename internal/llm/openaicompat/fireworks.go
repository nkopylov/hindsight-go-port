package openaicompat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const fireworksTimeout = 60 * time.Second

// FireworksBatch are the settings of Fireworks' own Batch API: datasets and jobs of an account, on
// another host than its chat completions.
type FireworksBatch struct {
	AccountID string
	BaseURL   string
	// MaxWaitSeconds ends a job that stays pending; Fireworks leaves one there whose model has no batches.
	MaxWaitSeconds int
}

func (l *LLM) submitFireworks(ctx context.Context, requests []llm.BatchRequest) (string, error) {
	lines, err := JSONLines(requests, func(r llm.BatchRequest) *pyjson.OrderedMap {
		return object("custom_id", r.CustomID, "body", r.Body)
	})
	if err != nil {
		return "", err
	}
	input, output := "hs-batch-in-"+ids.NewHex(), "hs-batch-out-"+ids.NewHex()
	create := object("datasetId", input, "dataset", object("format", "CHAT", "exampleCount", strconv.Itoa(len(requests))))
	if _, err := l.fireworksJSON(ctx, http.MethodPost, "datasets", create); err != nil {
		return "", err
	}
	form, contentType, err := batchForm(lines, "application/jsonl")
	if err != nil {
		return "", err
	}
	if _, err := l.fireworks(ctx, http.MethodPost, "datasets/"+input+":upload", contentType, form); err != nil {
		return "", err
	}
	resource := "accounts/" + l.opts.Fireworks.AccountID + "/datasets/"
	job, err := l.fireworksJSON(ctx, http.MethodPost, "batchInferenceJobs",
		object("model", l.opts.Model, "inputDatasetId", resource+input, "outputDatasetId", resource+output))
	if err != nil {
		return "", err
	}
	return cmp.Or(lastSegment(get(job, "name")), output), nil
}

func (l *LLM) fireworksStatus(ctx context.Context, id string) (llm.BatchStatus, error) {
	job, err := l.fireworksJSON(ctx, http.MethodGet, "batchInferenceJobs/"+id, nil)
	if err != nil {
		return llm.BatchStatus{}, err
	}
	progress := get(job, "jobProgress")
	s := llm.BatchStatus{Status: fireworksState(get(job, "state")), Total: countOf(get(progress, "totalInputRequests")),
		Completed: countOf(get(progress, "successfullyProcessedRequests"))}
	if detail := get(job, "status"); truthy(detail) {
		s.Error = pyStr(detail)
	}
	created, _ := get(job, "createTime").(string)
	if d, err := pyiso.FromISOFormatReplaceZ(created); s.Status == "in_progress" && err == nil {
		d.Aware = true
		if l.now().Sub(d.Time()) > time.Duration(l.opts.Fireworks.MaxWaitSeconds)*time.Second {
			s.Status = "expired"
			s.Error = fmt.Sprintf("Fireworks batch %s exceeded max wait of %ds in state %s. The model may not be batch-eligible "+
				"(such jobs stay PENDING indefinitely).", id, l.opts.Fireworks.MaxWaitSeconds, pyval.Repr(get(job, "state")))
		}
	}
	return s, nil
}

func (l *LLM) fireworksResults(ctx context.Context, id string) ([]llm.BatchResult, error) {
	job, err := l.fireworksJSON(ctx, http.MethodGet, "batchInferenceJobs/"+id, nil)
	if err != nil {
		return nil, err
	}
	if state := get(job, "state"); fireworksState(state) != "completed" {
		return nil, PyError("ValueError", fmt.Sprintf("Fireworks batch %s is not completed yet (state: %s)", id, pyval.Repr(state)))
	}
	dataset := get(job, "outputDatasetId")
	if !truthy(dataset) {
		return nil, PyError("ValueError", fmt.Sprintf("Fireworks batch %s completed but reported no output dataset", id))
	}
	short := lastSegment(dataset)
	if short == "" {
		return nil, PyError("ValueError", fmt.Sprintf("Fireworks batch %s reported an unparseable output dataset: %s", id, pyval.Repr(dataset)))
	}
	download, err := l.fireworksJSON(ctx, http.MethodGet, "datasets/"+short+":getDownloadEndpoint", nil)
	if err != nil {
		return nil, err
	}
	urls, _ := get(download, "filenameToSignedUrls").(*pyjson.OrderedMap)
	if urls == nil || urls.Len() == 0 {
		return nil, PyError("ValueError", fmt.Sprintf("Fireworks batch %s returned no downloadable output files", id))
	}
	var out []llm.BatchResult
	for _, u := range urls.All() {
		// The URL is signed: no key goes with it.
		data, err := l.fireworksSend(ctx, http.MethodGet, pyStr(u), nil, nil)
		if err != nil {
			return nil, err
		}
		results, err := ParseLines(string(data), fireworksLine)
		if err != nil {
			return nil, err
		}
		out = append(out, results...)
	}
	return out, nil
}

func fireworksLine(line any) (llm.BatchResult, error) {
	response := get(line, "response")
	if response == nil {
		response = get(line, "body")
	}
	if m, ok := response.(*pyjson.OrderedMap); ok {
		if body, ok := m.Get("body"); ok {
			response = body
		}
	}
	return completionResult(pyStr(get(line, "custom_id")), response, get(line, "error")), nil
}

func fireworksState(v any) string {
	state, _ := v.(string)
	switch strings.TrimPrefix(pyfmt.Upper(state), "JOB_STATE_") {
	case "COMPLETED":
		return "completed"
	case "FAILED":
		return "failed"
	case "CANCELLED", "CANCELED":
		return "cancelled"
	case "EXPIRED":
		return "expired"
	}
	return "in_progress"
}

func lastSegment(v any) string {
	name, _ := v.(string)
	name = strings.TrimRight(name, "/")
	return name[strings.LastIndexByte(name, '/')+1:]
}

func countOf(v any) int64 {
	if s, ok := v.(string); ok {
		n, _ := strconv.ParseInt(s, 10, 64)
		return n
	}
	return intOf(v)
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func (l *LLM) fireworksJSON(ctx context.Context, method, path string, body *pyjson.OrderedMap) (any, error) {
	var payload []byte
	contentType := ""
	if body != nil {
		text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		payload, contentType = []byte(text), "application/json"
	}
	data, err := l.fireworks(ctx, method, path, contentType, payload)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, classed(err)
	}
	return v, nil
}

func (l *LLM) fireworks(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	f := l.opts.Fireworks
	if f.AccountID == "" {
		return nil, PyError("ValueError", "Fireworks batch inference requires an account id. "+
			"Set HINDSIGHT_API_FIREWORKS_ACCOUNT_ID to your Fireworks account id.")
	}
	header := http.Header{"Authorization": {"Bearer " + l.opts.APIKey}}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	return l.fireworksSend(ctx, method, strings.TrimRight(f.BaseURL, "/")+"/v1/accounts/"+f.AccountID+"/"+path, header, body)
}

func (l *LLM) fireworksSend(ctx context.Context, method, url string, header http.Header, body []byte) ([]byte, error) {
	a, err := remote.Send(ctx, l.batches, method, url, header, body, fireworksTimeout)
	if se := (*remote.StatusError)(nil); errors.As(err, &se) {
		return nil, &llm.StatusError{Status: se.Code, Class: "FireworksAPIError",
			Msg: fmt.Sprintf("Fireworks API %d for %s %s: %s", se.Code, method, url, pyfmt.Slice(se.Body, 0, 2000))}
	}
	if err != nil {
		return nil, err
	}
	return a.Body, nil
}
