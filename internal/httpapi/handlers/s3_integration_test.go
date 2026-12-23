//go:build integration

package handlers

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// under are the stored keys of the bank.
func under(b *s3test.Server, bank string) (keys []string) {
	for _, k := range b.Keys() {
		if strings.HasPrefix(k, banks.StoragePrefix(webhookTenant, bank)) {
			keys = append(keys, k)
		}
	}
	return keys
}

func TestFileRetainInS3(t *testing.T) {
	bucket := s3test.New(t)
	r, _ := newLexServer(t, bucket.Environ()...)
	bank := newBankID("s3 ü.")
	r.exec("INSERT INTO "+fq.TableExplicit("banks", webhookTenant)+" (bank_id) VALUES ($1)", bank)
	path := strings.ReplaceAll(bank, " ", "%20")
	if st, body := r.uploadFiles(path, `{}`, part{"notes.txt", "", "text"}); st != http.StatusOK {
		t.Fatalf("%d %v", st, body)
	}
	if keys := under(bucket, bank); len(keys) != 1 || !strings.HasSuffix(keys[0], "/notes.txt") {
		t.Fatalf("stored %q", bucket.Keys())
	}
	if stored, err := r.convertFile(bank, bucket.Environ()...); err != nil || stored {
		t.Errorf("%v, the file is stored: %v", err, stored)
	}
	r.uploadFiles(path, `{}`, part{"kept.txt", "", "text"})
	if st, body := r.do("DELETE", "/v1/default/banks/"+path, nil); st != http.StatusOK || len(under(bucket, bank)) != 0 {
		t.Errorf("bank deleted: %d %v, left %q", st, body, under(bucket, bank))
	}

	bucket.Before = func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "<Code>SignatureDoesNotMatch</Code>")
		return true
	}
	st, body := r.uploadFiles("other", `{}`, part{"notes.txt", "", "text"})
	if detail, _ := body["detail"].(string); st != http.StatusInternalServerError ||
		!strings.HasPrefix(detail, "The operation lacked the necessary privileges to complete for path ") ||
		!strings.HasSuffix(detail, "Server returned non-2xx status code: 403 Forbidden: <Code>SignatureDoesNotMatch</Code>") {
		t.Errorf("wrong credentials: %d %v", st, body)
	}
	if resp, body := r.get("/v1/default/files/download/tenants/" + webhookTenant + "/banks/other/x"); resp.StatusCode != 404 || string(body) != `{"detail":"File not found"}` {
		t.Errorf("download with wrong credentials: %d %s", resp.StatusCode, body)
	}
}

func TestExportInS3(t *testing.T) {
	bucket := s3test.New(t)
	r, s := newLexServer(t, bucket.Environ()...)
	bank := newBankID("s3")
	r.exec("INSERT INTO "+fq.TableExplicit("banks", webhookTenant)+" (bank_id) VALUES ($1)", bank)
	st, body := r.do("POST", "/v1/default/banks/"+bank+"/transfer/export", nil)
	if st != http.StatusAccepted {
		t.Fatalf("%d %v", st, body)
	}
	ops, id := fq.TableExplicit("async_operations", webhookTenant), body["operation_id"].(string)
	task, err := pyjson.LoadsString(r.text("SELECT task_payload::text FROM "+ops+" WHERE operation_id = $1", id))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Transfer().RunExportBank(fq.WithSchema(t.Context(), webhookTenant), task.(*pyjson.OrderedMap), id); err != nil {
		t.Fatal(err)
	}
	r.exec("UPDATE "+ops+" SET status = 'completed' WHERE operation_id = $1", id)
	keys := under(bucket, bank)
	if len(keys) != 1 {
		t.Fatalf("stored %q", bucket.Keys())
	}
	url := r.text("SELECT result_metadata->>'download_url' FROM "+ops+" WHERE operation_id = $1", id)
	if !strings.HasPrefix(url, bucket.URL+"/bucket/"+keys[0]+"?X-Amz-") {
		t.Errorf("download_url %s", url)
	}
	resp, archive := r.get("/v1/default/files/download/" + keys[0])
	if resp.StatusCode != http.StatusOK || string(archive) != string(bucket.Objects[keys[0]]) {
		t.Errorf("download: %d, %d bytes", resp.StatusCode, len(archive))
	}
	if st, body := r.do("DELETE", "/v1/default/banks/"+bank+"/operations/"+id+"/delete", nil); st != http.StatusOK || len(under(bucket, bank)) != 0 {
		t.Errorf("operation deleted: %d %v, left %q", st, body, under(bucket, bank))
	}
}

func TestAttachmentsInS3(t *testing.T) {
	bucket := s3test.New(t)
	r := newAttachmentRig(t, bucket.Environ()...)
	want := func(data string, status, copies int) {
		t.Helper()
		n := 0
		for _, k := range under(bucket, "att_it") {
			if strings.Contains(k, attachmentID(data)) {
				n++
			}
		}
		st, inPostgres, rows := r.stored(data)
		if st != status || n != copies || rows != copies || inPostgres != 0 {
			t.Errorf("%s: status %d, %d objects, %d rows, %d files in Postgres; want %d and %d copies", data, st, n, rows, inPostgres, status, copies)
		}
	}
	words := map[string]any{"type": "text", "text": "Anna climbed the tall mountain in July."}
	r.retain(200, map[string]any{"document_id": "a", "content": []any{words, picture("shared"), picture("own")}},
		map[string]any{"document_id": "b", "content": []any{picture("shared"), words}})
	want("shared", 200, 2)
	want("own", 200, 1)
	r.retain(200, map[string]any{"document_id": "a", "content": []any{words, picture("shared")}})
	want("own", 404, 0)
	r.do("DELETE", "/v1/default/banks/att_it/documents/a", nil)
	want("shared", 200, 1)
	r.do("DELETE", "/v1/default/banks/att_it/memories", nil)
	want("shared", 404, 0)
}
