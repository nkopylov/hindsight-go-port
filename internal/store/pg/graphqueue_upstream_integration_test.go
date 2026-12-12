//go:build integration

package pg_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const graphQueueSchema = "store_graph_queue_it"

var (
	kLow  = uuid.MustParse("00000000-0000-4000-8000-000000000001")
	kHigh = uuid.MustParse("ffffffff-ffff-4fff-8fff-ffffffffffff")
)

func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// barrier releases its n parties together.
type barrier struct {
	mu      sync.Mutex
	n, seen int
	open    chan struct{}
}

func newBarrier(n int) *barrier { return &barrier{n: n, open: make(chan struct{})} }

func (b *barrier) wait() {
	b.mu.Lock()
	b.seen++
	if b.seen == b.n {
		close(b.open)
	}
	b.mu.Unlock()
	<-b.open
}

// TestGraphQueueUpstream ports test_graph_maintenance_queue_race.py (the relink queue's claim
// protocol under real concurrent transactions) and the raw-SQL premises of
// test_graph_maintenance_deadlock.py (opposite lock orders deadlock, one shared order does not).
func TestGraphQueueUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{graphQueueSchema}, Configured: graphQueueSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 2, MaxSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	store := pg.New(fq.Names{Configured: graphQueueSchema})
	queue := graphQueueSchema + ".graph_maintenance_queue"
	const stale = 10 * time.Minute
	conn := func(t *testing.T) *pool.Conn {
		t.Helper()
		c, err := db.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	exec := func(t *testing.T, q string, args ...any) {
		t.Helper()
		c := conn(t)
		defer c.Release()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(t *testing.T, bankID string) []string {
		t.Helper()
		c := conn(t)
		defer c.Release()
		rows, err := c.Query(ctx, `SELECT unit_id::text FROM `+queue+` WHERE bank_id = $1 ORDER BY unit_id`, bankID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	enqueue := func(t *testing.T, c *tx.Conn, bankID string, units ...uuid.UUID) {
		t.Helper()
		if err := store.EnqueueGraphMaintenanceAtCommit(ctx, c, bankID, units); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(t *testing.T, c *tx.Conn, bankID string, limit int, now time.Time) []string {
		t.Helper()
		got, err := store.ClaimGraphMaintenanceBatch(ctx, c, bankID, limit, now, now.Add(-stale))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	finish := func(t *testing.T, c *tx.Conn, bankID string, units []string, at time.Time) {
		t.Helper()
		if err := store.FinishGraphMaintenanceBatch(ctx, c, bankID, units, at); err != nil {
			t.Fatal(err)
		}
	}
	bankOf := func(prefix string) string { return prefix + ids.NewUUID().String()[:8] }

	t.Run("QueueRace/requeue_during_relink_survives_finish", func(t *testing.T) {
		b, unit := bankOf("gmq-requeue-"), ids.NewUUID()
		c := conn(t)
		defer c.Release()
		enqueue(t, c.Conn, b, unit)
		at := time.Now().UTC()
		claimed := claim(t, c.Conn, b, 50, at)
		if !slices.Equal(claimed, []string{unit.String()}) {
			t.Fatalf("claimed %v", claimed)
		}
		enqueue(t, c.Conn, b, unit)
		finish(t, c.Conn, b, claimed, at)
		if got := queued(t, b); !slices.Equal(got, []string{unit.String()}) {
			t.Fatalf("queued after finish %v", got)
		}
		at = time.Now().UTC()
		finish(t, c.Conn, b, claim(t, c.Conn, b, 50, at), at)
		if got := queued(t, b); len(got) != 0 {
			t.Fatalf("queued %v", got)
		}
	})

	t.Run("QueueRace/requeue_does_not_wait_for_a_running_relink", func(t *testing.T) {
		b, unit := bankOf("gmq-nowait-"), ids.NewUUID()
		c := conn(t)
		enqueue(t, c.Conn, b, unit)
		at := time.Now().UTC()
		var claimed []string
		if err := c.Transaction(ctx, func(ctx context.Context) error {
			claimed = claim(t, c.Conn, b, 50, at)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		c.Release()
		worker := conn(t)
		defer worker.Release()
		err := worker.Transaction(ctx, func(ctx context.Context) error {
			mutation := conn(t)
			defer mutation.Release()
			mctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if err := mutation.Transaction(mctx, func(ctx context.Context) error {
				return store.EnqueueGraphMaintenanceAtCommit(ctx, mutation.Conn, b, []uuid.UUID{unit})
			}); err != nil {
				t.Fatalf("the re-queue waited on the running relink: %v", err)
			}
			finish(t, worker.Conn, b, claimed, at)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := queued(t, b); !slices.Equal(got, []string{unit.String()}) {
			t.Fatalf("queued %v", got)
		}
	})

	t.Run("QueueRace/finish_racing_requeue_keeps_the_signal", func(t *testing.T) {
		b, unit := bankOf("gmq-finish-"), ids.NewUUID()
		c := conn(t)
		enqueue(t, c.Conn, b, unit)
		at := time.Now().UTC()
		claimed := claim(t, c.Conn, b, 50, at)
		c.Release()
		worker := conn(t)
		defer worker.Release()
		requeued := make(chan error, 1)
		err := worker.Transaction(ctx, func(ctx context.Context) error {
			finish(t, worker.Conn, b, claimed, at)
			go func() {
				m, err := db.Acquire(context.Background())
				if err != nil {
					requeued <- err
					return
				}
				defer m.Release()
				requeued <- m.Transaction(context.Background(), func(ctx context.Context) error {
					return store.EnqueueGraphMaintenanceAtCommit(ctx, m.Conn, b, []uuid.UUID{unit})
				})
			}()
			select {
			case err := <-requeued:
				t.Fatalf("the re-queue did not wait on the uncommitted delete: %v", err)
			case <-time.After(time.Second):
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-requeued:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the re-queue never finished")
		}
		if got := queued(t, b); !slices.Equal(got, []string{unit.String()}) {
			t.Fatalf("queued %v", got)
		}
	})

	t.Run("QueueRace/claim_picks_oldest_and_skips_live_claims", func(t *testing.T) {
		b := bankOf("gmq-oldest-")
		oldest := uuid.MustParse("ffffffff-ffff-4fff-8fff-fffffffffff1")
		middle := uuid.MustParse("ffffffff-ffff-4fff-8fff-fffffffffff2")
		newest := uuid.MustParse("00000000-0000-4000-8000-000000000009")
		for i, u := range []uuid.UUID{oldest, middle, newest} {
			exec(t, `INSERT INTO `+queue+` (bank_id, unit_id, enqueued_at) VALUES ($1, $2, $3)`, b, u.String(), time.Date(2020, 1, 1+i, 0, 0, 0, 0, time.UTC))
		}
		c := conn(t)
		defer c.Release()
		now := time.Now().UTC()
		first := claim(t, c.Conn, b, 2, now)
		slices.Sort(first)
		if want := []string{oldest.String(), middle.String()}; !slices.Equal(first, want) {
			t.Fatalf("first claim %v, want %v", first, want)
		}
		if second := claim(t, c.Conn, b, 50, now.Add(time.Second)); !slices.Equal(second, []string{newest.String()}) {
			t.Fatalf("second claim %v", second)
		}
		if none := claim(t, c.Conn, b, 50, now.Add(2*time.Second)); len(none) != 0 {
			t.Fatalf("live claims were taken: %v", none)
		}
		if revived := claim(t, c.Conn, b, 50, now.Add(stale+5*time.Second)); len(revived) != 3 {
			t.Fatalf("revived %v, want all three", revived)
		}
		if got := queued(t, b); len(got) != 3 {
			t.Fatalf("claiming deleted rows: %v", got)
		}
	})

	t.Run("QueueRace/concurrent_enqueue_and_claim_never_deadlock", func(t *testing.T) {
		for round := range 20 {
			b := bankOf("gmq-dl-")
			exec(t, `INSERT INTO `+queue+` (bank_id, unit_id, enqueued_at) VALUES ($1, $2, '2020-01-01Z'), ($1, $3, '2020-01-02Z')`, b, kHigh.String(), kLow.String())
			errs := make(chan error, 2)
			go func() {
				c, err := db.Acquire(ctx)
				if err != nil {
					errs <- err
					return
				}
				defer c.Release()
				errs <- c.Transaction(ctx, func(ctx context.Context) error {
					return store.EnqueueGraphMaintenanceAtCommit(ctx, c.Conn, b, []uuid.UUID{kLow, kHigh})
				})
			}()
			go func() {
				c, err := db.Acquire(ctx)
				if err != nil {
					errs <- err
					return
				}
				defer c.Release()
				at := time.Now().UTC()
				var got []string
				if err := c.Transaction(ctx, func(ctx context.Context) error {
					var err error
					got, err = store.ClaimGraphMaintenanceBatch(ctx, c.Conn, b, 50, at, at.Add(-stale))
					return err
				}); err != nil {
					errs <- err
					return
				}
				errs <- c.Transaction(ctx, func(ctx context.Context) error {
					return store.FinishGraphMaintenanceBatch(ctx, c.Conn, b, got, at)
				})
			}()
			for range 2 {
				select {
				case err := <-errs:
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("round %d hung", round)
				}
			}
		}
	})

	insertOne := func(ctx context.Context, c *tx.Conn, bankID string, unit uuid.UUID) error {
		_, err := c.Exec(ctx, `INSERT INTO `+queue+` (bank_id, unit_id) VALUES ($1, $2) ON CONFLICT (bank_id, unit_id) DO NOTHING`, bankID, unit.String())
		return err
	}
	// twoTx runs the two step lists in concurrent transactions with a barrier after each first
	// step and returns their errors.
	twoTx := func(t *testing.T, steps [2][2]func(ctx context.Context, c *tx.Conn) error) []error {
		t.Helper()
		bar := newBarrier(2)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() {
				c, err := db.Acquire(ctx)
				if err != nil {
					errs[i] = err
					return
				}
				defer c.Release()
				errs[i] = c.Transaction(ctx, func(ctx context.Context) error {
					if err := steps[i][0](ctx, c.Conn); err != nil {
						bar.wait()
						return err
					}
					bar.wait()
					return steps[i][1](ctx, c.Conn)
				})
			})
		}
		wg.Wait()
		return errs
	}

	t.Run("Deadlock/unordered_concurrent_enqueue_deadlocks", func(t *testing.T) {
		b := bankOf("dl-bug-")
		ins := func(u uuid.UUID) func(context.Context, *tx.Conn) error {
			return func(ctx context.Context, c *tx.Conn) error { return insertOne(ctx, c, b, u) }
		}
		errs := twoTx(t, [2][2]func(context.Context, *tx.Conn) error{{ins(kLow), ins(kHigh)}, {ins(kHigh), ins(kLow)}})
		if !isDeadlock(errs[0]) && !isDeadlock(errs[1]) {
			t.Fatalf("want one transaction aborted with a deadlock, got %v", errs)
		}
	})

	t.Run("Deadlock/unordered_concurrent_sweep_and_upsert_deadlocks", func(t *testing.T) {
		b := bankOf("dl-sweep-")
		low := [2]uuid.UUID{uuid.MustParse("00000000-0000-4000-8000-000000000001"), uuid.MustParse("00000000-0000-4000-8000-000000000002")}
		high := [2]uuid.UUID{uuid.MustParse("ffffffff-ffff-4fff-8fff-fffffffffffe"), uuid.MustParse("ffffffff-ffff-4fff-8fff-ffffffffffff")}
		for i, id := range []uuid.UUID{low[0], low[1], high[0], high[1]} {
			exec(t, `INSERT INTO `+graphQueueSchema+`.entities (id, bank_id, canonical_name, first_seen, last_seen, mention_count)
				VALUES ($1, $2, $3, now(), now(), 1)`, id.String(), b, []string{"low-a", "low-b", "high-a", "high-b"}[i])
		}
		for _, p := range [][2]uuid.UUID{low, high} {
			exec(t, `INSERT INTO `+graphQueueSchema+`.entity_cooccurrences (entity_id_1, entity_id_2, cooccurrence_count, last_cooccurred)
				VALUES ($1, $2, 1, now())`, p[0].String(), p[1].String())
		}
		touch := func(p [2]uuid.UUID) func(context.Context, *tx.Conn) error {
			return func(ctx context.Context, c *tx.Conn) error {
				_, err := c.Exec(ctx, `UPDATE `+graphQueueSchema+`.entity_cooccurrences SET cooccurrence_count = cooccurrence_count + 1
					WHERE entity_id_1 = $1 AND entity_id_2 = $2`, p[0].String(), p[1].String())
				return err
			}
		}
		errs := twoTx(t, [2][2]func(context.Context, *tx.Conn) error{{touch(high), touch(low)}, {touch(low), touch(high)}})
		if !isDeadlock(errs[0]) && !isDeadlock(errs[1]) {
			t.Fatalf("want one transaction aborted with a deadlock, got %v", errs)
		}
	})

	t.Run("Deadlock/ordered_concurrent_enqueue_does_not_deadlock", func(t *testing.T) {
		b := bankOf("dl-fix-")
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				c, err := db.Acquire(ctx)
				if err != nil {
					errs <- err
					return
				}
				defer c.Release()
				errs <- c.Transaction(ctx, func(ctx context.Context) error {
					for _, u := range []uuid.UUID{kLow, kHigh} {
						if err := insertOne(ctx, c.Conn, b, u); err != nil {
							return err
						}
					}
					return nil
				})
			}()
		}
		for range 2 {
			if err := <-errs; err != nil {
				t.Fatalf("sorted concurrent inserts failed: %v", err)
			}
		}
		if got := queued(t, b); !slices.Equal(got, []string{kLow.String(), kHigh.String()}) {
			t.Fatalf("queued %v", got)
		}
	})
}
