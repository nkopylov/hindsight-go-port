//go:build integration

package worker

import (
	"context"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
)

const allowSchema = "worker_allow_it"

// TestPortedOnlyLeavesTheRestPending: a ported-only worker claims the rows of the types it runs; an
// export and a converted file's retain stay pending, unowned, and a worker without the filter
// claims them.
func TestPortedOnlyLeavesTheRestPending(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{allowSchema}, Configured: allowSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	table := fq.TableExplicit("async_operations", allowSchema)
	exec := func(q string, args ...any) {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM ` + table)
	rows := map[string]struct{ opType, payload string }{
		"b-retain": {"retain", `{"type": "batch_retain", "contents": []}`},
		"b-file":   {"retain", `{"type": "batch_retain", "contents": [], "_file_metadata": {"file_storage_key": "k"}}`},
		"b-graph":  {"graph_maintenance", `{"type": "graph_maintenance"}`},
		"b-cons":   {"consolidation", `{"type": "consolidation"}`},
		"b-model":  {"refresh_mental_model", `{"type": "refresh_mental_model", "mental_model_id": "m"}`},
		"b-hook":   {"webhook_delivery", `{"type": "webhook_delivery", "url": "http://x", "event_type": "e", "payload": "{}"}`},
		"b-conv":   {"file_convert_retain", `{"type": "file_convert_retain", "storage_key": "k"}`},
		"b-know":   {"knowledge_ingest", `{"type": "knowledge_ingest"}`},
		"b-index":  {"vector_index_maintenance", `{"type": "vector_index_maintenance"}`},
	}
	for bank, r := range rows {
		exec(`INSERT INTO `+fq.TableExplicit("banks", allowSchema)+` (bank_id) VALUES ($1) ON CONFLICT DO NOTHING`, bank)
		exec(`INSERT INTO `+table+` (bank_id, operation_type, status, task_payload) VALUES ($1, $2, 'pending', $3::jsonb)`, bank, r.opType, r.payload)
	}

	claim := func(workerID string, allow *queue.Allow) []string {
		t.Helper()
		p := &Poller{Pool: db, WorkerID: workerID, Schema: allowSchema, MaxSlots: 10,
			Reservations: []queue.Reservation{{Type: "consolidation", Limit: 2}, {Type: "retain", Limit: 1}},
			Allow:        allow, byType: map[string]int{}}
		tasks, err := p.claimBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var banks []string
		for _, task := range tasks {
			banks = append(banks, task.BankID)
		}
		slices.Sort(banks)
		return banks
	}
	owners := func() map[string]string {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		rs, err := c.Query(ctx, `SELECT bank_id, status, COALESCE(worker_id, '') FROM `+table)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		out := map[string]string{}
		for rs.Next() {
			var bank, status, worker string
			if err := rs.Scan(&bank, &status, &worker); err != nil {
				t.Fatal(err)
			}
			out[bank] = status + "/" + worker
		}
		return out
	}

	if got := claim("go-worker", PortedOnly()); !slices.Equal(got, []string{"b-cons", "b-conv", "b-file", "b-graph", "b-hook", "b-know", "b-model", "b-retain"}) {
		t.Fatalf("ported-only claimed %v", got)
	}
	for bank, want := range map[string]string{"b-retain": "processing/go-worker", "b-graph": "processing/go-worker",
		"b-cons": "processing/go-worker", "b-model": "processing/go-worker", "b-hook": "processing/go-worker", "b-file": "processing/go-worker", "b-conv": "processing/go-worker", "b-know": "processing/go-worker", "b-index": "pending/"} {
		if got := owners()[bank]; got != want {
			t.Errorf("%s after the ported-only claim: %s, want %s", bank, got, want)
		}
	}
	if got := claim("go-worker", PortedOnly()); len(got) != 0 {
		t.Errorf("second ported-only claim took %v", got)
	}
	if got := claim("py-worker", nil); !slices.Equal(got, []string{"b-index"}) {
		t.Errorf("unfiltered claim took %v", got)
	}
}
