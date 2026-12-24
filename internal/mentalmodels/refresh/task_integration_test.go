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
	"github.com/nkopylov/hindsight-go-port/internal/doc"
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
	}{
		{name: "no-answer", reflectErr: &reflect.NoAnswerError{Msg: "nothing"}, outcome: "refresh_failed_error", reason: "no_answer",
			msgPrefix: "Refresh failed for mental_model_id=m: ReflectNoAnswerError: nothing Previous content preserved"},
		{name: "empty", text: "   ", outcome: "refresh_failed_empty_candidate", reason: "empty_candidate",
			msgPrefix: "Refresh failed for mental_model_id=m: the refresh produced empty content"},
		{name: "unexpected", reflectErr: &pyerrors.Error{Class: "ProviderContentPolicyError", Msg: "refused"}, outcome: "refresh_failed_error",
			reason: "unexpected_error", msgPrefix: "refused"},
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
			// An attempt does not pause: the worker does, once no retry is left (8fcc7d992).
			if paused := f.scalar(t, "SELECT (last_refresh_failed_at IS NOT NULL)::text FROM mental_models WHERE bank_id = $1 AND id = 'm'", f.bank); paused != "false" {
				t.Fatalf("paused %s", paused)
			}
		})
	}
}

const original = "# Team\n\nAlice leads platform.\n"

func (f *taskFixture) page(t *testing.T, id, content string, trigger *pyjson.OrderedMap) {
	t.Helper()
	if _, err := f.svc.Models.Create(f.ctx, &engine.RequestContext{}, f.bank, mentalmodels.Create{ID: &id, Name: "Team",
		SourceQuery: "team?", Content: content, Trigger: trigger}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "INSERT INTO memory_units (id, bank_id, text, fact_type, updated_at) VALUES ($1, $2, 'Bob joined', 'world', now() - interval '1 minute')",
		ids.NewUUID().String(), f.bank)
}

func (f *taskFixture) row(t *testing.T, id string) *mentalmodels.Row {
	t.Helper()
	got, err := f.svc.Models.Get(f.ctx, &engine.RequestContext{}, f.bank, id, mentalmodels.DetailFull)
	if err != nil || got == nil {
		t.Fatal(got, err)
	}
	return got.Row
}

// c2aac0584: a clear or edit made while the refresh's LLM call runs survives it; the refresh
// writes nothing and defers, for a real answer and for an empty one alike.
func TestChangeDuringRefreshSurvives(t *testing.T) {
	for _, change := range []string{"clear", "edit"} {
		for _, answer := range []string{"# Team\n\nAlice leads platform. Bob joined.", ""} {
			t.Run(fmt.Sprintf("%s/%q", change, answer), func(t *testing.T) {
				f := newTaskFixture(t)
				f.page(t, "team", original, trigger("mode", "full"))
				edited := "# Team\n\nWritten by hand.\n"
				rc := &engine.RequestContext{}
				f.rf.during = func() {
					var err error
					if change == "clear" {
						_, err = f.svc.Models.Clear(f.ctx, rc, f.bank, "team")
					} else {
						_, err = f.svc.Models.Update(f.ctx, rc, f.bank, "team", mentalmodels.Update{Content: &edited})
					}
					if err != nil {
						t.Error(err)
					}
				}
				f.rf.result = &reflect.ReflectResult{Text: answer}
				before := f.row(t, "team")
				_, err := f.svc.Refresh(f.ctx, rc, f.bank, "team", "")
				var d *tasks.DeferOperation
				if !errors.As(err, &d) {
					t.Fatalf("err %v, want a deferral", err)
				}
				after := f.row(t, "team")
				content := ""
				if after.Content != nil {
					content = *after.Content
				}
				switch change {
				case "clear":
					if content != "" || after.StructuredContent != nil {
						t.Fatalf("content %q structured %v", content, after.StructuredContent)
					}
				default:
					if content != edited {
						t.Fatalf("content %q", content)
					}
				}
				if fmt.Sprint(after.LastMemorySeenAt) != fmt.Sprint(before.LastMemorySeenAt) || after.LastRefreshFailedAt != nil {
					t.Fatalf("watermark %v -> %v, failed at %v", before.LastMemorySeenAt, after.LastMemorySeenAt, after.LastRefreshFailedAt)
				}
				if after.ReflectResponse != nil && strings.Contains(*after.ReflectResponse, "refresh_skipped") {
					t.Fatalf("reflect_response %s", *after.ReflectResponse)
				}
				if n := f.scalar(t, "SELECT COUNT(*)::text FROM mental_model_history WHERE bank_id = $1 AND content->>'kind' = 'refresh_failed'", f.bank); n != "0" {
					t.Fatalf("%s failure rows", n)
				}
			})
		}
	}
}

func TestUnchangedPageStillRefreshes(t *testing.T) {
	f := newTaskFixture(t)
	f.page(t, "team", original, trigger("mode", "full"))
	f.rf.result = &reflect.ReflectResult{Text: "# Team\n\nBob joined."}
	row, err := f.svc.Refresh(f.ctx, &engine.RequestContext{}, f.bank, "team", "")
	if err != nil || row == nil || row.Content == nil || !strings.Contains(*row.Content, "Bob joined.") {
		t.Fatal(row, err)
	}
}

// 2701666b0: a page with a response_schema whose whole source was deleted is emptied, and its
// structured output goes with it, instead of failing on every retry.
func TestEmptiedPageWithAResponseSchemaRefreshes(t *testing.T) {
	f := newTaskFixture(t)
	gone := ids.NewUUID().String()
	schema := pyjson.NewOrderedMap()
	schema.Set("type", "object")
	f.page(t, "conv", "## Conventions\n\nAutocommit is disabled. ["+gone+"]\n", trigger("mode", "delta", "refresh_after_consolidation", true,
		"response_schema", schema))
	f.exec(t, "DELETE FROM memory_units WHERE bank_id = $1", f.bank)
	f.exec(t, `UPDATE mental_models SET last_refreshed_source_query = source_query, last_memory_seen_at = now(),
		reflect_response = jsonb_build_object('based_on', jsonb_build_object('world', jsonb_build_array(
			jsonb_build_object('id', $3::text, 'text', 'Autocommit is disabled.', 'type', 'world', 'context', null))),
			'structured_output', jsonb_build_object('rules', jsonb_build_array('Autocommit is disabled.')))
		WHERE bank_id = $1 AND id = $2`, f.bank, "conv", gone)
	called := false
	f.svc.StructuredOutput = func(context.Context, string, *pyjson.OrderedMap, string, *int) (reflect.StructuredOutput, error) {
		called = true
		return reflect.StructuredOutput{}, nil
	}
	row, err := f.svc.Refresh(f.ctx, &engine.RequestContext{}, f.bank, "conv", "")
	if err != nil || row == nil {
		t.Fatal(row, err)
	}
	if called || row.Content == nil || strings.TrimSpace(*row.Content) != "" {
		t.Fatalf("called %v content %v", called, row.Content)
	}
	rr := *f.row(t, "conv").ReflectResponse
	if strings.Contains(rr, "structured_output") || strings.Contains(rr, "refresh_skipped") {
		t.Fatalf("reflect_response %s", rr)
	}
}

// 9da82330b: a blank delta reply is asked for once more; blank again, the refresh fails with the
// document and the watermark untouched.
func TestBlankDeltaReplyPreservesDocumentAndWatermark(t *testing.T) {
	for _, blank := range []any{nil, "", "   "} {
		t.Run(fmt.Sprintf("%q", blank), func(t *testing.T) {
			f := newTaskFixture(t)
			f.page(t, "team", "# Team\n\nExisting.\n", trigger("mode", "delta"))
			op := &fakeLLM{replies: map[string][]any{deltaScope: {noOps}}}
			f.svc.Deps.OpLLM = func(context.Context) (doc.Caller, error) { return op, nil }
			f.rf.result = &reflect.ReflectResult{Text: "# Team\n\nNarrow candidate.\n"}
			seeded, err := f.svc.Refresh(f.ctx, &engine.RequestContext{}, f.bank, "team", "")
			if err != nil {
				t.Fatal(err)
			}
			f.exec(t, "INSERT INTO memory_units (id, bank_id, text, fact_type, updated_at) VALUES ($1, $2, 'some new fact', 'observation', now())",
				ids.NewUUID().String(), f.bank)
			f.rf.result = reflected("# Team\n\nNarrow candidate.\n", u3)
			op.replies[deltaScope] = []any{blank}
			op.reqs = nil
			_, err = f.svc.Refresh(f.ctx, &engine.RequestContext{}, f.bank, "team", "")
			var refusal *tasks.MentalModelRefreshError
			if !errors.As(err, &refusal) {
				t.Fatalf("err %v", err)
			}
			if len(op.reqs) != 2 {
				t.Fatalf("%d delta calls, want 2", len(op.reqs))
			}
			after := f.row(t, "team")
			if *after.Content != *seeded.Content || fmt.Sprint(after.LastMemorySeenAt) != fmt.Sprint(seeded.LastMemorySeenAt) {
				t.Fatalf("content %q watermark %v -> %v", *after.Content, seeded.LastMemorySeenAt, after.LastMemorySeenAt)
			}
			rr := *after.ReflectResponse
			if !strings.Contains(rr, `"refresh_skipped": "delta_ops_failed"`) || !strings.Contains(rr, `"delta_applied": false`) {
				t.Fatalf("reflect_response %s", rr)
			}
		})
	}
}

// 063e396f1: on the real server the floor is at most the oldest open writer's start.
func TestOpenWritesFloorSeesAnOpenWrite(t *testing.T) {
	f := newTaskFixture(t)
	writer, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	tx, err := writer.Raw().Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	var started time.Time
	if _, err := tx.Exec(f.ctx, "SELECT txid_current()"); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(f.ctx, "SELECT now()").Scan(&started); err != nil {
		t.Fatal(err)
	}
	floor := f.svc.Deps.Store.OpenWritesFloor(f.ctx)
	if floor == nil || floor.After(started) {
		t.Fatalf("floor %v, writer started %v", floor, started)
	}
}

// 063e396f1: writer A starts first and commits after the refresh read; writer B started later
// and committed first. The watermark stays below A, so the next delta reads it.
func TestDeltaRefreshKeepsAWriteThatCommitsOutOfOrder(t *testing.T) {
	f := newTaskFixture(t)
	f.page(t, "prefs", "# Preferences\n\nThe user prefers concise answers.\n", trigger("mode", "delta"))
	f.exec(t, "DELETE FROM memory_units WHERE bank_id = $1", f.bank)
	f.exec(t, "UPDATE mental_models SET last_refreshed_at = NOW() - INTERVAL '1 day', last_refreshed_source_query = source_query WHERE bank_id = $1 AND id = 'prefs'", f.bank)
	writerA, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writerA.Release()
	txA, err := writerA.Raw().Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = txA.Rollback(f.ctx)
		}
	}()
	factA := ids.NewUUID().String()
	if _, err := txA.Exec(f.ctx, "INSERT INTO memory_units (id, bank_id, text, fact_type, tags, created_at, updated_at) "+
		"VALUES ($1, $2, 'The user now prefers detailed answers.', 'world', ARRAY[]::varchar[], NOW(), NOW())", factA, f.bank); err != nil {
		t.Fatal(err)
	}
	var bAt time.Time
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = c.QueryRow(f.ctx, "INSERT INTO memory_units (id, bank_id, text, fact_type, tags, created_at, updated_at) "+
		"VALUES ($1, $2, 'The user is on the platform team.', 'world', ARRAY[]::varchar[], NOW(), NOW()) RETURNING updated_at",
		ids.NewUUID().String(), f.bank).Scan(&bAt)
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	f.rf.result = &reflect.ReflectResult{Text: "No relevant preference changes."}
	f.rf.during = func() {
		if err := txA.Commit(f.ctx); err != nil {
			t.Error(err)
		}
		committed = true
	}
	f.svc.Deps.OpLLM = func(context.Context) (doc.Caller, error) { return &fakeLLM{}, nil }
	if _, err := f.svc.Refresh(f.ctx, &engine.RequestContext{}, f.bank, "prefs", ""); err != nil {
		t.Fatal(err)
	}
	if !committed || len(f.rf.reqs) != 1 {
		t.Fatal(committed, len(f.rf.reqs))
	}
	var aAt time.Time
	c2, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Release()
	if err := c2.QueryRow(f.ctx, "SELECT updated_at FROM memory_units WHERE id = $1", factA).Scan(&aAt); err != nil {
		t.Fatal(err)
	}
	seen := f.row(t, "prefs").LastMemorySeenAt
	if !aAt.Before(bAt) || seen == nil || !seen.Before(aAt) {
		t.Fatalf("A %v, B %v, watermark %v", aAt, bAt, seen)
	}
	stale, err := f.svc.Models.ComputeIsStale(f.ctx, c2.Conn, f.bank, f.row(t, "prefs"))
	if err != nil || !stale {
		t.Fatal(stale, err)
	}
}

// The gate's read: the watermark's scope and window, oldest first, capped.
func TestStoreListsNewMemoriesInThePageScope(t *testing.T) {
	f := newTaskFixture(t)
	now := clock.Real{}.Now().UTC().Truncate(time.Second)
	since := now.Add(-time.Hour)
	for _, m := range []struct {
		text, factType, tag string
		minutes             int
	}{
		{"before the window", "world", "a", 120}, {"on the lower bound", "world", "a", 60}, {"oldest in window", "world", "a", 50},
		{"newer in window", "experience", "a", 40}, {"wrong tag", "world", "b", 30}, {"observation", "observation", "a", 20},
		{"newest in window", "world", "a", 10},
	} {
		f.exec(t, "INSERT INTO memory_units (id, bank_id, text, fact_type, tags, created_at, updated_at) VALUES ($1, $2, $3, $4, ARRAY[$5]::varchar[], $6, $6)",
			ids.NewUUID().String(), f.bank, m.text, m.factType, m.tag, now.Add(-time.Duration(m.minutes)*time.Minute))
	}
	for limit, want := range map[int]string{10: "oldest in window, newer in window, newest in window", 2: "oldest in window, newer in window"} {
		found, err := f.svc.Deps.Store.MemoriesUpdatedBetween(f.ctx, f.bank, NewestQuery{Until: now, Since: &since,
			FactTypes: []string{"world", "experience"}, Tags: []string{"a"}, TagsMatch: "any_strict"}, limit)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range found {
			got = append(got, m.Text)
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("limit %d: %v", limit, got)
		}
	}
}
