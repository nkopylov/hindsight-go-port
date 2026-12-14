//go:build integration

package refresh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

type taskFixture struct {
	ctx  context.Context
	e    *engine.Engine
	svc  *Service
	rf   *fakeReflect
	bank string
	clk  *clock.Fixed
}

func newTaskFixture(t *testing.T) *taskFixture {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	pl, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFixed(clock.Real{}.Now().UTC())
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clk)
	t.Cleanup(e.Close)
	enc, err := tokenizer.Get(cfg.Static.TokenizerEncoding)
	if err != nil {
		t.Fatal(err)
	}
	models := mentalmodels.New(e, banks.New(e), func(_ context.Context, texts []string) ([][]float64, error) {
		out := make([][]float64, len(texts))
		for i := range out {
			out[i] = []float64{0.1, 0.2, 0.3}
		}
		return out, nil
	})
	rf := &fakeReflect{}
	f := &taskFixture{ctx: ctx, e: e, rf: rf, clk: clk, bank: fmt.Sprintf("p519-%d", clock.Real{}.Now().UnixNano())}
	f.svc = &Service{Engine: e, Models: models, Deps: Deps{
		Store: &PGStore{Engine: e, Store: pgstore.New(e.Names)}, Reflect: rf,
		BankConfig: func(context.Context, string) (BankConfig, error) { return BankConfig{}, nil },
		Monotonic:  clock.Real{}, Encoding: enc,
	}}
	return f
}

func (f *taskFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(f.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *taskFixture) scalar(t *testing.T, sql string, args ...any) string {
	t.Helper()
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var s *string
	if err := c.QueryRow(f.ctx, sql, args...).Scan(&s); err != nil {
		t.Fatal(err)
	}
	if s == nil {
		return "<nil>"
	}
	return *s
}

// model creates a model with a memory in its scope and a pending refresh operation for it.
func (f *taskFixture) model(t *testing.T, id string, trigger *pyjson.OrderedMap) string {
	t.Helper()
	if _, err := f.svc.Models.Create(f.ctx, &engine.RequestContext{}, f.bank, mentalmodels.Create{ID: &id, Name: "Garden",
		SourceQuery: "What grows?", Trigger: trigger}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "INSERT INTO memory_units (id, bank_id, text, fact_type, updated_at) VALUES ($1, $2, 'pumpkins', 'world', now() - interval '1 minute')",
		ids.NewUUID().String(), f.bank)
	op := ids.NewUUID().String()
	f.exec(t, `INSERT INTO async_operations (operation_id, bank_id, operation_type, status, result_metadata, task_payload)
		VALUES ($1, $2, 'refresh_mental_model', 'pending', jsonb_build_object('mental_model_id', $3::text, 'name', 'Garden'), '{}')`,
		op, f.bank, id)
	return op
}

func payload(bank, id string, automatic bool) *pyjson.OrderedMap {
	p := pyjson.NewOrderedMap()
	p.Set("type", "refresh_mental_model")
	p.Set("bank_id", bank)
	p.Set("mental_model_id", id)
	if automatic {
		p.Set("_automatic", true)
	}
	return p
}

func TestHandleTaskWritesOutcome(t *testing.T) {
	f := newTaskFixture(t)
	op := f.model(t, "garden", nil)
	f.rf.result = &reflect.ReflectResult{Text: "## Garden\n\nPumpkins grow there."}
	got, err := f.svc.HandleTask(f.ctx, payload(f.bank, "garden", false), op)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome == nil || *got.Outcome != "content_written" || got.Name == nil || *got.Name != "Garden" {
		t.Fatalf("refreshed = %+v", got)
	}
	data, _ := pyjson.Dumps(got.EventData(), pyjson.Options{})
	if data != `{"mental_model_id": "garden", "name": "Garden", "outcome": "content_written"}` {
		t.Fatalf("event data %s", data)
	}
	md := f.scalar(t, "SELECT result_metadata::text FROM async_operations WHERE operation_id = $1", op)
	for _, want := range []string{`"outcome": "content_written"`, `"failure_reason": null`, `"populated_content": true`, `"name": "Garden"`} {
		if !strings.Contains(md, want) {
			t.Errorf("result_metadata %s lacks %s", md, want)
		}
	}
	if c := f.scalar(t, "SELECT content FROM mental_models WHERE bank_id = $1 AND id = 'garden'", f.bank); !strings.Contains(c, "Pumpkins grow there.") {
		t.Fatalf("content %q", c)
	}
	if v := f.scalar(t, "SELECT (last_refreshed_at IS NOT NULL AND last_full_refreshed_at IS NOT NULL AND last_memory_seen_at IS NOT NULL)::text FROM mental_models WHERE bank_id = $1 AND id = 'garden'", f.bank); v != "true" {
		t.Fatalf("refresh stamps not set: %s", v)
	}
}

func TestHandleTaskNotFound(t *testing.T) {
	f := newTaskFixture(t)
	_, err := f.svc.HandleTask(f.ctx, payload(f.bank, "missing", false), "")
	if pyerrors.FormatTaskError(err) != "ValueError: Mental model missing not found in bank "+f.bank {
		t.Fatalf("err %v", pyerrors.FormatTaskError(err))
	}
	_, err = f.svc.HandleTask(f.ctx, payload("", "x", false), "")
	if pyerrors.FormatTaskError(err) != "ValueError: bank_id and mental_model_id are required for refresh_mental_model task" {
		t.Fatalf("err %v", pyerrors.FormatTaskError(err))
	}
}

func TestHandleTaskDefersWithinMinInterval(t *testing.T) {
	f := newTaskFixture(t)
	trig := pyjson.NewOrderedMap()
	trig.Set("min_refresh_interval_seconds", int64(3600))
	op := f.model(t, "hot", trig)
	f.exec(t, "UPDATE mental_models SET last_refreshed_at = $3 WHERE bank_id = $1 AND id = $2", f.bank, "hot", f.clk.Now().Add(-10*time.Minute))
	_, err := f.svc.HandleTask(f.ctx, payload(f.bank, "hot", true), op)
	var d *tasks.DeferOperation
	if !errors.As(err, &d) {
		t.Fatalf("err %v, want a deferral", err)
	}
	if want := f.clk.Now().Add(50 * time.Minute); d.At.Sub(want).Abs() > time.Millisecond {
		t.Fatalf("due %s, want %s", d.At, want)
	}
	if !strings.HasPrefix(d.Reason, "min_refresh_interval_seconds=3600 for mental model hot: last refreshed at ") {
		t.Fatalf("reason %q", d.Reason)
	}
	if len(f.rf.reqs) != 0 {
		t.Fatal("a deferred refresh ran reflect")
	}
	f.rf.result = &reflect.ReflectResult{Text: "## Hot\n\nNew."}
	if _, err := f.svc.HandleTask(f.ctx, payload(f.bank, "hot", false), op); err != nil {
		t.Fatalf("an explicit refresh is not rate limited: %v", err)
	}
}

func TestHandleTaskDefersPastDurationRange(t *testing.T) {
	f := newTaskFixture(t)
	for _, tc := range []struct {
		id       string
		interval int64
		want     string
	}{
		{"far", 10_000_000_000, ""},
		{"never", 300_000_000_000, "OverflowError: date value out of range"},
	} {
		trig := pyjson.NewOrderedMap()
		trig.Set("min_refresh_interval_seconds", tc.interval)
		op := f.model(t, tc.id, trig)
		last := f.clk.Now().Add(-time.Minute).UTC()
		f.exec(t, "UPDATE mental_models SET last_refreshed_at = $3 WHERE bank_id = $1 AND id = $2", f.bank, tc.id, last)
		_, err := f.svc.HandleTask(f.ctx, payload(f.bank, tc.id, true), op)
		if tc.want != "" {
			if got := pyerrors.FormatTaskError(err); got != tc.want {
				t.Fatalf("%s: err %q, want %q", tc.id, got, tc.want)
			}
			continue
		}
		var d *tasks.DeferOperation
		if !errors.As(err, &d) {
			t.Fatalf("%s: err %v, want a deferral", tc.id, err)
		}
		if want := time.Unix(last.Unix()+tc.interval, int64(last.Nanosecond())); !d.At.Truncate(time.Microsecond).Equal(want.Truncate(time.Microsecond)) {
			t.Fatalf("%s: due %s, want %s", tc.id, d.At, want)
		}
	}
	if len(f.rf.reqs) != 0 {
		t.Fatal("a deferred refresh ran reflect")
	}
}

func TestHandleTaskRecordsFailures(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, reason, msgPrefix string
		reflectErr                       error
		text                             string
		paused                           bool
	}{
		{name: "no-answer", reflectErr: &reflect.NoAnswerError{Msg: "nothing"}, outcome: "refresh_failed_error", reason: "no_answer",
			msgPrefix: "Refresh failed for mental_model_id=m: ReflectNoAnswerError: nothing Previous content preserved", paused: true},
		{name: "empty", text: "   ", outcome: "refresh_failed_empty_candidate", reason: "empty_candidate",
			msgPrefix: "Refresh failed for mental_model_id=m: the refresh produced empty content", paused: true},
		{name: "unexpected", reflectErr: &pyerrors.Error{Class: "ProviderContentPolicyError", Msg: "refused"}, outcome: "refresh_failed_error",
			reason: "unexpected_error", msgPrefix: "refused", paused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTaskFixture(t)
			op := f.model(t, "m", nil)
			f.rf.err = tc.reflectErr
			f.rf.result = &reflect.ReflectResult{Text: tc.text}
			_, err := f.svc.HandleTask(f.ctx, payload(f.bank, "m", false), op)
			if err == nil || !strings.HasPrefix(pyerrors.Str(err), tc.msgPrefix) {
				t.Fatalf("err %v, want prefix %q", err, tc.msgPrefix)
			}
			md := f.scalar(t, "SELECT result_metadata::text FROM async_operations WHERE operation_id = $1", op)
			want := fmt.Sprintf(`"outcome": "%s", "failure_reason": "%s"`, tc.outcome, tc.reason)
			if !strings.Contains(strings.ReplaceAll(md, `"name": "Garden", `, ""), want) {
				t.Fatalf("result_metadata %s, want %s", md, want)
			}
			hist := f.scalar(t, "SELECT content::text FROM mental_model_history WHERE bank_id = $1 AND mental_model_id = 'm' ORDER BY id DESC LIMIT 1", f.bank)
			if !strings.Contains(hist, `"kind": "refresh_failed"`) || !strings.Contains(hist, `"failure_reason": "`+tc.reason+`"`) {
				t.Fatalf("history %s", hist)
			}
			paused := f.scalar(t, "SELECT (last_refresh_failed_at IS NOT NULL)::text FROM mental_models WHERE bank_id = $1 AND id = 'm'", f.bank)
			if paused != fmt.Sprint(tc.paused) {
				t.Fatalf("paused %s, want %v", paused, tc.paused)
			}
		})
	}
}
