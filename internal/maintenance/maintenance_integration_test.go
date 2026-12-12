//go:build integration

package maintenance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
)

type env struct {
	t   *testing.T
	ctx context.Context
	url string
	e   *engine.Engine
	raw *pgxpool.Pool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	raw, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	v := &env{t: t, ctx: ctx, url: url, e: openEngine(t, url, "public"), raw: raw}
	v.exec(`INSERT INTO public.banks (bank_id, name) VALUES ('b', 'b') ON CONFLICT DO NOTHING`)
	return v
}

func openEngine(t *testing.T, url, configured string, extra ...string) *engine.Engine {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + configured}, extra...))
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(context.Background(), pool.Options{URL: url, MinSize: 1, MaxSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return engine.New(cfg, p, apikey.None{Schema: configured}, clock.Real{})
}

func (v *env) exec(sql string, args ...any) {
	v.t.Helper()
	if _, err := v.raw.Exec(v.ctx, sql, args...); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
}

func (v *env) count(sql string, args ...any) int {
	v.t.Helper()
	var n int
	if err := v.raw.QueryRow(v.ctx, sql, args...).Scan(&n); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (v *env) strings(sql string, args ...any) []string {
	v.t.Helper()
	rows, err := v.raw.Query(v.ctx, sql, args...)
	if err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			v.t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, x := range vals {
			parts[i] = fmt.Sprint(x)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		v.t.Fatal(err)
	}
	return out
}

func (v *env) bank(prefix, configJSON string) string {
	v.t.Helper()
	id := prefix + "-" + uuid.NewString()[:8]
	v.exec(`INSERT INTO public.banks (bank_id, name) VALUES ($1, $1)`, id)
	if configJSON != "" {
		v.exec(`UPDATE public.banks SET config = $2::jsonb WHERE bank_id = $1`, id, configJSON)
	}
	return id
}

func (v *env) fact(bankID, factType string, consolidated, failed bool) {
	v.t.Helper()
	v.exec(`
        INSERT INTO public.memory_units (id, bank_id, text, fact_type, created_at, consolidated_at, consolidation_failed_at)
        VALUES ($1, $2, 'a fact', $3, now(),
                CASE WHEN $4 THEN now() ELSE NULL END,
                CASE WHEN $5 THEN now() ELSE NULL END)`, uuid.New(), bankID, factType, consolidated, failed)
}

func (v *env) op(table, bankID, opType, status string, ageDays int, meta string) string {
	v.t.Helper()
	id := uuid.NewString()
	v.exec(`INSERT INTO `+table+` (operation_id, bank_id, operation_type, status, task_payload, result_metadata, updated_at)
        VALUES ($1, $2, $3, $4, '{}'::jsonb, $5::jsonb, now() - make_interval(days => $6))`, id, bankID, opType, status, meta, ageDays)
	return id
}

func (v *env) newSchema(prefix string, tables ...string) string {
	v.t.Helper()
	s := prefix + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	v.exec(`CREATE SCHEMA "` + s + `"`)
	for _, tb := range tables {
		v.exec(`CREATE TABLE "` + s + `".` + tb + ` (LIKE public.` + tb + ` INCLUDING DEFAULTS)`)
	}
	v.t.Cleanup(func() { _, _ = v.raw.Exec(context.Background(), `DROP SCHEMA IF EXISTS "`+s+`" CASCADE`) })
	return s
}

func (v *env) loop() *Loop { return New(v.e) }

func TestRetentionSweepPacing(t *testing.T) {
	v := newEnv(t)
	probe := func(expired, recent int) string {
		table := "retention_probe_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
		v.exec(`CREATE TABLE public.` + table + ` (id UUID PRIMARY KEY DEFAULT gen_random_uuid(), started_at TIMESTAMPTZ NOT NULL)`)
		v.exec(`INSERT INTO public.`+table+` (started_at) SELECT now() - INTERVAL '10 days' FROM generate_series(1, $1)`, expired)
		v.exec(`INSERT INTO public.`+table+` (started_at) SELECT now() FROM generate_series(1, $1)`, recent)
		t.Cleanup(func() { _, _ = v.raw.Exec(context.Background(), `DROP TABLE IF EXISTS public.`+table) })
		return table
	}

	t.Run("chunked_delete_drains_every_expired_row", func(t *testing.T) {
		table := probe(5, 1)
		l := v.loop()
		l.retentionBatchSize = 2
		deleted, err := l.purgeExpired(v.ctx, table, "started_at", 7)
		if err != nil || deleted != 5 {
			t.Fatalf("deleted %d (err %v), want 5 in chunks of 2, 2, 1", deleted, err)
		}
		if n := v.count(`SELECT count(*) FROM public.` + table); n != 1 {
			t.Fatalf("%d rows left, want the 1 inside the window", n)
		}
	})
	t.Run("per_run_batch_ceiling_bounds_one_sweep", func(t *testing.T) {
		table := probe(5, 1)
		l := v.loop()
		l.retentionBatchSize, l.retentionMaxBatches = 2, 1
		if _, err := l.purgeExpired(v.ctx, table, "started_at", 7); err != nil {
			t.Fatal(err)
		}
		if n := v.count(`SELECT count(*) FROM public.` + table); n != 4 {
			t.Fatalf("%d rows left, want 4 after one chunk of 2", n)
		}
	})
	t.Run("concurrent_sweepers_split_the_work_without_blocking", func(t *testing.T) {
		table := probe(20, 1)
		var wg sync.WaitGroup
		got := make([]int64, 3)
		errs := make([]error, 3)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l := v.loop()
				l.retentionBatchSize = 2
				got[i], errs[i] = l.purgeExpired(v.ctx, table, "started_at", 7)
			}()
		}
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			t.Fatal("sweepers blocked")
		}
		if got[0]+got[1]+got[2] != 20 || errs[0] != nil || errs[1] != nil || errs[2] != nil {
			t.Fatalf("deleted %v (errors %v), want 20 in total", got, errs)
		}
		if n := v.count(`SELECT count(*) FROM public.` + table); n != 1 {
			t.Fatalf("%d rows left, want 1", n)
		}
	})
	t.Run("a_stop_ends_the_sweep_before_the_next_chunk", func(t *testing.T) {
		table := probe(5, 0)
		l := v.loop()
		l.retentionBatchSize = 2
		l.signalStop()
		if deleted, err := l.purgeExpired(v.ctx, table, "started_at", 7); err != nil || deleted != 0 {
			t.Fatalf("deleted %d (err %v) after stop, want 0", deleted, err)
		}
	})
	t.Run("retention_job_purges_audit_and_trace_rows_past_their_windows", func(t *testing.T) {
		v.exec(`DELETE FROM public.audit_log`)
		v.exec(`DELETE FROM public.llm_requests`)
		v.exec(`INSERT INTO public.audit_log (action, transport, started_at) VALUES ('old', 'system', now() - INTERVAL '10 days'), ('new', 'system', now())`)
		v.exec(`INSERT INTO public.llm_requests (scope, status, started_at) VALUES ('old', 'ok', now() - INTERVAL '2 days'), ('new', 'ok', now())`)
		l := v.loop()
		l.Static = &config.StaticConfig{AuditLogRetentionDays: 7, LLMTraceEnabled: true, LLMTraceRetentionDays: 1, DatabaseSchema: "public"}
		if err := l.runRetention(v.ctx); err != nil {
			t.Fatal(err)
		}
		if a, r := v.strings(`SELECT action FROM public.audit_log`), v.strings(`SELECT scope FROM public.llm_requests`); !slices.Equal(a, []string{"new"}) || !slices.Equal(r, []string{"new"}) {
			t.Fatalf("audit_log %v, llm_requests %v: want only the new rows", a, r)
		}
		l.Static.LLMTraceEnabled = false
		v.exec(`INSERT INTO public.llm_requests (scope, status, started_at) VALUES ('old2', 'ok', now() - INTERVAL '2 days')`)
		if err := l.runRetention(v.ctx); err != nil {
			t.Fatal(err)
		}
		if n := v.count(`SELECT count(*) FROM public.llm_requests`); n != 2 {
			t.Fatalf("trace disabled: %d trace rows, want 2 (none purged)", n)
		}
	})
}

func TestReconcile(t *testing.T) {
	v := newEnv(t)
	on := `{"enable_observations": true, "enable_auto_consolidation": true}`

	t.Run("submits_eligible_skips_disabled_and_in_flight", func(t *testing.T) {
		eligible := v.bank("recon-eligible", on)
		disabled := v.bank("recon-disabled", `{"enable_auto_consolidation": false}`)
		inFlight := v.bank("recon-inflight", "")
		for _, b := range []string{eligible, disabled, inFlight} {
			v.fact(b, "experience", false, false)
		}
		v.op("public.async_operations", inFlight, "consolidation", "processing", 0, "{}")
		var submitted []string
		l := v.loop()
		l.submitConsolidation = func(_ context.Context, bankID string) error { submitted = append(submitted, bankID); return nil }
		if err := l.runReconcile(v.ctx); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(submitted, eligible) || slices.Contains(submitted, disabled) || slices.Contains(submitted, inFlight) {
			t.Fatalf("submitted %v: want %s, not %s or %s", submitted, eligible, disabled, inFlight)
		}
	})
	t.Run("observations_off_is_not_submitted", func(t *testing.T) {
		b := v.bank("recon-noobs", `{"enable_observations": false}`)
		v.fact(b, "world", false, false)
		var submitted []string
		l := v.loop()
		l.submitConsolidation = func(_ context.Context, bankID string) error { submitted = append(submitted, bankID); return nil }
		_ = l.runReconcile(v.ctx)
		if slices.Contains(submitted, b) {
			t.Fatal("a bank with observations off was submitted")
		}
	})
	t.Run("a_stop_ends_the_reconcile_between_banks", func(t *testing.T) {
		for i := range 3 {
			v.fact(v.bank(fmt.Sprintf("recon-stop%d", i), on), "experience", false, false)
		}
		l := v.loop()
		var submitted []string
		l.submitConsolidation = func(_ context.Context, bankID string) error {
			submitted = append(submitted, bankID)
			l.signalStop()
			return nil
		}
		_ = l.runReconcile(v.ctx)
		if len(submitted) != 1 {
			t.Fatalf("submitted %v, want one bank before the stop", submitted)
		}
	})
	t.Run("submits_a_consolidation_operation_once", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		v.exec(`UPDATE public.memory_units SET consolidated_at = now() WHERE consolidated_at IS NULL`)
		b := v.bank("recon-real", on)
		v.fact(b, "experience", false, false)
		for range 2 {
			if err := v.loop().runReconcile(v.ctx); err != nil {
				t.Fatal(err)
			}
		}
		got := v.strings(`SELECT bank_id, operation_type, status, task_payload->>'type' FROM public.async_operations`)
		if want := []string{b + "|consolidation|pending|consolidation"}; !slices.Equal(got, want) {
			t.Fatalf("operations %v, want %v", got, want)
		}
	})
}

type archiveRecorder struct {
	mu   sync.Mutex
	keys []string
}

func (a *archiveRecorder) DeleteFilesQuietly(_ context.Context, keys, _ []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.keys = append(a.keys, keys...)
}

func TestOperationCleanupJob(t *testing.T) {
	v := newEnv(t)
	cleanupLoop := func(e *engine.Engine, days, batch int) *Loop {
		l := New(e)
		l.Static = &config.StaticConfig{OperationRetentionDays: days, OperationCleanupBatchSize: batch, DatabaseSchema: e.Config.Static.DatabaseSchema}
		return l
	}

	t.Run("only_schemas_reported_as_expired_are_pruned", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		old := v.op("public.async_operations", "b", "retain", "completed", 10, "{}")
		recent := v.op("public.async_operations", "b", "retain", "completed", 0, "{}")
		pending := v.op("public.async_operations", "b", "retain", "pending", 10, "{}")
		stranger := v.newSchema("mtstranger", "async_operations")
		strangerOp := v.op(`"`+stranger+`".async_operations`, "b", "retain", "failed", 10, "{}")
		if err := cleanupLoop(v.e, 1, 1000).runOperationCleanup(v.ctx); err != nil {
			t.Fatal(err)
		}
		left := v.strings(`SELECT operation_id::text FROM public.async_operations ORDER BY operation_id`)
		want := []string{recent, pending}
		slices.Sort(want)
		if !slices.Equal(left, want) || slices.Contains(left, old) {
			t.Fatalf("public left %v, want %v", left, want)
		}
		if n := v.count(`SELECT count(*) FROM "`+stranger+`".async_operations WHERE operation_id = $1`, strangerOp); n != 1 {
			t.Fatal("a schema no tenant claims was pruned")
		}
	})
	t.Run("nothing_expired_anywhere_skips_pruning_entirely", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		v.op("public.async_operations", "b", "retain", "completed", 0, "{}")
		if err := cleanupLoop(v.e, 30, 1000).runOperationCleanup(v.ctx); err != nil {
			t.Fatal(err)
		}
		if n := v.count(`SELECT count(*) FROM public.async_operations`); n != 1 {
			t.Fatalf("%d rows, want 1", n)
		}
	})
	t.Run("missing_routine_skips_the_sweep", func(t *testing.T) {
		bare := v.newSchema("mtbare", "async_operations")
		e := openEngine(t, v.url, bare)
		id := v.op(`"`+bare+`".async_operations`, "b", "retain", "completed", 10, "{}")
		if err := cleanupLoop(e, 1, 1000).runOperationCleanup(v.ctx); err != nil {
			t.Fatal(err)
		}
		if n := v.count(`SELECT count(*) FROM "`+bare+`".async_operations WHERE operation_id = $1`, id); n != 1 {
			t.Fatal("pruned without its discovery routine")
		}
	})
	t.Run("archive_purge_shares_the_prune_batch_bound", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		for i := range 3 {
			v.op("public.async_operations", "b", "export_bank", "completed", 10+i, fmt.Sprintf(`{"storage_key": "exports/k%d"}`, i))
		}
		v.op("public.async_operations", "b", "export_bank", "completed", 20, `{"storage_key": ""}`)
		l := cleanupLoop(v.e, 1, 2)
		rec := &archiveRecorder{}
		l.Archives = rec
		if err := l.runOperationCleanup(v.ctx); err != nil {
			t.Fatal(err)
		}
		if want := []string{"exports/k2"}; !slices.Equal(rec.keys, want) {
			t.Fatalf("archives deleted %v, want %v (of the oldest 2, the one with a key)", rec.keys, want)
		}
	})
	t.Run("batch_parent_goes_before_its_children", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		parent := v.op("public.async_operations", "b", "batch_retain", "completed", 10, "{}")
		child := v.op("public.async_operations", "b", "retain", "completed", 10, fmt.Sprintf(`{"parent_operation_id": %q}`, parent))
		l := cleanupLoop(v.e, 1, 1000)
		_ = l.runOperationCleanup(v.ctx)
		if left := v.strings(`SELECT operation_id::text FROM public.async_operations`); !slices.Equal(left, []string{child}) {
			t.Fatalf("first pass left %v, want the child only", left)
		}
		_ = l.runOperationCleanup(v.ctx)
		if n := v.count(`SELECT count(*) FROM public.async_operations`); n != 0 {
			t.Fatalf("second pass left %d rows", n)
		}
	})
	t.Run("cancelled_child_cancels_its_pending_parent", func(t *testing.T) {
		v.exec(`DELETE FROM public.async_operations`)
		parent := v.op("public.async_operations", "b", "batch_retain", "pending", 0, "{}")
		v.op("public.async_operations", "b", "retain", "cancelled", 10, fmt.Sprintf(`{"parent_operation_id": %q}`, parent))
		_ = cleanupLoop(v.e, 1, 1000).runOperationCleanup(v.ctx)
		got := v.strings(`SELECT operation_id::text, status, error_message FROM public.async_operations`)
		if want := []string{parent + "|cancelled|Cancelled because a child operation was cancelled"}; !slices.Equal(got, want) {
			t.Fatalf("rows %v, want %v", got, want)
		}
	})
}

func TestMaintenanceRoutines(t *testing.T) {
	v := newEnv(t)
	needing := func() []string {
		return v.strings(`SELECT schema_name, bank_id FROM public.banks_needing_consolidation()`)
	}
	has := func(rows []string, bank string) int {
		n := 0
		for _, r := range rows {
			if strings.HasSuffix(r, "|"+bank) {
				n++
			}
		}
		return n
	}

	t.Run("banks_needing_consolidation_filters", func(t *testing.T) {
		eligible := v.bank("maint-eligible", "")
		world := v.bank("maint-world", "")
		done := v.bank("maint-done", "")
		failed := v.bank("maint-failed", "")
		inFlight := v.bank("maint-inflight", "")
		disabled := v.bank("maint-disabled", `{"enable_auto_consolidation": false}`)
		v.fact(eligible, "experience", false, false)
		v.fact(world, "world", false, false)
		v.fact(done, "experience", true, false)
		v.fact(failed, "experience", false, true)
		v.fact(inFlight, "experience", false, false)
		v.op("public.async_operations", inFlight, "consolidation", "pending", 0, "{}")
		v.fact(disabled, "experience", false, false)
		rows := needing()
		if has(rows, eligible) != 1 || has(rows, world) != 1 || has(rows, done) != 0 || has(rows, failed) != 0 ||
			has(rows, inFlight) != 0 || has(rows, disabled) != 0 {
			t.Fatalf("rows %v", rows)
		}
	})
	t.Run("banks_needing_consolidation_includes_in_flight_after_completion", func(t *testing.T) {
		b := v.bank("maint-completed-op", "")
		v.fact(b, "experience", false, false)
		v.op("public.async_operations", b, "consolidation", "completed", 0, "{}")
		if has(needing(), b) != 1 {
			t.Fatal("a completed consolidation suppressed the bank")
		}
	})
	t.Run("banks_needing_consolidation_skips_schema_with_vanished_table", func(t *testing.T) {
		s := v.newSchema("mtvanish", "memory_units")
		for _, r := range needing() {
			if strings.HasPrefix(r, s+"|") {
				t.Fatalf("half-built schema reported: %v", r)
			}
		}
	})
	t.Run("banks_needing_consolidation_skips_schema_locked_by_ddl", func(t *testing.T) {
		b := v.bank("maint-locked", "")
		v.fact(b, "experience", false, false)
		s := v.newSchema("mtlocked", "memory_units", "banks")
		blocker, err := v.e.Pool.Acquire(v.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Release()
		if _, err := blocker.Exec(v.ctx, `BEGIN`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = blocker.Exec(context.Background(), `ROLLBACK`) }()
		if _, err := blocker.Exec(v.ctx, `LOCK TABLE "`+s+`".banks IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(v.ctx, 15*time.Second)
		defer cancel()
		rows, err := v.raw.Query(ctx, `SELECT schema_name, bank_id FROM public.banks_needing_consolidation()`)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var sc, bk string
			if err := rows.Scan(&sc, &bk); err != nil {
				t.Fatal(err)
			}
			got = append(got, sc+"|"+bk)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if has(got, b) != 1 {
			t.Fatalf("rows %v: the scan must go on past the locked schema", got)
		}
		for _, r := range got {
			if strings.HasPrefix(r, s+"|") {
				t.Fatal("a schema under concurrent DDL was reported")
			}
		}
	})
	t.Run("schemas_with_expired_rows", func(t *testing.T) {
		v.exec(`INSERT INTO public.audit_log (action, transport, started_at) VALUES ('t', 'system', now() - INTERVAL '10 days')`)
		if got := v.strings(`SELECT * FROM public.schemas_with_expired_rows('audit_log', 'started_at', 7)`); !slices.Contains(got, "public") {
			t.Fatalf("7 days: %v", got)
		}
		if got := v.strings(`SELECT * FROM public.schemas_with_expired_rows('audit_log', 'started_at', 36500)`); slices.Contains(got, "public") {
			t.Fatalf("100 years: %v", got)
		}
		if got := v.strings(`SELECT * FROM public.schemas_with_expired_rows('audit_log', 'started_at', 0)`); len(got) != 0 {
			t.Fatalf("days 0: %v", got)
		}
	})
	t.Run("banks_needing_consolidation_returns_each_bank_once", func(t *testing.T) {
		many := v.bank("maint-many", "")
		mixed := v.bank("maint-mixed", "")
		buried := v.bank("maint-buried", "")
		onlyFailed := v.bank("maint-onlyfailed", "")
		empty := v.bank("maint-empty", "")
		obs := v.bank("maint-obs", "")
		for range 3 {
			v.fact(many, "experience", false, false)
		}
		v.fact(mixed, "experience", false, true)
		v.fact(mixed, "experience", true, false)
		v.fact(mixed, "world", false, false)
		bulk := func(bank string, n, ageDays int, failed bool) {
			v.exec(`
                INSERT INTO public.memory_units (id, bank_id, text, fact_type, created_at, consolidation_failed_at)
                SELECT gen_random_uuid(), $1, 'a fact', 'world', now() - make_interval(days => $2) + i * interval '1 ms',
                       CASE WHEN $3 THEN now() END
                FROM generate_series(1, $4) i`, bank, ageDays, failed, n)
		}
		bulk(buried, 1, 2, false)
		bulk(buried, 150, 1, true)
		bulk(onlyFailed, 150, 1, true)
		v.fact(obs, "observation", false, false)
		rows := needing()
		if has(rows, many) != 1 || has(rows, mixed) != 1 || has(rows, buried) != 1 || has(rows, onlyFailed) != 0 ||
			has(rows, empty) != 0 || has(rows, obs) != 0 {
			t.Fatalf("rows %v", rows)
		}
	})
	t.Run("routines_callable_from_non_public_schema", func(t *testing.T) {
		b := v.bank("maint-nonpublic", "")
		v.fact(b, "experience", false, false)
		s := "tenant_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
		t.Cleanup(func() { _, _ = v.raw.Exec(context.Background(), `DROP SCHEMA IF EXISTS "`+s+`" CASCADE`) })
		if _, err := schema.Startup(v.ctx, v.url, schema.Options{Schemas: []string{s}, Configured: s, Dim: 1536, RunMigrations: true}); err != nil {
			t.Fatal(err)
		}
		e := openEngine(t, v.url, s)
		if got := e.Names.Routine("banks_needing_consolidation"); got != `"`+s+`".banks_needing_consolidation` {
			t.Fatalf("routine name %s", got)
		}
		l := New(e)
		targets, err := l.reconcileTargets(v.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(targets, reconcileTarget{schema: "public", bankID: b}) {
			t.Fatalf("targets %v: the non-public copy still scans every schema", targets)
		}
	})
	t.Run("schemas_with_expired_operations", func(t *testing.T) {
		s := v.newSchema("mtops", "async_operations")
		table := `"` + s + `".async_operations`
		expired := func(days int) []string {
			return v.strings(`SELECT * FROM public.schemas_with_expired_operations($1)`, days)
		}
		v.op(table, "b", "retain", "pending", 10, "{}")
		v.op(table, "b", "retain", "processing", 10, "{}")
		if slices.Contains(expired(7), s) {
			t.Fatal("old non-terminal rows made the schema eligible")
		}
		v.op(table, "b", "retain", "completed", 10, "{}")
		if !slices.Contains(expired(7), s) {
			t.Fatal("an old completed row did not make the schema eligible")
		}
		if slices.Contains(expired(36500), s) {
			t.Fatal("100-year cutoff")
		}
		if got := expired(0); len(got) != 0 {
			t.Fatalf("days 0: %v", got)
		}
	})
	t.Run("banks_with_attachments_in_window", func(t *testing.T) {
		full := v.newSchema("mtatt", "attachments")
		empty := v.newSchema("mtatt", "attachments")
		insert := func(bank, doc string, ageHours int) {
			digest := strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", "")
			v.exec(`INSERT INTO "`+full+`".attachments
                (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, created_at)
                VALUES ($1, $2, $3, $4, 'image/png', 1, 'k', now() - make_interval(hours => $5))`, bank, doc, digest, digest[:12], ageHours)
		}
		insert("in-window", "d1", 48)
		insert("in-window", "d2", 72)
		insert("too-recent", "d1", 1)
		insert("too-old", "d1", 24*30)
		var found []string
		for _, r := range v.strings(`SELECT schema_name, bank_id FROM public.banks_with_attachments_in_window(now() - interval '8 days', now() - interval '1 day')`) {
			if strings.HasPrefix(r, full+"|") || strings.HasPrefix(r, empty+"|") {
				found = append(found, r)
			}
		}
		if want := []string{full + "|in-window"}; !slices.Equal(found, want) {
			t.Fatalf("found %v, want %v", found, want)
		}
	})
	t.Run("cron_discovery_predicate_can_use_the_partial_index", func(t *testing.T) {
		c, err := v.e.Pool.Acquire(v.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		var plan []string
		err = c.Transaction(v.ctx, func(ctx context.Context) error {
			if _, err := c.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
				return err
			}
			rows, err := c.Query(ctx, `EXPLAIN SELECT bank_id, id FROM public.mental_models WHERE COALESCE(trigger->>'refresh_cron', '') <> ''`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					return err
				}
				plan = append(plan, line)
			}
			return rows.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(plan, "\n"); !strings.Contains(p, "idx_mental_models_cron") {
			t.Fatal(p)
		}
	})
}

// TestRoutineBodies checks the routine source the schema installs from.
func TestRoutineBodies(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "db", "schema", "ddl", "routines.sql.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	t.Run("current_routine_bodies_keep_the_concurrent_ddl_guard", func(t *testing.T) {
		for _, s := range []string{"lock_timeout", "lock_not_available", "deadlock_detected"} {
			if !strings.Contains(body, s) {
				t.Errorf("routines lack %q", s)
			}
		}
	})
	t.Run("banks_needing_consolidation_probes_per_bank", func(t *testing.T) {
		if strings.Contains(body, "GROUP BY m.bank_id") || !strings.Contains(body, "FROM %1$I.banks b") || !strings.Contains(body, "ORDER BY m.created_at DESC") {
			t.Fatal("banks_needing_consolidation is not the per-bank probe")
		}
	})
}
