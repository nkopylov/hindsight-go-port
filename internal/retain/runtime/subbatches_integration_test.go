//go:build integration

package runtime_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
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

// TestSubBatchesWithoutDocumentID: queued items over the budget and without a document id are one document each,
// under the ids Hindsight gives them, also when the operation runs again.
func TestSubBatchesWithoutDocumentID(t *testing.T) {
	a := openAppendEnv(t, "HINDSIGHT_API_RETAIN_BATCH_TOKENS=100", "HINDSIGHT_API_RETAIN_CHUNK_SIZE=200")
	bankID := a.bank("sub_batches_unnamed")
	bodies := []string{lines("Queued", 30), lines("Second", 25)}
	if err := a.retain(bankID, item("content", "Bob is happy.", "document_id", "seed")); err != nil {
		t.Fatal(err)
	}
	op := "6f1b0f0e-52a5-4c39-9d5c-6d0a1f1b7f10"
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
	for range 2 {
		if _, err := a.entry.RetainBatchAsync(context.Background(), entry.Request{BankID: bankID,
			Items:       []pipeline.Item{item("content", bodies[0]), item("content", "Short.", "document_id", "short"), item("content", bodies[1])},
			OperationID: op, RC: &engine.RequestContext{Internal: true}}); err != nil {
			t.Fatal(err)
		}
	}
	// str(uuid.uuid5(operation, str(index)))
	want := map[string]string{"a33278bc-fe0d-500c-8ad9-1c6a57dbeb86": bodies[0], "c0057796-d5f4-5239-8984-24eb7a7c84ea": bodies[1], "short": "Short."}
	docs := a.otherDocuments(bankID, "seed")
	if len(docs) != len(want) {
		t.Fatalf("documents %v, want %d", docs, len(want))
	}
	for id, body := range want {
		if got := a.documentBody(bankID, id); got != body {
			t.Errorf("%s: stored text has %d characters, want %d", id, len(got), len(body))
		}
		if got := a.storedChunks(bankID, id); squash(got) != squash(body) {
			t.Errorf("%s: chunks hold %d characters, want %d", id, len(squash(got)), len(squash(body)))
		}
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
