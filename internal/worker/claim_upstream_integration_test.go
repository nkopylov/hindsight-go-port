//go:build integration

package worker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const upstreamSchema = "worker_claim_it"

type beginCounter struct {
	mu     sync.Mutex
	begins int
}

func (b *beginCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(d.SQL), "begin") {
		b.mu.Lock()
		b.begins++
		b.mu.Unlock()
	}
	return ctx
}

func (b *beginCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *beginCounter) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.begins
}

// TestPollerClaimUpstream holds the poller-level claim tests: the bank cursor carried across claims,
// the claim-time fold, and one connection per claim cycle with one transaction per claim pass, on
// the one schema the Go worker polls (DV4-18).
func TestPollerClaimUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{upstreamSchema}, Configured: upstreamSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	tracer := &beginCounter{}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4, Tracer: tracer})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	table := fq.TableExplicit("async_operations", upstreamSchema)
	banks := fq.TableExplicit("banks", upstreamSchema)
	exec := func(t *testing.T, q string, args ...any) {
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
	insert := func(t *testing.T, bank, opType string, ageSeconds float64, key *string, payload map[string]any) string {
		t.Helper()
		exec(t, `INSERT INTO `+banks+` (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING`, bank)
		id := ids.NewUUID().String()
		if payload == nil {
			payload = map[string]any{"type": opType}
		}
		payload["bank_id"], payload["operation_id"] = bank, id
		b, _ := json.Marshal(payload)
		exec(t, `INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, serialization_key,
            created_at, updated_at) VALUES ($1, $2, $3, 'pending', $4::jsonb, $5, now() - make_interval(secs => $6), now())`,
			id, bank, opType, string(b), key, ageSeconds)
		return id
	}
	poller := func(workerID string, maxSlots int) *Poller {
		return &Poller{Pool: db, WorkerID: workerID, Schema: upstreamSchema, MaxSlots: maxSlots, byType: map[string]int{},
			TokenBudget: 100000, CountTokens: func(s string) int { return len([]rune(s)) }}
	}
	run := func(name string, f func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			exec(t, `DELETE FROM `+table)
			exec(t, `DELETE FROM `+banks)
			f(t)
		})
	}

	run("poller_cycles_banks_across_claims", func(t *testing.T) {
		bankIDs := []string{"cyc-a", "cyc-b", "cyc-c"}
		for off, bank := range bankIDs {
			for _, age := range []float64{float64(300 - off*100), float64(290 - off*100)} {
				insert(t, bank, "retain", age, nil, nil)
			}
		}
		p := poller("test-bankfair-rotation", 10)
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		var served []string
		for range len(bankIDs) + 1 {
			tasks := p.claimForSchema(ctx, c.Conn, p.Schema, nil, 1)
			if len(tasks) != 1 {
				t.Fatalf("claimed %d tasks", len(tasks))
			}
			served = append(served, tasks[0].BankID)
		}
		if want := append(slices.Clone(bankIDs), bankIDs[0]); !slices.Equal(served, want) {
			t.Fatalf("served %v, want %v", served, want)
		}
	})

	retain := func(t *testing.T, bank, doc, content string, age float64) string {
		item := map[string]any{"content": content, "document_id": doc, "update_mode": "append"}
		return insert(t, bank, "retain", age, &doc, map[string]any{"type": "batch_retain", "contents": []any{item},
			"_tenant_id": "tenant-a", "_api_key_id": "key-a"})
	}
	claimAll := func(t *testing.T, workerID string) []*Task {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		return poller(workerID, 1000).claimForSchema(ctx, c.Conn, upstreamSchema, nil, 1000)
	}
	contents := func(task *Task, key string) []string {
		v, _ := task.Payload.Get(key)
		var out []string
		for _, x := range v.([]any) {
			m := x.(*pyjson.OrderedMap)
			s, _ := m.Get(map[string]string{"contents": "content", "_fold_members": "operation_id"}[key])
			out = append(out, s.(string))
		}
		return out
	}
	run("claim_folds_queued_peers_into_one_execution", func(t *testing.T) {
		first := retain(t, "fold-bank", "doc-a", "turn one", 3)
		second := retain(t, "fold-bank", "doc-a", "turn two", 2)
		third := retain(t, "fold-bank", "doc-a", "turn three", 1)
		tasks := claimAll(t, "w-fold")
		if len(tasks) != 1 || tasks[0].OperationID != first || !slices.Equal(tasks[0].Folded, []string{second, third}) {
			t.Fatalf("tasks %+v", tasks)
		}
		if got := contents(tasks[0], "contents"); !slices.Equal(got, []string{"turn one", "turn two", "turn three"}) {
			t.Errorf("contents %v", got)
		}
		if got := contents(tasks[0], "_fold_members"); !slices.Equal(got, []string{first, second, third}) {
			t.Errorf("_fold_members %v", got)
		}
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		rows, err := c.Query(ctx, `SELECT DISTINCT status || '/' || worker_id FROM `+table+` WHERE bank_id = 'fold-bank'`)
		if err != nil {
			t.Fatal(err)
		}
		var states []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			states = append(states, s)
		}
		rows.Close()
		if !slices.Equal(states, []string{"processing/w-fold"}) {
			t.Errorf("states %v", states)
		}
	})
	run("fold_stops_at_a_foreign_document", func(t *testing.T) {
		first := retain(t, "fold-bank", "doc-a", "a1", 3)
		second := retain(t, "fold-bank", "doc-a", "a2", 2)
		other := retain(t, "fold-bank", "doc-b", "b1", 1)
		folds := map[string][]string{}
		for _, task := range claimAll(t, "w-fold2") {
			folds[task.OperationID] = task.Folded
		}
		if !slices.Equal(folds[first], []string{second}) || len(folds[other]) != 0 {
			t.Fatalf("folds %v", folds)
		}
		if _, ok := folds[other]; !ok {
			t.Fatal("the other document was not claimed")
		}
	})

	run("fold_stops_at_a_peer_waiting_out_a_retry", func(t *testing.T) {
		first := retain(t, "fold-retry-bank", "doc-a", "one", 3)
		second := retain(t, "fold-retry-bank", "doc-a", "two", 2)
		retain(t, "fold-retry-bank", "doc-a", "three", 1)
		exec(t, `UPDATE `+table+` SET next_retry_at = now() + interval '1 hour', retry_count = 1 WHERE operation_id = $1`, second)
		var got [][2]any
		for _, task := range claimAll(t, "w-fold-retry") {
			got = append(got, [2]any{task.OperationID, len(task.Folded)})
		}
		if len(got) != 1 || got[0] != [2]any{first, 0} {
			t.Fatalf("claimed %v, want only %s with no peers", got, first)
		}
	})

	cycle := func(t *testing.T, p *Poller) (acquires int64, begins int, claimed int) {
		t.Helper()
		a0, b0 := db.Stat().AcquireCount(), tracer.count()
		tasks, err := p.claimBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return db.Stat().AcquireCount() - a0, tracer.count() - b0, len(tasks)
	}
	run("claim_batch_acquires_one_connection_for_the_whole_cycle", func(t *testing.T) {
		for _, bank := range []string{"cr-a", "cr-b", "cr-c"} {
			insert(t, bank, "retain", 10, nil, nil)
		}
		acquires, _, claimed := cycle(t, poller("w-conn", 3))
		if acquires != 1 || claimed != 3 {
			t.Fatalf("%d acquires, %d claimed", acquires, claimed)
		}
	})
	run("acquire_count_does_not_grow_with_claimed_work", func(t *testing.T) {
		insert(t, "cr-a", "retain", 10, nil, nil)
		few, _, _ := cycle(t, poller("w-few", 1))
		for i := range 20 {
			insert(t, "cr-b", "retain", float64(10+i), nil, nil)
		}
		many, _, n := cycle(t, poller("w-many", 20))
		if few != 1 || many != 1 || n != 20 {
			t.Fatalf("acquires %d and %d, claimed %d", few, many, n)
		}
	})
	run("each_claim_pass_still_runs_in_its_own_transaction", func(t *testing.T) {
		insert(t, "cr-a", "retain", 20, nil, nil)
		insert(t, "cr-b", "retain", 10, nil, nil)
		acquires, begins, claimed := cycle(t, poller("w-tx", 2))
		if acquires != 1 || begins != 2 || claimed != 2 {
			t.Fatalf("%d acquires, %d transactions, %d claimed", acquires, begins, claimed)
		}
	})
}
