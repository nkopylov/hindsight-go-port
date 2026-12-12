//go:build integration

package banks_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

const lifecycleSchema = "banks_lifecycle_it"

// TestBankLifecycleDeadlockRetryUpstream ports test_bank_lifecycle_deadlock_retry.py: the bank
// create and delete transactions, with their per-bank vector index DDL, retry a transient
// deadlock (injected once by a trigger), and a create whose index DDL waits on a lock does not
// hold up other banks' writes.
func TestBankLifecycleDeadlockRetryUpstream(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{lifecycleSchema}, Configured: lifecycleSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + lifecycleSchema, "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=0"})
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "banks-lifecycle")
	opts.MinSize, opts.MaxSize = 1, 10
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	rc := &engine.RequestContext{Internal: true}
	bs := banks.New(e)
	raw := func(t *testing.T) *pgx.Conn {
		t.Helper()
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		return c
	}
	admin := raw(t)
	exec := func(t *testing.T, c *pgx.Conn, q string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	calls := func(t *testing.T, seq string) int64 {
		t.Helper()
		var n int64
		if err := admin.QueryRow(ctx, `SELECT last_value FROM `+lifecycleSchema+`.`+seq).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("bank_create_retries_transient_deadlock", func(t *testing.T) {
		exec(t, admin, `CREATE SEQUENCE `+lifecycleSchema+`.create_calls`)
		exec(t, admin, `CREATE FUNCTION `+lifecycleSchema+`.create_deadlock() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF nextval('`+lifecycleSchema+`.create_calls') = 1 THEN
					RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
				END IF;
				RETURN NEW;
			END $$`)
		exec(t, admin, `CREATE TRIGGER create_deadlock BEFORE INSERT ON `+lifecycleSchema+`.banks FOR EACH ROW EXECUTE FUNCTION `+lifecycleSchema+`.create_deadlock()`)
		defer func() {
			exec(t, admin, `DROP TRIGGER create_deadlock ON `+lifecycleSchema+`.banks`)
			exec(t, admin, `DROP FUNCTION `+lifecycleSchema+`.create_deadlock()`)
			exec(t, admin, `DROP SEQUENCE `+lifecycleSchema+`.create_calls`)
		}()
		b := "test-deadlock-" + ids.NewUUID().String()[:8]
		created, err := bs.EnsureBankExists(ctx, rc, b, nil)
		if err != nil || !created {
			t.Fatalf("created %v, %v", created, err)
		}
		if n := calls(t, "create_calls"); n != 2 {
			t.Fatalf("the create ran %d times, want one deadlock and one retry", n)
		}
		if _, err := bs.DeleteBank(ctx, rc, b, true); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("bank_delete_retries_transient_deadlock", func(t *testing.T) {
		b := "test-deadlock-" + ids.NewUUID().String()[:8]
		if _, err := bs.EnsureBankExists(ctx, rc, b, nil); err != nil {
			t.Fatal(err)
		}
		exec(t, admin, `CREATE SEQUENCE `+lifecycleSchema+`.drop_calls`)
		exec(t, admin, `CREATE FUNCTION `+lifecycleSchema+`.drop_deadlock() RETURNS event_trigger LANGUAGE plpgsql AS $$
			BEGIN
				IF nextval('`+lifecycleSchema+`.drop_calls') = 1 THEN
					RAISE EXCEPTION 'deadlock detected' USING ERRCODE = '40P01';
				END IF;
			END $$`)
		exec(t, admin, `CREATE EVENT TRIGGER drop_deadlock ON ddl_command_start WHEN TAG IN ('DROP INDEX') EXECUTE FUNCTION `+lifecycleSchema+`.drop_deadlock()`)
		defer func() {
			exec(t, admin, `DROP EVENT TRIGGER drop_deadlock`)
			exec(t, admin, `DROP FUNCTION `+lifecycleSchema+`.drop_deadlock()`)
			exec(t, admin, `DROP SEQUENCE `+lifecycleSchema+`.drop_calls`)
		}()
		res, err := bs.DeleteBank(ctx, rc, b, true)
		if err != nil || res == nil {
			t.Fatalf("delete: %+v, %v", res, err)
		}
		if n := calls(t, "drop_calls"); n != 4 {
			t.Fatalf("%d DROP INDEX statements, want the deadlocked first one and the three of the retry", n)
		}
		var left int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM `+lifecycleSchema+`.banks WHERE bank_id = $1`, b).Scan(&left); err != nil || left != 0 {
			t.Fatalf("bank left: %d %v", left, err)
		}
		var indexes int
		if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = $1 AND indexdef LIKE '%' || $2 || '%'`, lifecycleSchema, b).Scan(&indexes); err != nil || indexes != 0 {
			t.Fatalf("%d per-bank indexes left: %v", indexes, err)
		}
	})

	t.Run("bank_create_waiting_on_index_lock_does_not_stall_other_banks", func(t *testing.T) {
		tag := ids.NewUUID().String()[:8]
		other, newBank := "test-lockq-other-"+tag, "test-lockq-new-"+tag
		holder, dropper, observer := raw(t), raw(t), raw(t)
		index := "idx_lockq_" + tag
		exec(t, observer, `CREATE INDEX `+index+` ON `+lifecycleSchema+`.memory_units(bank_id) WHERE bank_id = '`+other+`'`)
		exec(t, observer, `INSERT INTO `+lifecycleSchema+`.banks (bank_id) VALUES ($1)`, other)
		defer func() {
			exec(t, observer, `DROP INDEX IF EXISTS `+lifecycleSchema+`.`+index)
			exec(t, observer, `DELETE FROM `+lifecycleSchema+`.memory_units WHERE bank_id = $1`, other)
			exec(t, observer, `DELETE FROM `+lifecycleSchema+`.banks WHERE bank_id = $1`, other)
		}()
		waitLock := func(t *testing.T, contains string) {
			t.Helper()
			deadline := time.Now().Add(30 * time.Second)
			for {
				var waiting bool
				if err := observer.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND position($1 in query) > 0)`, contains).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("nothing waits on a lock running %q", contains)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		tx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+lifecycleSchema+`.memory_units WHERE bank_id = $1`, other).Scan(&n); err != nil {
			t.Fatal(err)
		}
		dropped := make(chan error, 1)
		go func() {
			_, err := dropper.Exec(context.Background(), `DROP INDEX CONCURRENTLY `+lifecycleSchema+`.`+index)
			dropped <- err
		}()
		waitLock(t, "DROP INDEX CONCURRENTLY "+lifecycleSchema+"."+index)
		type outcome struct {
			created bool
			err     error
		}
		created := make(chan outcome, 1)
		go func() {
			c, err := bs.EnsureBankExists(context.Background(), rc, newBank, nil)
			created <- outcome{c, err}
		}()
		waitLock(t, "WHERE fact_type = 'world' AND bank_id = '"+newBank+"'")
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if _, err := observer.Exec(wctx, `INSERT INTO `+lifecycleSchema+`.memory_units (bank_id, text, fact_type) VALUES ($1, 'x', 'world')`, other); err != nil {
			t.Fatalf("another bank's write waited behind the create: %v", err)
		}
		select {
		case o := <-created:
			t.Fatalf("the create finished while its lock was held: %+v", o)
		default:
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-dropped:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("the drop never finished")
		}
		select {
		case o := <-created:
			if o.err != nil || !o.created {
				t.Fatalf("create: %+v", o)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the create never finished")
		}
		if _, err := bs.DeleteBank(ctx, rc, newBank, true); err != nil {
			t.Fatal(err)
		}
	})
}
