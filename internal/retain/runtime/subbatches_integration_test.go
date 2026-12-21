//go:build integration

package runtime_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

func lines(prefix string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s fact number %d is stored here.\n\n", prefix, i)
	}
	return strings.TrimSpace(b.String())
}

// TestSubBatchesKeepEveryDocument: in a retain over the token budget, documents after the first sub-batch are
// appended to and replaced like the ones in it, whatever the sub-batch concurrency.
func TestSubBatchesKeepEveryDocument(t *testing.T) {
	for _, concurrency := range []string{"1", "4"} {
		t.Run("concurrency "+concurrency, func(t *testing.T) {
			a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_BATCH_TOKENS=100", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=200",
				"HINDSIGHT_API_RETAIN_SUBBATCH_CONCURRENCY="+concurrency)
			bankID := a.bank("sub_batches")
			big, bigger := lines("Old", 30), lines("New", 40)
			for doc, body := range map[string]string{"replaced": "The office is in Berlin.", "appended": "Bob joined in 2024.",
				"big": big, "bigappend": "Carol joined in 2023."} {
				if err := a.retain(bankID, item("content", body, "document_id", doc)); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.retain(bankID,
				item("content", lines("Filler", 9), "document_id", "filler"),
				item("content", "The office is in Munich.", "document_id", "replaced"),
				item("content", "Bob left in 2026.", "document_id", "appended", "update_mode", "append"),
				item("content", bigger, "document_id", "big"),
				item("content", bigger, "document_id", "bigappend", "update_mode", "append"),
			); err != nil {
				t.Fatal(err)
			}
			for doc, want := range map[string]string{"replaced": "The office is in Munich.",
				"appended": "Bob joined in 2024.\nBob left in 2026.", "big": bigger, "bigappend": "Carol joined in 2023.\n" + bigger} {
				if got := a.documentBody(bankID, doc); got != want {
					t.Errorf("%s: stored text has %d characters, want %d:\n%.120q", doc, len(got), len(want), got)
				}
				if got := a.storedChunks(bankID, doc); squash(got) != squash(want) {
					t.Errorf("%s: chunks hold %d characters, want %d:\n%.120q", doc, len(squash(got)), len(squash(want)), got)
				}
			}
			if got := a.unitTexts(bankID, "replaced"); strings.Contains(got, "Berlin") {
				t.Errorf("the replaced document kept its old facts: %s", got)
			}
			if got := a.unitTexts(bankID, "big"); strings.Contains(got, "Old fact") {
				t.Errorf("the replaced long document kept its old facts: %.200s", got)
			}
		})
	}
}

// TestSubBatchesWithoutDocumentID: a queued item over the budget and without a document id is one document.
func TestSubBatchesWithoutDocumentID(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_BATCH_TOKENS=100", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=200")
	bankID := a.bank("sub_batches_unnamed")
	body := lines("Queued", 30)
	if err := a.retain(bankID, item("content", "Bob is happy.", "document_id", "seed")); err != nil {
		t.Fatal(err)
	}
	op := ids.NewUUID().String()
	c, err := a.e.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(t.Context(), "INSERT INTO "+appendSchema+".async_operations (operation_id, bank_id, operation_type, result_metadata, status) "+
		"VALUES ($1, $2, 'retain', '{}', 'processing')", op, bankID)
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID, Items: []pipeline.Item{item("content", body)},
		OperationID: op, RC: &engine.RequestContext{Internal: true}}); err != nil {
		t.Fatal(err)
	}
	docs := a.otherDocuments(bankID, "seed")
	if len(docs) != 1 {
		t.Fatalf("%d documents, want 1", len(docs))
	}
	if got := a.documentBody(bankID, docs[0]); got != body {
		t.Errorf("stored text has %d characters, want %d", len(got), len(body))
	}
	if got := a.storedChunks(bankID, docs[0]); squash(got) != squash(body) {
		t.Errorf("chunks hold %d characters, want %d", len(squash(got)), len(squash(body)))
	}
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

func (a *appendEnv) storedChunks(bankID, documentID string) string {
	return strings.Join(a.strings("SELECT chunk_text FROM "+appendSchema+".chunks WHERE bank_id = $1 AND document_id = $2 ORDER BY chunk_index", bankID, documentID), "\n")
}

func (a *appendEnv) otherDocuments(bankID, except string) []string {
	return a.strings("SELECT id FROM "+appendSchema+".documents WHERE bank_id = $1 AND id <> $2", bankID, except)
}

func (a *appendEnv) strings(sql string, args ...any) []string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(a.t.Context())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(a.t.Context(), sql, args...)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		a.t.Fatal(err)
	}
	return out
}
