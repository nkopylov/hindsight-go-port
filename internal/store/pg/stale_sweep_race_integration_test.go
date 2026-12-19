//go:build integration

package pg_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// TestStaleSweepCatchesObservationCommittedAfterItsRead ports
// test_replace_consolidation_orphan_race.py (66a1d4d7f): a consolidation holding the fact FOR SHARE
// commits its observation after the sweep read the citing observations; the sweep must still
// delete it. Here the sweep's lock waits on that FOR SHARE, so the commit lands after the read.
func TestStaleSweepCatchesObservationCommittedAfterItsRead(t *testing.T) {
	ctx := context.Background()
	const sch, bank = "store_sweep_race_it", "sweep-race"
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{sch}, Configured: sch, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	racer, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer racer.Release()
	fact := uuid.New()
	if _, err := racer.Exec(ctx, `INSERT INTO `+sch+`.memory_units (id, bank_id, text, fact_type) VALUES ($1, $2, 'fact', 'world')`, fact, bank); err != nil {
		t.Fatal(err)
	}
	if _, err := racer.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	if _, err := racer.Exec(ctx, `SELECT id FROM `+sch+`.memory_units WHERE id = $1 FOR SHARE`, fact); err != nil {
		t.Fatal(err)
	}

	store := pg.New(fq.Names{Configured: sch})
	pid := make(chan uint32, 1)
	done := make(chan error, 1)
	go func() {
		done <- db.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			pid <- c.Raw().PgConn().PID()
			if _, err := store.DeleteStaleObservationsForMemories(ctx, c, bank, []uuid.UUID{fact}, nil); err != nil {
				return err
			}
			_, err := c.Exec(ctx, `DELETE FROM `+sch+`.memory_units WHERE id = $1`, fact)
			return err
		})
	}()
	sweeper := <-pid
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var waiting bool
		if err := racer.QueryRow(ctx, `SELECT wait_event_type IS NOT DISTINCT FROM 'Lock' FROM pg_stat_activity WHERE pid = $1`, sweeper).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweep never waited on the fact lock")
		}
	}
	if _, err := racer.Exec(ctx, `INSERT INTO `+sch+`.memory_units (bank_id, text, fact_type, source_memory_ids)
		VALUES ($1, 'racing observation', 'observation', $2::uuid[])`, bank, []string{fact.String()}); err != nil {
		t.Fatal(err)
	}
	if _, err := racer.Exec(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var orphans int
	if err := racer.QueryRow(ctx, `SELECT count(*) FROM `+sch+`.memory_units m
		WHERE m.bank_id = $1 AND m.fact_type = 'observation'
		  AND EXISTS (SELECT 1 FROM unnest(m.source_memory_ids) s WHERE NOT EXISTS (SELECT 1 FROM `+sch+`.memory_units u WHERE u.id = s))`,
		bank).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Fatalf("%d orphaned observations", orphans)
	}
}

// TestLivenessPreflightTakesNoRowLocks ports test_liveness_preflight_takes_no_row_locks
// (ddd9317cc): the preflight reads past a writer holding the facts' row locks.
func TestLivenessPreflightTakesNoRowLocks(t *testing.T) {
	ctx := context.Background()
	const sch, bank = "store_preflight_it", "preflight"
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{sch}, Configured: sch, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	writer, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	facts := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range facts {
		if _, err := writer.Exec(ctx, `INSERT INTO `+sch+`.memory_units (id, bank_id, text, fact_type) VALUES ($1, $2, 'fact', 'world')`, id, bank); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writer.Exec(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = writer.Exec(ctx, "ROLLBACK") }()
	if _, err := writer.Exec(ctx, `UPDATE `+sch+`.memory_units SET tags = '{session:2}' WHERE bank_id = $1`, bank); err != nil {
		t.Fatal(err)
	}
	store := pg.New(fq.Names{Configured: sch})
	reader, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Release()
	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	live, err := store.LiveSourceIDs(tctx, reader.Conn, bank, facts)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 2 || !live[facts[0]] || !live[facts[1]] {
		t.Fatalf("live %v", live)
	}
}
