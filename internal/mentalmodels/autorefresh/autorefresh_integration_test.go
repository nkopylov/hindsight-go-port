//go:build integration

package autorefresh

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
)

type fixture struct {
	ctx  context.Context
	e    *engine.Engine
	bank string
}

func newFixture(t *testing.T) *fixture {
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
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)
	f := &fixture{ctx: ctx, e: e, bank: fmt.Sprintf("p519b-%s", ids.NewUUID().String()[:8])}
	c, err := pl.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := banks.New(e).EnsureBankExists(ctx, &engine.RequestContext{}, f.bank, c.Conn); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(f.ctx, sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

// model seeds a model refreshed an hour ago; tags nil leaves the column NULL.
func (f *fixture) model(t *testing.T, id string, tags []string, trigger string) {
	t.Helper()
	f.exec(t, `INSERT INTO mental_models (id, bank_id, name, source_query, content, tags, trigger, last_refreshed_at, last_memory_seen_at, created_at)
		VALUES ($1::text, $2, $1::text, 'q', 'c', $3, $4::jsonb, now() - interval '1 hour', now() - interval '1 hour', now())`, id, f.bank, tags, trigger)
}

func (f *fixture) memory(t *testing.T, tags []string) {
	t.Helper()
	f.exec(t, `INSERT INTO memory_units (id, bank_id, text, fact_type, tags, updated_at) VALUES ($1, $2, 'fact', 'world', COALESCE($3::varchar[], '{}'), now())`,
		ids.NewUUID().String(), f.bank, tags)
}

// queued are the models with a pending refresh, in submit order.
func (f *fixture) queued(t *testing.T) []string {
	t.Helper()
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(f.ctx, `SELECT task_payload->>'mental_model_id' FROM async_operations
		WHERE bank_id = $1 AND operation_type = 'refresh_mental_model' AND status = 'pending' ORDER BY created_at, operation_id`, f.bank)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s *string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		if s != nil {
			out = append(out, *s)
		}
	}
	return out
}

const on = `{"refresh_after_consolidation": true}`

func seed(t *testing.T, f *fixture) {
	f.model(t, "tagged-a", []string{"team:a"}, on)
	f.model(t, "tagged-b", []string{"team:b"}, on)
	f.model(t, "untagged", nil, on)
	f.model(t, "empty-tags", []string{}, on)
	f.model(t, "groups", []string{"team:z"}, `{"refresh_after_consolidation": true, "tag_groups": [{"tags": ["team:a"], "match": "any_strict"}]}`)
	f.model(t, "off", nil, `{"refresh_after_consolidation": false}`)
	f.model(t, "no-trigger", nil, `{}`)
	f.model(t, "tagged-any", []string{"team:a"}, `{"refresh_after_consolidation": true, "tags_match": "any"}`)
}

func sorted(xs []string) []string { return slices.Sorted(slices.Values(xs)) }

func TestRun(t *testing.T) {
	rc := &engine.RequestContext{Internal: true}
	t.Run("UntaggedConsolidation", func(t *testing.T) {
		f := newFixture(t)
		seed(t, f)
		f.memory(t, nil)
		n, err := New(f.e).Run(f.ctx, rc, f.bank, nil)
		if err != nil {
			t.Fatal(err)
		}
		// groups is a candidate through tag_groups, but its group needs team:a, so it is not stale.
		want := []string{"empty-tags", "untagged"}
		if got := sorted(f.queued(t)); !slices.Equal(got, want) || n != 2 {
			t.Fatalf("queued %v (n=%d), want %v", got, n, want)
		}
	})
	t.Run("TaggedConsolidation", func(t *testing.T) {
		f := newFixture(t)
		seed(t, f)
		f.memory(t, []string{"team:a"})
		n, err := New(f.e).Run(f.ctx, rc, f.bank, []string{"team:a"})
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"empty-tags", "groups", "tagged-a", "tagged-any", "untagged"}
		if got := sorted(f.queued(t)); !slices.Equal(got, want) || n != 5 {
			t.Fatalf("queued %v (n=%d), want %v", got, n, want)
		}
	})
	t.Run("FreshModelsAreSkipped", func(t *testing.T) {
		f := newFixture(t)
		seed(t, f)
		n, err := New(f.e).Run(f.ctx, rc, f.bank, []string{"team:a"})
		if err != nil {
			t.Fatal(err)
		}
		if got := f.queued(t); len(got) != 0 || n != 0 {
			t.Fatalf("queued %v (n=%d), want none", got, n)
		}
	})
	t.Run("WithoutMemorySeenStampLastRefreshIsTheWatermark", func(t *testing.T) {
		f := newFixture(t)
		f.exec(t, `INSERT INTO mental_models (id, bank_id, name, source_query, content, trigger, last_refreshed_at, created_at)
			VALUES ('new', $1, 'new', 'q', 'c', $2::jsonb, now() - interval '1 hour', now())`, f.bank, on)
		f.exec(t, `INSERT INTO mental_models (id, bank_id, name, source_query, content, trigger, last_refreshed_at, created_at)
			VALUES ('later', $1, 'later', 'q', 'c', $2::jsonb, now() + interval '1 hour', now())`, f.bank, on)
		f.memory(t, nil)
		n, err := New(f.e).Run(f.ctx, rc, f.bank, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.queued(t); !slices.Equal(got, []string{"new"}) || n != 1 {
			t.Fatalf("queued %v (n=%d)", got, n)
		}
	})
	t.Run("PausedIsSkipped", func(t *testing.T) {
		f := newFixture(t)
		f.model(t, "paused", nil, on)
		f.model(t, "live", nil, on)
		f.exec(t, `UPDATE mental_models SET last_refresh_failed_at = now() WHERE bank_id = $1 AND id = 'paused'`, f.bank)
		f.memory(t, nil)
		n, err := New(f.e).Run(f.ctx, rc, f.bank, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.queued(t); !slices.Equal(got, []string{"live"}) || n != 1 {
			t.Fatalf("queued %v (n=%d)", got, n)
		}
	})
	t.Run("InFlightIsNotQueuedTwice", func(t *testing.T) {
		f := newFixture(t)
		f.model(t, "busy", nil, on)
		f.model(t, "idle", nil, on)
		op := ids.NewUUID().String()
		f.exec(t, `INSERT INTO async_operations (operation_id, bank_id, operation_type, status, task_payload, result_metadata)
			VALUES ($1, $2, 'refresh_mental_model', 'processing', jsonb_build_object('mental_model_id', 'busy'), '{}')`, op, f.bank)
		f.memory(t, nil)
		n, err := New(f.e).Run(f.ctx, rc, f.bank, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.queued(t); !slices.Equal(got, []string{"idle"}) || n != 2 {
			t.Fatalf("queued %v (n=%d), want [idle] and both counted", got, n)
		}
	})
	t.Run("OneFailureDoesNotStopTheRest", func(t *testing.T) {
		f := newFixture(t)
		f.model(t, "m1", nil, on)
		f.model(t, "m2", nil, on)
		f.model(t, "m3", nil, on)
		f.memory(t, nil)
		var tried []string
		tr := New(f.e)
		tr.Submit = func(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID, id string, o submit.RefreshOptions) (*submit.Result, error) {
			tried = append(tried, id)
			if !o.SkipIfInFlight || !o.Automatic || o.Mode != "" {
				t.Errorf("options %+v", o)
			}
			if id == "m2" {
				return nil, errors.New("boom")
			}
			return submit.RefreshMentalModel(ctx, e, rc, bankID, id, o)
		}
		n, err := tr.Run(f.ctx, rc, f.bank, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := sorted(f.queued(t)); !slices.Equal(got, []string{"m1", "m3"}) || n != 2 || len(tried) != 3 {
			t.Fatalf("queued %v (n=%d, tried %v)", got, n, tried)
		}
	})
	t.Run("SubmitOrderIsSelectOrder", func(t *testing.T) {
		f := newFixture(t)
		for _, id := range []string{"c", "a", "b"} {
			f.model(t, id, nil, on)
		}
		f.exec(t, `UPDATE mental_models SET content = 'c2' WHERE bank_id = $1 AND id = 'c'`, f.bank)
		f.memory(t, nil)
		var tried []string
		tr := New(f.e)
		tr.Submit = func(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID, id string, o submit.RefreshOptions) (*submit.Result, error) {
			tried = append(tried, id)
			return &submit.Result{}, nil
		}
		if _, err := tr.Run(f.ctx, rc, f.bank, nil); err != nil {
			t.Fatal(err)
		}
		c, err := f.e.Pool.Acquire(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
		rows, err := c.Query(f.ctx, `SELECT id FROM mental_models WHERE bank_id = $1`, f.bank)
		if err != nil {
			t.Fatal(err)
		}
		var heap []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			heap = append(heap, id)
		}
		rows.Close()
		if !slices.Equal(tried, heap) || slices.Equal(tried, []string{"c", "a", "b"}) {
			t.Fatalf("submit order %v, heap order %v (the update moves c to the end)", tried, heap)
		}
	})
	t.Run("ProviderNoneIsSwallowed", func(t *testing.T) {
		f := newFixture(t)
		f.model(t, "m", nil, on)
		f.memory(t, nil)
		f.e.Config.Static.LLMProvider = "none"
		n, err := New(f.e).Run(f.ctx, rc, f.bank, nil)
		if err != nil || n != 0 {
			t.Fatalf("n=%d err=%v", n, err)
		}
	})
}

// TestConsolidationRefreshScopeUpstream ports test_mental_model_consolidation_refresh_scope.py.
func TestConsolidationRefreshScopeUpstream(t *testing.T) {
	const strict = on
	const loose = `{"refresh_after_consolidation": true, "tags_match": "any"}`
	for _, tc := range []struct {
		name         string
		triggers     map[string]string // model id to trigger; every model is tagged alpha
		fact         bool
		factTags     []string
		consolidated []string
		want         []string
	}{
		{"TaggedStrictModelSkippedWhenOnlyUntaggedConsolidated", map[string]string{"strict": strict}, true, nil, nil, nil},
		{"TaggedNonStrictModelSkippedWhenOnlyUntaggedConsolidated", map[string]string{"loose": loose}, true, nil, nil, nil},
		{"TagGroupsModelSkippedWhenOnlyUntaggedConsolidated",
			map[string]string{"groups": `{"refresh_after_consolidation": true, "tag_groups": [{"tags": ["beta"], "match": "any"}]}`}, true, nil, nil, nil},
		{"NonStrictModelSkippedWhenNothingChanged", map[string]string{"loose": loose}, false, nil, nil, nil},
		{"TaggedModelRefreshedWhenItsTagWasConsolidated", map[string]string{"strict": strict}, true, []string{"alpha"}, []string{"alpha"}, []string{"strict"}},
		{"NonStrictModelSkippedOnMixedRunWithForeignTags", map[string]string{"strict": strict, "loose": loose}, true, nil, []string{"beta"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			for id, trigger := range tc.triggers {
				f.model(t, id, []string{"alpha"}, trigger)
			}
			if tc.fact {
				f.memory(t, tc.factTags)
			}
			if _, err := New(f.e).Run(f.ctx, &engine.RequestContext{Internal: true}, f.bank, tc.consolidated); err != nil {
				t.Fatal(err)
			}
			if got := f.queued(t); !slices.Equal(got, tc.want) {
				t.Fatalf("queued %v, want %v", got, tc.want)
			}
		})
	}
}

// TestNullTagGroupsModelNotACandidateForUntaggedRun ports
// test_null_tag_groups_model_not_a_candidate_for_untagged_run (9ea72760e): "tag_groups": null
// means no groups, so a tagged model does not even reach the staleness check.
func TestNullTagGroupsModelNotACandidateForUntaggedRun(t *testing.T) {
	f := newFixture(t)
	f.model(t, "nullgroups", []string{"alpha"}, `{"refresh_after_consolidation": true, "tag_groups": null}`)
	f.model(t, "groups", []string{"alpha"}, `{"refresh_after_consolidation": true, "tag_groups": []}`)
	f.memory(t, nil)
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var ids []string
	rows, err := c.Query(f.ctx, `SELECT id FROM `+f.e.Names.Table(f.ctx, "mental_models")+` WHERE bank_id = $1 AND `+scopeReachesUntagged+` ORDER BY id`, f.bank)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids, []string{"groups"}) {
		t.Fatalf("candidates %v, want [groups]", ids)
	}
}

// Upstream test_consolidation_hook_refreshes_a_tagged_page_whose_grounding_is_gone (85f5e34be):
// an untagged run's tag prefilter skips a tagged page, which is still refreshed when a memory it
// cites is gone; a tagged page whose grounding is intact is not.
func TestConsolidationHookRefreshesATaggedPageWhoseGroundingIsGone(t *testing.T) {
	f := newFixture(t)
	gone, kept := ids.NewUUID().String(), ids.NewUUID().String()
	for _, id := range []string{gone, kept} {
		f.exec(t, `INSERT INTO memory_units (id, bank_id, text, fact_type, updated_at) VALUES ($1, $2, 'fact', 'world', now() - interval '2 hours')`, id, f.bank)
	}
	page := func(id, cited string) {
		f.model(t, id, []string{"person:ananya"}, `{"mode": "delta", "refresh_after_consolidation": true}`)
		f.exec(t, `UPDATE mental_models SET reflect_response = $3::jsonb WHERE bank_id = $1 AND id = $2`, f.bank, id,
			`{"based_on": {"world": [{"id": "`+cited+`", "text": "fact"}]}}`)
	}
	page("retracted", gone)
	page("intact", kept)
	f.exec(t, `DELETE FROM memory_units WHERE bank_id = $1 AND id = $2`, f.bank, gone)
	n, err := New(f.e).Run(f.ctx, &engine.RequestContext{Internal: true}, f.bank, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.queued(t); !slices.Equal(got, []string{"retracted"}) || n != 1 {
		t.Fatalf("queued %v (n=%d), want [retracted]", got, n)
	}
}
