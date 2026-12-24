//go:build integration

package worker

import (
	"context"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/parsers"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Upstream test_file_retain.py::test_file_conversion_creates_separate_retain_operation, on a task as
// Python queues it.
func TestUpstreamFileConversionCreatesSeparateRetain(t *testing.T) {
	w := openRetainWebhookEnv(t, "file-convert-it")
	ctx := context.Background()
	reg, err := parsers.New(&w.e.Config.Static)
	if err != nil {
		t.Fatal(err)
	}
	x := &Executor{Engine: w.e, Banks: banks.New(w.e), Retain: w.entry, Parsers: reg}
	const (
		op  = "00000000-0000-4000-8000-00000000f11e"
		key = "tenants/x/banks/file-convert-it/files/1/test.txt"
		ops = retainWebhookSchema + ".async_operations"
	)
	if err := w.e.Files.Put(ctx, key, []byte("Alice moved to Berlin.")); err != nil {
		t.Fatal(err)
	}
	payload := `{"type": "file_convert_retain", "operation_id": "` + op + `", "bank_id": "file-convert-it", "document_id": "doc", "storage_key": "` + key + `",
		"original_filename": "test.txt", "content_type": "text/plain", "parser": ["markitdown"], "context": "test context",
		"metadata": {"source": "test"}, "tags": ["test_tag"], "document_tags": ["two_phase"], "timestamp": null}`
	w.exec("INSERT INTO "+ops+` (operation_id, bank_id, operation_type, status, task_payload) VALUES ($1, $2, 'file_convert_retain', 'processing', $3::jsonb)`, op, w.bankID, payload)
	run := func(id, operationType, text string) {
		t.Helper()
		p, err := pyjson.LoadsString(text)
		if err != nil {
			t.Fatal(err)
		}
		if err := x.Execute(ctx, &Task{OperationID: id, OperationType: operationType, BankID: w.bankID, Schema: retainWebhookSchema, Payload: p.(*pyjson.OrderedMap)}); err != nil {
			t.Fatal(err)
		}
	}
	run(op, "file_convert_retain", payload)
	if got := w.strings("SELECT status FROM "+ops+" WHERE operation_id = $1", op); !slices.Equal(got, []string{"completed"}) {
		t.Fatalf("conversion is %v", got)
	}
	retain := w.strings("SELECT operation_id::text FROM "+ops+" WHERE bank_id = $1 AND operation_type = 'retain' AND serialization_key = 'doc'", w.bankID)
	if len(retain) != 1 {
		t.Fatalf("retain operations %v", retain)
	}
	run(retain[0], "retain", w.strings("SELECT task_payload::text FROM "+ops+" WHERE operation_id = $1", retain[0])[0])
	got := w.strings("SELECT concat_ws('|', original_text, file_storage_key, file_original_name, file_content_type, tags::text) FROM "+
		retainWebhookSchema+".documents WHERE bank_id = $1 AND id = 'doc'", w.bankID)
	if want := "Alice moved to Berlin.|" + key + "|test.txt|text/plain|{test_tag,two_phase}"; len(got) != 1 || got[0] != want {
		t.Errorf("document %q, want %q", got, want)
	}
}
