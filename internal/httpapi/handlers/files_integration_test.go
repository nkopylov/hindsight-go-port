//go:build integration

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

type part struct{ name, contentType, data string }

// uploadFiles posts the files with the request field, left out when it is empty.
func (r *webhookRig) uploadFiles(bank, request string, files ...part) (int, map[string]any) {
	r.t.Helper()
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for _, f := range files {
		h := textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="` + f.name + `"`}}
		if f.contentType != "" {
			h.Set("Content-Type", f.contentType)
		}
		p, err := w.CreatePart(h)
		if err == nil {
			_, err = io.WriteString(p, f.data)
		}
		if err != nil {
			r.t.Fatal(err)
		}
	}
	if request != "" {
		if err := w.WriteField("request", request); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		r.t.Fatal(err)
	}
	resp, err := http.Post(r.base+"/v1/default/banks/"+bank+"/files/retain", w.FormDataContentType(), &form)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		r.t.Fatal(err)
	}
	return resp.StatusCode, out
}

func (r *webhookRig) operationID(body map[string]any) string {
	r.t.Helper()
	l, _ := body["operation_ids"].([]any)
	if len(l) != 1 {
		r.t.Fatalf("operation_ids: %v", body)
	}
	return l[0].(string)
}

// task is the payload of the bank's newest operation of a type.
func (r *webhookRig) task(bank, operationType string) (string, *pyjson.OrderedMap) {
	r.t.Helper()
	ctx := context.Background()
	c, err := r.pool.Acquire(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Release()
	var id, payload string
	if err := c.QueryRow(ctx, `SELECT operation_id::text, task_payload::text FROM `+fq.TableExplicit("async_operations", webhookTenant)+
		` WHERE bank_id = $1 AND operation_type = $2 ORDER BY created_at DESC LIMIT 1`, bank, operationType).Scan(&id, &payload); err != nil {
		r.t.Fatal(err)
	}
	p, err := pyjson.LoadsString(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	return id, p.(*pyjson.OrderedMap)
}

// convertFile runs the bank's newest conversion as the worker does and tells whether the file is
// still stored.
func (r *webhookRig) convertFile(bank string, env ...string) (stored bool, err error) {
	r.t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_PROVIDER=mock"}, env...))
	if err != nil {
		r.t.Fatal(err)
	}
	reg, err := parsers.New(&cfg.Static)
	if err != nil {
		r.t.Fatal(err)
	}
	e := engine.New(cfg, r.pool, tenantAuth{schema: webhookTenant}, clock.Real{})
	id, payload := r.task(bank, "file_convert_retain")
	x := &worker.Executor{Engine: e, Banks: banks.New(e), Parsers: reg}
	ctx := fq.WithSchema(context.Background(), webhookTenant)
	err = x.Execute(ctx, &worker.Task{OperationID: id, OperationType: "file_convert_retain", BankID: bank, Schema: webhookTenant, Payload: payload})
	key, _ := payload.Get("storage_key")
	_, missing := e.Files.Get(ctx, key.(string))
	return missing == nil, err
}

func plain(t *testing.T, v any) map[string]any {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Upstream test_file_retain.py::test_file_retain_validation_errors and its neighbours.
func TestFileRetainRefusals(t *testing.T) {
	url := webhookDB(t)
	r := newWebhookRig(t, url, "HINDSIGHT_API_FILE_CONVERSION_MAX_BATCH_SIZE=2", "HINDSIGHT_API_FILE_CONVERSION_MAX_BATCH_SIZE_MB=1",
		"HINDSIGHT_API_FILE_PARSER_ALLOWLIST=markitdown")
	bank := newBankID("files")
	if st, body := r.do("PUT", "/v1/default/banks/"+bank, map[string]any{}); st != 200 {
		t.Fatalf("create bank: %d %v", st, body)
	}
	file := part{"a.txt", "text/plain", "hello"}
	for name, c := range map[string]struct {
		request string
		files   []part
		status  int
		want    []string
	}{
		"count":          {`{"files_metadata": [{}, {}]}`, []part{file}, 400, []string{"files_metadata count (2) must match files count (1)"}},
		"root fields":    {`{"document_id": "x", "metadata": {"a": "b"}, "tags": ["t"], "update_mode": "replace"}`, []part{file}, 400, []string{"document_id, metadata, tags", "'files_metadata' entry", "'update_mode' is not supported"}},
		"broken JSON":    {`{`, []part{file}, 400, []string{"Invalid request JSON: "}},
		"JSON list":      {`[]`, []part{file}, 400, []string{"1 validation error for FileRetainRequest\n  Input should be an object [type=model_type, input_value=[], input_type=list]"}},
		"wrong types":    {`{"files_metadata": [{"tags": "x", "metadata": 1}]}`, []part{file}, 400, []string{"files_metadata.0.tags\n  Input should be a valid array [type=list_type", "Input should be an object [type=dict_type, input_value=1"}},
		"too many":       {`{}`, []part{file, file, file}, 400, []string{"Too many files. Maximum 2 files per request."}},
		"too large":      {`{}`, []part{{"a.txt", "", strings.Repeat("x", 1<<20)}, file}, 400, []string{"Total batch size (1.0MB) exceeds maximum of 1MB"}},
		"parser":         {`{"parser": ["iris", "markitdown"]}`, []part{file}, 400, []string{"Parser(s) not available (request-level parser): ['iris']. Available: ['markitdown']"}},
		"parser of file": {`{"files_metadata": [{"parser": "iris"}]}`, []part{file}, 400, []string{"Parser(s) not available (file 'a.txt'): ['iris']."}},
		"no files":       {`{}`, nil, 422, []string{"files"}},
		"no request":     {``, []part{file}, 422, []string{"request"}},
	} {
		t.Run(name, func(t *testing.T) {
			st, body := r.uploadFiles(bank, c.request, c.files...)
			detail, _ := json.Marshal(body["detail"])
			for _, w := range c.want {
				q, _ := json.Marshal(w)
				if st != c.status || !bytes.Contains(detail, q[1:len(q)-1]) {
					t.Errorf("%d %s, want %d with %q", st, detail, c.status, w)
				}
			}
		})
	}
	off := newWebhookRig(t, url, "HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=false")
	if st, body := off.uploadFiles(bank, "{}", file); st != 404 || body["detail"] != "File upload API is disabled. Set HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=true to enable." {
		t.Errorf("switched off: %d %v", st, body)
	}
}

func TestFileRetain(t *testing.T) {
	r, bank := newCatchupRig(t)
	st, body := r.uploadFiles(bank, `{"files_metadata": [{"document_id": "notes", "context": "work", "metadata": {"page": "1"}, "tags": ["t"],
		"timestamp": "2026-01-02T03:04:05Z", "strategy": "quick"}]}`, part{"nötes.csv", "text/csv", "a,b\n1,2\n"})
	if st != 200 {
		t.Fatalf("%d %v", st, body)
	}
	op := r.operationID(body)
	_, queued := r.task(bank, "file_convert_retain")
	task := plain(t, queued)
	key, _ := task["storage_key"].(string)
	if !strings.HasSuffix(key, "/nötes.csv") || !strings.Contains(key, "banks/"+bank+"/files/") {
		t.Errorf("storage key %q", key)
	}
	want := map[string]any{"type": "file_convert_retain", "operation_id": op, "bank_id": bank, "document_id": "notes", "storage_key": key,
		"original_filename": "nötes.csv", "content_type": "text/csv", "parser": []any{"markitdown"}, "context": "work", "metadata": map[string]any{"page": "1"},
		"tags": []any{"t"}, "document_tags": []any{}, "timestamp": "2026-01-02T03:04:05Z", "strategy": "quick"}
	for k, v := range want {
		if !reflect.DeepEqual(task[k], v) {
			t.Errorf("task %s = %v, want %v", k, task[k], v)
		}
	}

	if stored, err := r.convertFile(bank); err != nil || stored {
		t.Fatalf("%v, the file is stored: %v", err, stored)
	}
	retainID, payload := r.task(bank, "retain")
	if got, want := plain(t, payload), (map[string]any{"type": "batch_retain", "operation_id": retainID, "bank_id": bank, "strategy": "quick",
		"contents": []any{map[string]any{"content": "| a | b |\n| --- | --- |\n| 1 | 2 |", "document_id": "notes", "context": "work",
			"metadata": map[string]any{"page": "1"}, "tags": []any{"t"}, "event_date": "2026-01-02T03:04:05Z"}},
		"_file_metadata": map[string]any{"file_storage_key": key, "file_original_name": "nötes.csv", "file_content_type": "text/csv"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("retain task\n%v, want\n%v", got, want)
	}
	for id, status := range map[string]string{op: "completed", retainID: "pending"} {
		_, body := r.do("GET", "/v1/default/banks/"+bank+"/operations", nil)
		found := false
		for _, o := range body["operations"].([]any) {
			m := o.(map[string]any)
			if m["id"] == id {
				found = m["status"] == status && m["document_id"] == "notes" && m["filename"] == "nötes.csv"
			}
		}
		if !found {
			t.Errorf("operation %s is not %s with its document and file: %v", id, status, body["operations"])
		}
	}
	r.uploadFiles(bank, `{}`, part{"kept.txt", "", "text"})
	if stored, err := r.convertFile(bank, "HINDSIGHT_API_FILE_DELETE_AFTER_RETAIN=false"); err != nil || !stored {
		t.Errorf("%v, the kept file is stored: %v", err, stored)
	}
}

func TestFileConversionFailure(t *testing.T) {
	r, bank := newCatchupRig(t)
	st, body := r.uploadFiles(bank, `{}`, part{"movie.mp4", "video/mp4", "\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00\xff\xfe\x00"})
	if st != 200 {
		t.Fatalf("%d %v", st, body)
	}
	if stored, err := r.convertFile(bank); err != nil || !stored {
		t.Fatalf("%v, the file is stored: %v", err, stored)
	}
	_, one := r.do("GET", "/v1/default/banks/"+bank+"/operations/"+r.operationID(body), nil)
	msg, _ := one["error_message"].(string)
	if one["status"] != "failed" {
		t.Errorf("operation %v", one)
	}
	for _, w := range []string{"Failed to parse file 'movie.mp4': ", "not supported", ".mp4"} {
		if !strings.Contains(msg, w) {
			t.Errorf("error %q lacks %q", msg, w)
		}
	}
	_, one = r.do("GET", "/v1/default/banks/"+bank+"/operations?type=retain", nil)
	if l, _ := one["operations"].([]any); len(l) != 0 {
		t.Errorf("queued %v", l)
	}
}
