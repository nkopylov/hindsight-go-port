//go:build integration

package entities_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
)

type sqlRecorder struct {
	mu   sync.Mutex
	sqls []string
}

func (r *sqlRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sqls = append(r.sqls, d.SQL)
	r.mu.Unlock()
	return ctx
}

func (r *sqlRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *sqlRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sqls
	r.sqls = nil
	return out
}

func count(sqls []string, substr string) int {
	n := 0
	for _, s := range sqls {
		if strings.Contains(s, substr) {
			n++
		}
	}
	return n
}

const fuzzyProbe = "% LOWER(q.query_text)"

const exactFirstSchema = "entity_exact_first_test"

// TestExactFirstUpstream ports test_entity_resolver_exact_first.py (e046e8165).
func TestExactFirstUpstream(t *testing.T) {
	ctx := context.Background()
	eventDate := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	url := dbtest.URL(t)
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + exactFirstSchema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{exactFirstSchema}, Configured: exactFirstSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	rec := &sqlRecorder{}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize, opts.Tracer = 1, 2, rec
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.NewFixed(eventDate))
	t.Cleanup(e.Close)
	r := entities.NewResolver(e)
	table := `"` + exactFirstSchema + `".entities`
	date := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2026, Month: 6, Day: 1, Aware: true}}

	seed := func(t *testing.T, bank string, names ...string) map[string]string {
		pc, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer pc.Release()
		ids := map[string]string{}
		for _, n := range names {
			var id string
			if err := pc.Conn.QueryRow(ctx, `INSERT INTO `+table+` (bank_id, canonical_name, first_seen, last_seen, mention_count)
				VALUES ($1, $2, $3, $3, 1) RETURNING id::text`, bank, n, eventDate).Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids[n] = id
		}
		return ids
	}
	resolve := func(t *testing.T, bank string, texts ...string) []entities.Resolved {
		var mentions []entities.Mention
		for _, tx := range texts {
			m := entities.Mention{Entity: entities.Entity{Text: tx, Resolve: true}, EventDate: &date}
			for _, o := range texts {
				if o != tx {
					m.Nearby = append(m.Nearby, entities.Entity{Text: o})
				}
			}
			mentions = append(mentions, m)
		}
		rec.take()
		var stats entities.Stats
		got, err := r.ResolveEntitiesBatch(ctx, nil, bank, mentions, nil, &stats)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	ids := func(rs []entities.Resolved) []string {
		var out []string
		for _, x := range rs {
			out = append(out, x.EntityID)
		}
		return out
	}

	t.Run("known names skip similarity probe and cooccurrence", func(t *testing.T) {
		want := seed(t, "ef-known", "Alice", "Acme Corp")
		got := resolve(t, "ef-known", "alice", "Acme Corp")
		sqls := rec.take()
		if !slices.Equal(ids(got), []string{want["Alice"], want["Acme Corp"]}) || got[0].CanonicalName != "Alice" {
			t.Fatalf("resolved %+v", got)
		}
		if probes, cooc := count(sqls, fuzzyProbe), count(sqls, "entity_cooccurrences"); probes != 0 || cooc != 0 {
			t.Fatalf("fuzzy probes %d, co-occurrence reads %d; want 0 and 0", probes, cooc)
		}
	})
	t.Run("new name in the batch still takes the fuzzy path", func(t *testing.T) {
		seed(t, "ef-new", "Alice")
		got := resolve(t, "ef-new", "Alice", "Bob")
		if got[0].CanonicalName != "Alice" || got[1].CanonicalName != "Bob" {
			t.Fatalf("resolved %+v", got)
		}
		if n := count(rec.take(), fuzzyProbe); n != 1 {
			t.Fatalf("%d fuzzy probes, want 1", n)
		}
	})
	t.Run("punctuation variant still matches through fuzzy scoring", func(t *testing.T) {
		want := seed(t, "ef-punct", "service-1")
		got := resolve(t, "ef-punct", "service 1")
		if !slices.Equal(ids(got), []string{want["service-1"]}) {
			t.Fatalf("resolved %+v", got)
		}
		if count(rec.take(), fuzzyProbe) == 0 {
			t.Fatal("no fuzzy probe")
		}
	})
	t.Run("exact spelling wins over its punctuation twin", func(t *testing.T) {
		want := seed(t, "ef-twin", "service-1", "service 1")
		for _, s := range []string{"service-1", "service 1"} {
			if got := resolve(t, "ef-twin", s); !slices.Equal(ids(got), []string{want[s]}) {
				t.Fatalf("%q resolved %+v", s, got)
			}
		}
	})
}
