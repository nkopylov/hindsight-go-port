//go:build integration

package runtime_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

// A reprocess that runs again after a worker restart skips the sub-batches it already committed
// (upstream 7ff344e46, test_reprocess_resume_subbatches.py).

func resumeBody() []string {
	var paras []string
	for i := range 18 {
		var words []string
		for j := range 60 {
			words = append(words, fmt.Sprintf("w%03dt%03d", i, j))
		}
		paras = append(paras, fmt.Sprintf("[Turn %d] Assistant: progress %d: ", i, i)+strings.Join(words, " "))
	}
	return paras
}

func (a *appendEnv) unitIDs(bankID, documentID string) []string {
	var out []string
	for _, u := range a.units(bankID, documentID) {
		out = append(out, u.id)
	}
	slices.Sort(out)
	return out
}

// reprocess is the queued reprocess of the document: a replacing, re-extracting retain under one
// operation, run again with the same operation id after a restart.
func (a *appendEnv) reprocess(bankID, documentID, body, operationID string) {
	a.t.Helper()
	it := item("content", body, "document_id", documentID, "update_mode", "replace", "force_reextract", true)
	if _, err := a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: []pipeline.Item{it},
		RC: &engine.RequestContext{Internal: true}, OperationID: operationID}); err != nil {
		a.t.Fatal(err)
	}
}

func (a *appendEnv) newOperation(bankID string) string {
	op := ids.NewUUID().String()
	a.exec(`INSERT INTO @async_operations (operation_id, bank_id, operation_type, status, task_payload)
		VALUES ($1, $2, 'retain', 'processing', '{}'::jsonb)`, op, bankID)
	return op
}

func TestReprocessResumeSubBatchesUpstream(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_CHUNK_SIZE=500", "HINDSIGHT_API_RETAIN_BATCH_TOKENS=700",
		"HINDSIGHT_API_ENABLE_OBSERVATIONS=false")

	t.Run("test_resumed_reprocess_skips_committed_subbatches", func(t *testing.T) {
		bankID, doc := a.bank("reprocess-resume"), "doc-resume"
		body := strings.Join(resumeBody(), "\n\n")
		if err := a.retain(bankID, item("content", body, "document_id", doc)); err != nil {
			t.Fatal(err)
		}
		original := a.unitIDs(bankID, doc)
		op := a.newOperation(bankID)
		a.reprocess(bankID, doc, body, op)
		after := a.unitIDs(bankID, doc)
		if len(after) == 0 || slices.ContainsFunc(after, func(id string) bool { return slices.Contains(original, id) }) {
			t.Fatalf("an uninterrupted reprocess kept facts from before it: %d of %d", len(after), len(original))
		}
		if n := len(a.chunkTexts(bankID, doc)); n < 8 {
			t.Fatalf("body too small to split into several sub-batches: %d chunks", n)
		}
		a.reprocess(bankID, doc, body, op)
		if got := a.unitIDs(bankID, doc); !slices.Equal(got, after) {
			t.Fatalf("resume changed the document's facts: %d -> %d", len(after), len(got))
		}
	})

	t.Run("test_reprocess_keeps_a_chunk_whose_text_repeats_in_a_later_subbatch", func(t *testing.T) {
		bankID, doc := a.bank("reprocess-repeat"), "doc-repeat"
		var words []string
		for j := range 60 {
			words = append(words, fmt.Sprintf("rep%03d", j))
		}
		repeated := "Repeated notice: " + strings.Join(words, " ")
		paras := resumeBody()
		paras[0], paras[len(paras)-1] = repeated, repeated
		body := strings.Join(paras, "\n\n")
		if err := a.retain(bankID, item("content", body, "document_id", doc)); err != nil {
			t.Fatal(err)
		}
		a.reprocess(bankID, doc, body, a.newOperation(bankID))
		texts := a.chunkTexts(bankID, doc)
		if texts[0] != repeated || texts[len(texts)-1] != repeated {
			t.Fatalf("the repeated paragraph must stay a chunk of its own: %q ... %q", texts[0], texts[len(texts)-1])
		}
		c, err := a.e.Pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		var n int
		if err := c.QueryRow(context.Background(), "SELECT count(*) FROM "+appendSchema+
			".chunks WHERE bank_id = $1 AND document_id = $2 AND chunk_index < $3", bankID, doc, len(texts)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != len(texts) {
			t.Fatalf("chunk indexes are not 0..%d", len(texts)-1)
		}
	})
}
