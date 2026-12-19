//go:build integration

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	idgen "github.com/nkopylov/hindsight-go-port/internal/ids"
)

const claimSchema = "queue_claim_it"

type claimEnv struct {
	t     *testing.T
	ctx   context.Context
	db    *pool.Pool
	table string
	banks string
}

type opt struct {
	status      string
	ageSeconds  float64
	workerID    *string
	retryInSecs float64
	key         *string
	extra       map[string]any
	contents    []map[string]any
}

func sp(s string) *string { return &s }

func (e *claimEnv) exec(q string, args ...any) {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(e.ctx, q, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *claimEnv) bank(id string) string {
	e.exec(`INSERT INTO `+e.banks+` (bank_id, name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, id, id)
	return id
}

// insert queues one row created ageSeconds ago; a processing row is claimed at creation.
func (e *claimEnv) insert(bank, opType string, o opt) uuid.UUID {
	e.t.Helper()
	id := idgen.NewUUID()
	status := o.status
	if status == "" {
		status = "pending"
	}
	payload := map[string]any{"type": opType, "bank_id": bank, "operation_id": id.String()}
	for k, v := range o.extra {
		payload[k] = v
	}
	if o.contents != nil {
		payload["contents"] = o.contents
	}
	b, _ := json.Marshal(payload)
	e.exec(`
        INSERT INTO `+e.table+`
            (operation_id, bank_id, operation_type, status, task_payload, worker_id,
             created_at, claimed_at, next_retry_at, serialization_key, updated_at)
        VALUES ($1, $2, $3, $4, $5::jsonb, $6,
                now() - make_interval(secs => $7),
                CASE WHEN $4 = 'processing' THEN now() - make_interval(secs => $7) END,
                CASE WHEN $8 > 0 THEN now() + make_interval(secs => $8) END,
                $9, now())`,
		id.String(), bank, opType, status, string(b), o.workerID, o.ageSeconds, o.retryInSecs, o.key)
	return id
}

type claimArgs struct {
	shared   int
	reserved []Reservation
	cursor   string
	priority config.BankPriority
}

var errRollback = errors.New("rollback")

func (e *claimEnv) claimWith(a claimArgs, commit bool, then func(ctx context.Context, c *tx.Conn) error) Claimed {
	e.t.Helper()
	var out Claimed
	err := e.db.Transaction(e.ctx, func(ctx context.Context, c *tx.Conn) error {
		var err error
		out, err = ClaimTasks(ctx, c, e.table, "test-claim-worker", a.reserved, a.shared, a.cursor, a.priority, nil)
		if err != nil {
			return err
		}
		if then != nil {
			if err := then(ctx, c); err != nil {
				return err
			}
		}
		if !commit {
			return errRollback
		}
		return nil
	})
	if err != nil && !errors.Is(err, errRollback) {
		e.t.Fatal(err)
	}
	return out
}

func (e *claimEnv) claim(a claimArgs) Claimed { return e.claimWith(a, true, nil) }

func ids(c Claimed) []string {
	out := []string{}
	for _, r := range c.Rows {
		out = append(out, r.OperationID.String())
	}
	return out
}

func (e *claimEnv) status(id uuid.UUID) string {
	e.t.Helper()
	c, err := e.db.Acquire(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Release()
	var s string
	if err := c.QueryRow(e.ctx, `SELECT status FROM `+e.table+` WHERE operation_id = $1`, id.String()).Scan(&s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func strs(us ...uuid.UUID) []string {
	out := []string{}
	for _, u := range us {
		out = append(out, u.String())
	}
	return out
}

func count(claimed []string, of []uuid.UUID) int {
	n := 0
	for _, u := range of {
		if slices.Contains(claimed, u.String()) {
			n++
		}
	}
	return n
}

// TestClaimUpstream holds the ported upstream claim tests (bank fairness, bank serialization, the
// claim part of retain document serialization): one migrated schema, emptied before each subtest.
func TestClaimUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{claimSchema}, Configured: claimSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	run := func(name string, f func(e *claimEnv)) {
		t.Run(name, func(t *testing.T) {
			e := &claimEnv{t: t, ctx: ctx, db: db, table: fq.TableExplicit("async_operations", claimSchema),
				banks: fq.TableExplicit("banks", claimSchema)}
			e.exec(`DELETE FROM ` + e.table)
			e.exec(`DELETE FROM ` + e.banks)
			f(e)
		})
	}
	wantIDs := func(e *claimEnv, got []string, want []string) {
		e.t.Helper()
		if !slices.Equal(got, want) {
			e.t.Fatalf("claimed %v, want %v", got, want)
		}
	}

	// Bank fairness.
	backlog := func(e *claimEnv, bank string, n int) []uuid.UUID {
		var out []uuid.UUID
		for i := range n {
			out = append(out, e.insert(bank, "retain", opt{ageSeconds: float64(300 - i)}))
		}
		return out
	}
	run("rotation_reaches_a_bank_buried_behind_a_backlog", func(e *claimEnv) {
		bulk, quiet := e.bank("fair-a"), e.bank("fair-b")
		backlog(e, bulk, 5)
		q := e.insert(quiet, "retain", opt{ageSeconds: 1})
		wantIDs(e, ids(e.claim(claimArgs{shared: 1, cursor: bulk})), strs(q))
	})
	run("backfill_behind_the_rotation_is_still_oldest_first", func(e *claimEnv) {
		bulk, quiet := e.bank("fair-a"), e.bank("fair-b")
		b := backlog(e, bulk, 5)
		q := e.insert(quiet, "retain", opt{ageSeconds: 1})
		wantIDs(e, ids(e.claim(claimArgs{shared: 3, cursor: bulk})), strs(q, b[0], b[1]))
	})
	run("a_bank_alone_with_work_is_never_throttled", func(e *claimEnv) {
		bulk := e.bank("fair-a")
		b := backlog(e, bulk, 5)
		wantIDs(e, ids(e.claim(claimArgs{shared: 3, cursor: bulk})), strs(b[:3]...))
	})
	run("end_of_a_round_costs_neither_a_query_nor_an_empty_claim", func(e *claimEnv) {
		b := backlog(e, e.bank("fair-a"), 4)
		c := e.claim(claimArgs{shared: 3, cursor: "zzz-past-every-bank"})
		wantIDs(e, ids(c), strs(b[:3]...))
		if c.NextBankCursor != "" {
			e.t.Fatalf("cursor %q, want empty", c.NextBankCursor)
		}
	})
	run("cursor_reports_the_bank_the_rotation_served", func(e *claimEnv) {
		first, second := e.bank("fair-a"), e.bank("fair-b")
		e.insert(first, "retain", opt{ageSeconds: 300})
		e.insert(second, "retain", opt{ageSeconds: 1})
		if got := e.claim(claimArgs{shared: 1}).NextBankCursor; got != first {
			e.t.Fatalf("cursor %q, want %q", got, first)
		}
		if got := e.claim(claimArgs{shared: 1, cursor: first}).NextBankCursor; got != second {
			e.t.Fatalf("cursor %q, want %q", got, second)
		}
	})
	run("rotation_row_is_not_claimed_twice", func(e *claimEnv) {
		first, second := e.bank("fair-a"), e.bank("fair-b")
		oldest := e.insert(second, "retain", opt{ageSeconds: 900})
		e.insert(first, "retain", opt{ageSeconds: 10})
		got := ids(e.claim(claimArgs{shared: 10, cursor: first}))
		if got[0] != oldest.String() || len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(got) {
			e.t.Fatalf("claimed %v", got)
		}
	})
	run("rotation_skips_banks_with_nothing_claimable", func(e *claimEnv) {
		processing, deferred, consolidating, real := e.bank("fair-a"), e.bank("fair-b"), e.bank("fair-c"), e.bank("fair-d")
		e.insert(processing, "retain", opt{status: "processing", ageSeconds: 10, workerID: sp("other")})
		e.insert(deferred, "retain", opt{ageSeconds: 10, retryInSecs: 600})
		e.insert(consolidating, "consolidation", opt{ageSeconds: 10})
		r := e.insert(real, "retain", opt{ageSeconds: 10})
		c := e.claim(claimArgs{shared: 1})
		wantIDs(e, ids(c), strs(r))
		if c.NextBankCursor != real {
			e.t.Fatalf("cursor %q, want %q", c.NextBankCursor, real)
		}
	})
	run("rotation_spans_operation_types", func(e *claimEnv) {
		bulk, quiet := e.bank("fair-a"), e.bank("fair-b")
		e.insert(bulk, "file_convert_retain", opt{ageSeconds: 300})
		q := e.insert(quiet, "refresh_mental_model", opt{ageSeconds: 1})
		wantIDs(e, ids(e.claim(claimArgs{shared: 1, cursor: bulk})), strs(q))
	})
	run("rotation_does_not_break_document_serialization", func(e *claimEnv) {
		bulk, quiet := e.bank("fair-a"), e.bank("fair-b")
		e.insert(bulk, "retain", opt{ageSeconds: 300})
		e.insert(quiet, "retain", opt{status: "processing", ageSeconds: 100, workerID: sp("other"), key: sp("doc-1")})
		e.insert(quiet, "retain", opt{ageSeconds: 50, key: sp("doc-1")})
		free := e.insert(quiet, "retain", opt{ageSeconds: 40, key: sp("doc-2")})
		wantIDs(e, ids(e.claim(claimArgs{shared: 1, cursor: bulk})), strs(free))
	})

	// Bank serialization.
	series := func(e *claimEnv, bank, opType string, n int) []uuid.UUID {
		var out []uuid.UUID
		for i := range n {
			out = append(out, e.insert(bank, opType, opt{ageSeconds: float64(600 - i)}))
		}
		return out
	}
	for _, opType := range []string{"graph_maintenance", "consolidation"} {
		prefix := ""
		if opType == "consolidation" {
			prefix = "consolidation_"
		}
		run(prefix+"not_claimed_while_bank_has_run_in_flight", func(e *claimEnv) {
			bank := e.bank("ser-a")
			e.insert(bank, opType, opt{status: "processing", workerID: sp("other")})
			pending := e.insert(bank, opType, opt{})
			if slices.Contains(ids(e.claim(claimArgs{shared: 10})), pending.String()) || e.status(pending) != "pending" {
				e.t.Fatal("the pending row of a busy bank was claimed")
			}
		})
		run(prefix+"single_batch_claims_at_most_one_per_bank", func(e *claimEnv) {
			ops := series(e, e.bank("ser-a"), opType, 5)
			got := ids(e.claim(claimArgs{shared: 10}))
			if count(got, ops) != 1 || !slices.Contains(got, ops[0].String()) {
				e.t.Fatalf("claimed %v of %v", got, ops)
			}
		})
		run(prefix+"reserved_pool_is_serialised_too", func(e *claimEnv) {
			ops := series(e, e.bank("ser-a"), opType, 5)
			if n := count(ids(e.claim(claimArgs{reserved: []Reservation{{opType, 5}}})), ops); n != 1 {
				e.t.Fatalf("claimed %d of the bank's rows", n)
			}
		})
		run(prefix+"reserved_and_shared_phases_do_not_double_claim", func(e *claimEnv) {
			ops := series(e, e.bank("ser-a"), opType, 3)
			if n := count(ids(e.claim(claimArgs{shared: 5, reserved: []Reservation{{opType, 1}}})), ops); n != 1 {
				e.t.Fatalf("claimed %d of the bank's rows", n)
			}
		})
		run(prefix+"retry_blocked_older_row_does_not_block_a_claimable_one", func(e *claimEnv) {
			bank := e.bank("ser-a")
			e.insert(bank, opType, opt{ageSeconds: 300, retryInSecs: 3600})
			claimable := e.insert(bank, opType, opt{})
			if !slices.Contains(ids(e.claim(claimArgs{shared: 10})), claimable.String()) {
				e.t.Fatal("the claimable row was held back")
			}
		})
		run(prefix+"idle_bank_still_claimed_while_another_is_busy", func(e *claimEnv) {
			busy, idle := e.bank("ser-a"), e.bank("ser-b")
			e.insert(busy, opType, opt{status: "processing"})
			blocked := e.insert(busy, opType, opt{})
			claimable := e.insert(idle, opType, opt{})
			got := ids(e.claim(claimArgs{shared: 10}))
			if !slices.Contains(got, claimable.String()) || slices.Contains(got, blocked.String()) {
				e.t.Fatalf("claimed %v", got)
			}
		})
	}
	run("other_operation_types_unaffected", func(e *claimEnv) {
		bank := e.bank("ser-a")
		e.insert(bank, "graph_maintenance", opt{status: "processing"})
		retain := e.insert(bank, "retain", opt{})
		cons := e.insert(bank, "consolidation", opt{})
		got := ids(e.claim(claimArgs{shared: 10}))
		if !slices.Contains(got, retain.String()) || !slices.Contains(got, cons.String()) {
			e.t.Fatalf("claimed %v", got)
		}
	})
	run("not_starved_by_newer_pending_work", func(e *claimEnv) {
		bank := e.bank("ser-a")
		older := e.insert(bank, "graph_maintenance", opt{ageSeconds: 300})
		e.insert(bank, "retain", opt{})
		wantIDs(e, ids(e.claim(claimArgs{shared: 1})), strs(older))
	})
	run("consolidation_priority_tiers_are_serialised", func(e *claimEnv) {
		high, low := e.bank("ser-high"), e.bank("ser-low")
		highOps := series(e, high, "consolidation", 3)
		lowOps := series(e, low, "consolidation", 3)
		got := ids(e.claim(claimArgs{shared: 10, priority: config.BankPriority{{Pattern: high + "*", Priority: 10}, {Pattern: "*", Priority: 1}}}))
		if count(got, highOps) != 1 || count(got, lowOps) != 1 {
			e.t.Fatalf("claimed %v", got)
		}
	})
	run("scoped_consolidation_queues_behind_an_unscoped_one", func(e *claimEnv) {
		bank := e.bank("ser-a")
		running := e.insert(bank, "consolidation", opt{status: "processing"})
		scoped := e.insert(bank, "consolidation", opt{extra: map[string]any{"observation_scopes": [][]string{{"project"}}}})
		if slices.Contains(ids(e.claim(claimArgs{shared: 10})), scoped.String()) {
			e.t.Fatal("scoped consolidation claimed while the bank is busy")
		}
		e.exec(`UPDATE `+e.table+` SET status = 'completed' WHERE operation_id = $1`, running.String())
		if !slices.Contains(ids(e.claim(claimArgs{shared: 10})), scoped.String()) {
			e.t.Fatal("scoped consolidation not claimed once the bank is free")
		}
	})

	// Retain document serialization: the claim predicate against the database; the claims are
	// rolled back.
	retainOp := func(e *claimEnv, bank string, doc *string, content string, ageSeconds float64) uuid.UUID {
		item := map[string]any{"content": content}
		if doc != nil {
			item["document_id"] = *doc
			item["update_mode"] = "append"
		}
		return e.insert(bank, "retain", opt{ageSeconds: ageSeconds, key: doc, contents: []map[string]any{item},
			extra: map[string]any{"type": "batch_retain", "_tenant_id": "tenant-a", "_api_key_id": "key-a"}})
	}
	refreshOp := func(e *claimEnv, bank, mm string, ageSeconds float64) uuid.UUID {
		return e.insert(bank, "refresh_mental_model", opt{ageSeconds: ageSeconds, key: sp("mental_model:" + mm),
			extra: map[string]any{"mental_model_id": mm}})
	}
	unbounded := claimArgs{shared: 1000}
	run("claim_takes_only_one_retain_per_document", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		first := retainOp(e, bank, sp("doc-a"), "one", 3)
		retainOp(e, bank, sp("doc-a"), "two", 2)
		retainOp(e, bank, sp("doc-a"), "three", 1)
		wantIDs(e, ids(e.claimWith(unbounded, false, nil)), strs(first))
	})
	run("claim_does_not_serialize_across_documents", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		a := retainOp(e, bank, sp("doc-a"), "a1", 3)
		b := retainOp(e, bank, sp("doc-b"), "b1", 2)
		c := retainOp(e, bank, nil, "c1", 1)
		got := ids(e.claimWith(unbounded, false, nil))
		slices.Sort(got)
		want := strs(a, b, c)
		slices.Sort(want)
		wantIDs(e, got, want)
	})
	run("claim_waits_for_a_processing_peer", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		first := retainOp(e, bank, sp("doc-a"), "one", 2)
		retainOp(e, bank, sp("doc-a"), "two", 1)
		e.exec(`UPDATE `+e.table+` SET status = 'processing' WHERE operation_id = $1`, first.String())
		wantIDs(e, ids(e.claimWith(unbounded, false, nil)), []string{})
	})
	run("a_retain_waiting_out_a_retry_holds_the_line", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		first := retainOp(e, bank, sp("doc-a"), "one", 2)
		retainOp(e, bank, sp("doc-a"), "two", 1)
		e.exec(`UPDATE `+e.table+` SET next_retry_at = now() + interval '1 hour', retry_count = 1 WHERE operation_id = $1`, first.String())
		wantIDs(e, ids(e.claimWith(unbounded, false, nil)), []string{})
	})
	run("claim_waits_for_a_processing_refresh", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		first := refreshOp(e, bank, "mm-a", 2)
		refreshOp(e, bank, "mm-a", 1)
		e.exec(`UPDATE `+e.table+` SET status = 'processing' WHERE operation_id = $1`, first.String())
		wantIDs(e, ids(e.claimWith(unbounded, false, nil)), []string{})
	})
	run("a_retain_and_a_refresh_never_serialize_against_each_other", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		doc := retainOp(e, bank, sp("mental_model:mm-a"), "one", 2)
		refresh := refreshOp(e, bank, "mm-a", 1)
		got := ids(e.claimWith(unbounded, false, nil))
		slices.Sort(got)
		want := strs(doc, refresh)
		slices.Sort(want)
		wantIDs(e, got, want)
	})
	run("fetch_foldable_peers_returns_submission_order", func(e *claimEnv) {
		bank := e.bank("doc-bank")
		first := retainOp(e, bank, sp("doc-a"), "one", 4)
		second := retainOp(e, bank, sp("doc-a"), "two", 3)
		third := retainOp(e, bank, sp("doc-a"), "three", 2)
		retainOp(e, bank, sp("doc-b"), "other", 1)
		var got []string
		err := e.db.Transaction(e.ctx, func(ctx context.Context, c *tx.Conn) error {
			rows, err := FetchFoldableRetainPeers(ctx, c, e.table, bank, "doc-a", 1000)
			for _, r := range rows {
				got = append(got, r.OperationID.String())
			}
			if err != nil {
				return err
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			e.t.Fatal(err)
		}
		wantIDs(e, got, strs(first, second, third))
	})
}
