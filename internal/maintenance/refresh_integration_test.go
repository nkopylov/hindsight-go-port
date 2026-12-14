//go:build integration

package maintenance

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
)

// insertCronModel inserts a pinned model; the offsets are intervals before now(), "" for NULL.
func (v *env) insertCronModel(bankID string, refreshCron *string, lastRefreshed string, fullCron *string, lastFull string) string {
	v.t.Helper()
	id := "mm-" + uuid.NewString()
	trigger := map[string]any{"refresh_after_consolidation": false}
	if refreshCron != nil {
		trigger["refresh_cron"] = *refreshCron
	}
	if fullCron != nil {
		trigger["full_refresh_cron"] = *fullCron
	}
	raw, _ := json.Marshal(trigger)
	full := "NULL"
	if lastFull != "" {
		full = fmt.Sprintf("now() - INTERVAL '%s'", lastFull)
	}
	v.exec(fmt.Sprintf(`INSERT INTO public.mental_models
          (id, bank_id, subtype, name, source_query, content, tags, trigger, last_refreshed_at, last_full_refreshed_at)
        VALUES ($1, $2, 'pinned', 'sched model', 'what changed', 'body', $3, $4::jsonb, now() - INTERVAL '%s', %s)`, lastRefreshed, full),
		id, bankID, []string{}, string(raw))
	return id
}

func (v *env) newFact(bankID string) {
	v.t.Helper()
	v.exec(`INSERT INTO public.memory_units (id, bank_id, text, fact_type, tags, created_at, updated_at)
            VALUES ($1, $2, 'a fresh fact', 'experience', $3, now(), now())`, uuid.New(), bankID, []string{})
}

func (v *env) refreshOps(bankID string) int {
	return v.count(`SELECT count(*) FROM public.async_operations WHERE bank_id = $1 AND operation_type = 'refresh_mental_model'`, bankID)
}

func (v *env) payload(opID string) map[string]any {
	v.t.Helper()
	var raw string
	if err := v.raw.QueryRow(v.ctx, `SELECT task_payload::text FROM public.async_operations WHERE operation_id = $1`, opID).Scan(&raw); err != nil {
		v.t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		v.t.Fatal(err)
	}
	return p
}

type refreshRecorder struct {
	mu    sync.Mutex
	ids   []string
	opts  map[string]submit.RefreshOptions
	after func()
}

func (r *refreshRecorder) submit(_ context.Context, _, id string, o submit.RefreshOptions) (*submit.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	if r.opts == nil {
		r.opts = map[string]submit.RefreshOptions{}
	}
	r.opts[id] = o
	if r.after != nil {
		r.after()
	}
	return &submit.Result{OperationID: uuid.NewString()}, nil
}

func (r *refreshRecorder) count(id string) int {
	n := 0
	for _, x := range r.ids {
		if x == id {
			n++
		}
	}
	return n
}

func (v *env) recordingLoop() (*Loop, *refreshRecorder) {
	l := v.loop()
	rec := &refreshRecorder{}
	l.submitRefresh = rec.submit
	return l, rec
}

func (v *env) runRefresh(l *Loop) {
	v.t.Helper()
	if err := l.runScheduledRefresh(v.ctx); err != nil {
		v.t.Fatal(err)
	}
}

func cronStr(s string) *string { return &s }

// TestScheduledRefresh ports the scheduler half of test_mental_model_scheduled_refresh.py.
func TestScheduledRefresh(t *testing.T) {
	v := newEnv(t)
	every5 := cronStr("*/5 * * * *")
	internal := &engine.RequestContext{Internal: true}

	t.Run("routine_returns_cron_models_excludes_plain_and_in_flight", func(t *testing.T) {
		b := v.bank("mmcron", "")
		cronMM := v.insertCronModel(b, every5, "1 day", nil, "")
		plainMM := v.insertCronModel(b, nil, "1 day", nil, "")
		inFlight := v.insertCronModel(b, every5, "1 day", nil, "")
		v.exec(`INSERT INTO public.async_operations (operation_id, bank_id, operation_type, status, task_payload)
                VALUES ($1, $2, 'refresh_mental_model', 'processing', $3::jsonb)`, uuid.New(), b, fmt.Sprintf(`{"mental_model_id": %q}`, inFlight))
		got := v.strings(`SELECT mental_model_id FROM public.mental_models_with_cron() WHERE bank_id = $1`, b)
		if !slices.Contains(got, cronMM) || slices.Contains(got, plainMM) || slices.Contains(got, inFlight) {
			t.Fatalf("routine returned %v", got)
		}
	})
	t.Run("due_and_stale_model_is_refreshed_and_marked_automatic", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		v.newFact(b)
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 1 || !rec.opts[mm].Automatic || !rec.opts[mm].SkipIfInFlight || rec.opts[mm].Mode != "" {
			t.Fatalf("submits %v, options %+v", rec.ids, rec.opts[mm])
		}
	})
	t.Run("due_but_not_stale_model_is_skipped", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 0 {
			t.Fatal("a model with nothing new in scope was submitted")
		}
	})
	t.Run("not_due_model_is_skipped_even_when_stale", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, cronStr("0 0 1 1 *"), "5 seconds", nil, "")
		v.newFact(b)
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 0 {
			t.Fatal("a model whose cron did not fire was submitted")
		}
	})
	t.Run("concurrent_scheduled_submits_queue_one_refresh", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		var wg sync.WaitGroup
		res := make([]*submit.Result, 2)
		errs := make([]error, 2)
		for i := range 2 {
			wg.Go(func() {
				res[i], errs[i] = submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{SkipIfInFlight: true})
			})
		}
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatal(errs)
		}
		if n := v.refreshOps(b); n != 1 {
			t.Fatalf("%d refresh operations", n)
		}
		deduped, kept := res[1], res[0]
		if !deduped.Deduplicated {
			deduped, kept = res[0], res[1]
		}
		if !deduped.Deduplicated || deduped.OperationID != kept.OperationID {
			t.Fatalf("results %+v %+v", res[0], res[1])
		}
	})
	t.Run("user_triggered_refresh_still_queues_while_one_is_processing", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		scheduled, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{SkipIfInFlight: true})
		if err != nil {
			t.Fatal(err)
		}
		v.exec(`UPDATE public.async_operations SET status = 'processing' WHERE operation_id = $1`, scheduled.OperationID)
		manual, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if manual.OperationID == scheduled.OperationID || v.refreshOps(b) != 2 {
			t.Fatalf("manual %+v scheduled %+v, %d ops", manual, scheduled, v.refreshOps(b))
		}
	})
	t.Run("failed_model_is_not_requeued_until_a_refresh_succeeds", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		v.exec(`UPDATE public.mental_models SET last_refresh_failed_at = now() WHERE bank_id = $1 AND id = $2`, b, mm)
		v.newFact(b)
		l := v.loop()
		v.runRefresh(l)
		v.runRefresh(l)
		if n := v.refreshOps(b); n != 0 {
			t.Fatalf("%d refresh operations for a paused model", n)
		}
		if _, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		if n := v.refreshOps(b); n != 1 {
			t.Fatalf("%d refresh operations after an explicit refresh", n)
		}
	})
	t.Run("scheduled_submit_queues_an_automatic_refresh", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 day", nil, "")
		v.newFact(b)
		v.runRefresh(v.loop())
		ops := v.strings(`SELECT operation_id::text FROM public.async_operations WHERE bank_id = $1 AND operation_type = 'refresh_mental_model' AND status = 'pending'`, b)
		if len(ops) != 1 {
			t.Fatalf("pending refreshes %v", ops)
		}
		if p := v.payload(ops[0]); p["mental_model_id"] != mm || p["_automatic"] != true || p["_mode"] != nil {
			t.Fatalf("payload %v", p)
		}
		v.runRefresh(v.loop())
		if n := v.refreshOps(b); n != 1 {
			t.Fatalf("%d refresh operations after a second pass", n)
		}
	})
	t.Run("routine_returns_models_with_only_a_full_refresh_cron", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, nil, "1 hour", cronStr("0 3 * * 0"), "3 days")
		got := v.strings(`SELECT mental_model_id, refresh_cron IS NULL, full_refresh_cron, last_full_refreshed_at IS NOT NULL
                          FROM public.mental_models_with_cron() WHERE bank_id = $1`, b)
		if want := []string{mm + "|true|0 3 * * 0|true"}; !slices.Equal(got, want) {
			t.Fatalf("routine returned %v, want %v", got, want)
		}
	})
	t.Run("due_full_refresh_is_submitted_in_full_mode_even_when_not_stale", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, nil, "1 hour", every5, "1 day")
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 1 || rec.opts[mm].Mode != "full" || !rec.opts[mm].Automatic {
			t.Fatalf("submits %v, options %+v", rec.ids, rec.opts[mm])
		}
	})
	t.Run("full_refresh_is_skipped_when_nothing_refreshed_since_the_last_one", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, nil, "1 day", every5, "1 day")
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 0 {
			t.Fatal("a full refresh with no refresh since the last one was submitted")
		}
	})
	t.Run("full_refresh_comes_due_against_its_own_clock", func(t *testing.T) {
		b := v.bank("mmcron", "")
		due := v.insertCronModel(b, nil, "5 seconds", every5, "1 day")
		quiet := v.insertCronModel(b, nil, "1 second", cronStr("0 0 1 1 *"), "5 seconds")
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(due) != 1 || rec.count(quiet) != 0 {
			t.Fatalf("submits %v", rec.ids)
		}
	})
	t.Run("when_both_schedules_are_due_the_full_refresh_wins", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, every5, "1 hour", every5, "1 day")
		v.newFact(b)
		l, rec := v.recordingLoop()
		v.runRefresh(l)
		if rec.count(mm) != 1 || rec.opts[mm].Mode != "full" {
			t.Fatalf("submits %v, options %+v", rec.ids, rec.opts[mm])
		}
	})
	t.Run("a_full_refresh_folded_into_a_queued_one_upgrades_it", func(t *testing.T) {
		b := v.bank("mmcron", "")
		mm := v.insertCronModel(b, nil, "1 day", nil, "")
		plain, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := v.payload(plain.OperationID)["_mode"]; ok {
			t.Fatal("a plain refresh carries _mode")
		}
		full, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{Mode: "full"})
		if err != nil {
			t.Fatal(err)
		}
		if !full.Deduplicated || full.OperationID != plain.OperationID || v.payload(plain.OperationID)["_mode"] != "full" {
			t.Fatalf("full %+v, payload %v", full, v.payload(plain.OperationID))
		}
		if _, err := submit.RefreshMentalModel(v.ctx, v.e, internal, b, mm, submit.RefreshOptions{}); err != nil {
			t.Fatal(err)
		}
		if v.payload(plain.OperationID)["_mode"] != "full" || v.refreshOps(b) != 1 {
			t.Fatalf("payload %v, %d ops", v.payload(plain.OperationID), v.refreshOps(b))
		}
	})
	t.Run("a_stop_ends_the_pass_between_models", func(t *testing.T) {
		b := v.bank("mmcron", "")
		for range 3 {
			v.insertCronModel(b, every5, "1 day", nil, "")
		}
		v.newFact(b)
		l, rec := v.recordingLoop()
		rec.after = l.signalStop
		v.runRefresh(l)
		if len(rec.ids) != 1 {
			t.Fatalf("submits after the stop: %v", rec.ids)
		}
	})
	t.Run("a_cron_shared_by_many_models_is_parsed_once", func(t *testing.T) {
		cron := "*/7 * * * *"
		b := v.bank("mmcron", "")
		var ids []string
		for range 3 {
			ids = append(ids, v.insertCronModel(b, &cron, "1 day", nil, ""))
		}
		v.newFact(b)
		l, rec := v.recordingLoop()
		var parsed []string
		l.getPrev = func(expr string, base time.Time) (time.Time, error) {
			parsed = append(parsed, expr)
			return GetPrev(expr, base)
		}
		v.runRefresh(l)
		for _, id := range ids {
			if rec.count(id) != 1 {
				t.Fatalf("submits %v", rec.ids)
			}
		}
		n := 0
		for _, p := range parsed {
			if p == cron {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%q parsed %d times", cron, n)
		}
	})
}
