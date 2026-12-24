//go:build integration

package pipeline

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// Dedup reads this bank's stored embeddings only; a read that fails gives none, so it compares every pair.
func TestDedupReadsTheCandidatesEmbeddings(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	bank := fmt.Sprintf("dedup-%d", clock.Real{}.Now().UnixNano())
	units := make([]string, 4)
	for i, vector := range []any{"[0.5,0.25,1]", "[1,0,0]", nil, "[0,1,0]"} {
		units[i] = ids.NewUUID().String()
		owner := bank
		if i == 3 {
			owner += "-other"
		}
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = c.Exec(ctx, "INSERT INTO banks (bank_id, name) VALUES ($1, $1) ON CONFLICT DO NOTHING", owner); err == nil {
			_, err = c.Exec(ctx, "INSERT INTO memory_units (id, bank_id, text, fact_type, embedding) VALUES ($1, $2, 'x', 'world', $3::text::vector)", units[i], owner, vector)
		}
		c.Release()
		if err != nil {
			t.Fatal(err)
		}
	}
	s := New(Deps{Static: &config.StaticConfig{}, Pool: p, Enrich: pg.New(fq.Names{Configured: "public"})})
	got := s.embeddings(ctx, bank, units)
	if len(got) != 2 || !slices.Equal(got[units[0]], []float32{0.5, 0.25, 1}) || got[units[1]] == nil {
		t.Errorf("got %v", got)
	}
	if got := s.embeddings(ctx, bank, []string{"not a uuid"}); got != nil {
		t.Errorf("a failed read gave %v", got)
	}
}
