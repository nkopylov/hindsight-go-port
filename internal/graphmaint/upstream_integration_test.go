//go:build integration

package graphmaint_test

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/graphmaint"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

const gmSchema = "graphmaint_upstream_it"

// TestGraphMaintenanceUpstream ports the job-side tests of test_graph_maintenance_submit_dedup.py
// (the hand-off of work that arrived during a run) and test_graph_maintenance_deadlock.py's
// retry of a deadlocked entity-prune batch. Work arriving after the run's last relink claim and a
// transient deadlock are produced by triggers in the test schema.
func TestGraphMaintenanceUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{gmSchema}, Configured: gmSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + gmSchema, "HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "graphmaint-upstream")
	opts.MinSize, opts.MaxSize = 1, 10
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	rc := &engine.RequestContext{Internal: true}
	store := pg.New(fq.Names{Configured: gmSchema})
	job := &graphmaint.Job{Engine: e, Store: store}
	bs := banks.New(e)
	ops := gmSchema + ".async_operations"
	exec := func(t *testing.T, q string, args ...any) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	scan := func(t *testing.T, q string, args []any, dest ...any) {
		t.Helper()
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		if err := c.QueryRow(ctx, q, args...).Scan(dest...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	makeBank := func(t *testing.T, prefix string) string {
		t.Helper()
		id := prefix + ids.NewUUID().String()[:8]
		if _, err := bs.EnsureBankExists(ctx, rc, id, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	queueOne := func(t *testing.T, bankID string) {
		t.Helper()
		exec(t, `INSERT INTO `+gmSchema+`.graph_maintenance_queue (bank_id, unit_id) VALUES ($1, $2)`, bankID, ids.NewUUID().String())
	}
	countOps := func(t *testing.T, bankID string) int {
		t.Helper()
		var n int
		scan(t, `SELECT count(*) FROM `+ops+` WHERE bank_id = $1 AND operation_type = 'graph_maintenance'`, []any{bankID}, &n)
		return n
	}
	// arriveAfterLastClaim queues a new unit for bankID right after the second relink claim of the
	// next run, the claim that finds the queue drained, so it lands after the run's final claim.
	arriveAfterLastClaim := func(t *testing.T, bankID string) {
		t.Helper()
		exec(t, `CREATE SEQUENCE `+gmSchema+`.arrival_claims`)
		exec(t, `CREATE FUNCTION `+gmSchema+`.arrive() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF nextval('`+gmSchema+`.arrival_claims') = 2 THEN
					INSERT INTO `+gmSchema+`.graph_maintenance_queue (bank_id, unit_id) VALUES ('`+bankID+`', gen_random_uuid());
				END IF;
				RETURN NULL;
			END $$`)
		exec(t, `CREATE TRIGGER arrive AFTER UPDATE ON `+gmSchema+`.graph_maintenance_queue FOR EACH STATEMENT EXECUTE FUNCTION `+gmSchema+`.arrive()`)
		t.Cleanup(func() {
			exec(t, `DROP TRIGGER arrive ON `+gmSchema+`.graph_maintenance_queue`)
			exec(t, `DROP FUNCTION `+gmSchema+`.arrive()`)
			exec(t, `DROP SEQUENCE `+gmSchema+`.arrival_claims`)
		})
	}
	run := func(t *testing.T, bankID string, opID *string) graphmaint.Result {
		t.Helper()
		res, err := job.Run(ctx, bankID, rc, opID)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	t.Run("SubmitDedup/job_hands_off_when_work_lands_during_the_run", func(t *testing.T) {
		b := makeBank(t, "gm-dedup-")
		queueOne(t, b)
		arriveAfterLastClaim(t, b)
		if res := run(t, b, nil); res.RelinkUnitsProcessed != 1 {
			t.Fatalf("result %+v", res)
		}
		if n := countOps(t, b); n != 1 {
			t.Fatalf("%d follow-up jobs, want 1", n)
		}
	})

	t.Run("SubmitDedup/job_does_not_hand_off_when_queue_is_empty", func(t *testing.T) {
		b := makeBank(t, "gm-dedup-")
		run(t, b, nil)
		if n := countOps(t, b); n != 0 {
			t.Fatalf("%d follow-up jobs, want none", n)
		}
	})

	t.Run("SubmitDedup/job_does_not_chain_forever_when_it_drains_nothing", func(t *testing.T) {
		b := makeBank(t, "gm-dedup-")
		exec(t, `INSERT INTO `+gmSchema+`.graph_maintenance_queue (bank_id, unit_id, claimed_at) VALUES ($1, $2, now())`, b, ids.NewUUID().String())
		if res := run(t, b, nil); res.RelinkUnitsProcessed != 0 {
			t.Fatalf("result %+v", res)
		}
		if n := countOps(t, b); n != 0 {
			t.Fatalf("a run that drained nothing chained %d successors", n)
		}
	})

	t.Run("SubmitDedup/handoff_is_not_suppressed_by_the_jobs_own_row", func(t *testing.T) {
		b := makeBank(t, "gm-dedup-")
		queueOne(t, b)
		first, err := submit.GraphMaintenance(ctx, e, rc, b, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, `UPDATE `+ops+` SET status = 'processing' WHERE operation_id = $1::uuid`, first.OperationID)
		arriveAfterLastClaim(t, b)
		before := countOps(t, b)
		run(t, b, &first.OperationID)
		if after := countOps(t, b); after != before+1 {
			t.Fatalf("hand-off produced no successor (%d -> %d)", before, after)
		}
	})

	t.Run("SubmitDedup/handoff_survives_the_real_worker_path", func(t *testing.T) {
		exec(t, `DELETE FROM `+ops)
		b := makeBank(t, "gm-e2e-")
		queueOne(t, b)
		first, err := submit.GraphMaintenance(ctx, e, rc, b, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		poller := &worker.Poller{Pool: p, Clock: clock.Real{}, WorkerID: "probe-worker", Schema: gmSchema, MaxSlots: 1}
		claimed, err := poller.ClaimBatchInFlight(ctx, nil)
		if err != nil || len(claimed) != 1 || claimed[0].OperationID != first.OperationID {
			t.Fatalf("claimed %v, %v", claimed, err)
		}
		var status string
		scan(t, `SELECT status FROM `+ops+` WHERE operation_id = $1::uuid`, []any{first.OperationID}, &status)
		if status != "processing" {
			t.Fatalf("claimed row is %s", status)
		}
		arriveAfterLastClaim(t, b)
		before := countOps(t, b)
		x := &worker.Executor{Engine: e, Banks: bs, GraphMaint: job}
		if err := x.Execute(ctx, claimed[0]); err != nil {
			t.Fatal(err)
		}
		if after := countOps(t, b); after != before+1 {
			t.Fatalf("hand-off produced no successor through the worker path (%d -> %d)", before, after)
		}
	})

	t.Run("Deadlock/graph_maintenance_sweep_retries_on_deadlock", func(t *testing.T) {
		b := makeBank(t, "dl-fix-sweep-")
		entA, entB := ids.NewUUID().String(), ids.NewUUID().String()
		for i, ent := range []string{entA, entB} {
			exec(t, `INSERT INTO `+gmSchema+`.entities (id, bank_id, canonical_name, first_seen, last_seen, mention_count)
				VALUES ($1, $2, $3, now(), now(), 1)`, ent, b, []string{"alice", "bob"}[i])
			unit := ids.NewUUID().String()
			exec(t, `INSERT INTO `+gmSchema+`.memory_units (id, bank_id, text, fact_type, event_date, created_at, updated_at)
				VALUES ($1, $2, $3, 'experience', now(), now(), now())`, unit, b, []string{"with_alice", "with_bob"}[i])
			exec(t, `INSERT INTO `+gmSchema+`.unit_entities (unit_id, entity_id) VALUES ($1, $2)`, unit, ent)
		}
		exec(t, `INSERT INTO `+gmSchema+`.entity_cooccurrences (entity_id_1, entity_id_2, cooccurrence_count, last_cooccurred)
			VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid), 1, now())`, entA, entB)
		exec(t, `INSERT INTO `+gmSchema+`.entity_maintenance_queue (bank_id, entity_id) VALUES ($1, $2), ($1, $3)`, b, entA, entB)
		exec(t, `CREATE SEQUENCE `+gmSchema+`.prune_calls`)
		exec(t, `CREATE FUNCTION `+gmSchema+`.deadlock_once() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF nextval('`+gmSchema+`.prune_calls') = 1 THEN
					RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
				END IF;
				RETURN OLD;
			END $$`)
		exec(t, `CREATE TRIGGER deadlock_once BEFORE DELETE ON `+gmSchema+`.entity_cooccurrences FOR EACH ROW EXECUTE FUNCTION `+gmSchema+`.deadlock_once()`)
		defer func() {
			exec(t, `DROP TRIGGER deadlock_once ON `+gmSchema+`.entity_cooccurrences`)
			exec(t, `DROP FUNCTION `+gmSchema+`.deadlock_once()`)
			exec(t, `DROP SEQUENCE `+gmSchema+`.prune_calls`)
		}()
		res := run(t, b, nil)
		var calls int64
		scan(t, `SELECT last_value FROM `+gmSchema+`.prune_calls`, nil, &calls)
		if calls != 2 {
			t.Fatalf("the stale-cooccurrence delete ran %d times, want one deadlock and one retry", calls)
		}
		if res.OrphanEntitiesPruned != 0 || res.StaleCooccurrencesPruned != 1 {
			t.Fatalf("result %+v", res)
		}
	})
}
