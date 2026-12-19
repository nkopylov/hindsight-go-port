//go:build integration

package pg_test

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// TestObservationEntitiesStayInScope ports test_observation_entities_scope.py (8120aa7d8): an
// observation inherits entities only from sources whose tags contain its own or are contained by
// them, in the memory view, the graph view and the scope's entity list.
func TestObservationEntitiesStayInScope(t *testing.T) {
	ctx := context.Background()
	const sch, bank = "store_obs_entity_scope_it", "obs-entity-scope"
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{sch}, Configured: sch, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	names := map[string]string{}
	for i, n := range []string{"Marta", "Paolo", "Dr. Bianchi"} {
		names[n] = fmt.Sprintf("00000000-0000-4000-9000-%012d", i)
		exec(`INSERT INTO `+sch+`.entities (id, bank_id, canonical_name, mention_count) VALUES ($1, $2, $3, 1)`, names[n], bank, n)
	}
	company, private := uuid.NewString(), uuid.NewString()
	for _, f := range []struct {
		id   string
		tags []string
		ents []string
	}{{company, []string{"audience:company", "user:marta"}, []string{"Marta", "Paolo"}},
		{private, []string{"audience:private"}, []string{"Marta", "Dr. Bianchi"}}} {
		exec(`INSERT INTO `+sch+`.memory_units (id, bank_id, text, fact_type, event_date, tags) VALUES ($1, $2, 'fact', 'world', now(), $3)`,
			f.id, bank, f.tags)
		for _, n := range f.ents {
			exec(`INSERT INTO `+sch+`.unit_entities (unit_id, entity_id) VALUES ($1, $2)`, f.id, names[n])
		}
	}
	obs := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range obs {
		exec(`INSERT INTO `+sch+`.memory_units (id, bank_id, text, fact_type, event_date, tags, source_memory_ids, proof_count)
			VALUES ($1, $2, 'obs', 'observation', now(), $3, $4::uuid[], 2)`, id, bank, []string{"audience:company"}, []string{company, private})
	}
	store := pg.New(fq.Names{Configured: sch})

	for _, id := range obs {
		u, err := store.GetMemoryUnit(ctx, c.Conn, bank, id)
		if err != nil {
			t.Fatal(err)
		}
		if ents, _ := u.Get("entities"); fmt.Sprint(ents) != "[Marta Paolo]" {
			t.Errorf("memory view of %s: entities %v", id, ents)
		}
	}

	view, err := store.GraphView(ctx, c.Conn, pg.GraphQuery{BankID: bank, FactType: "observation", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	perUnit := map[string][]string{}
	for _, r := range view.EntityRows {
		u := fmt.Sprint(r.Get("unit_id"))
		if slices.Contains(obs, u) {
			perUnit[u] = append(perUnit[u], fmt.Sprint(r.Get("canonical_name")))
		}
	}
	for _, id := range obs {
		if got := slices.Sorted(slices.Values(perUnit[id])); !slices.Equal(got, []string{"Marta", "Paolo"}) {
			t.Errorf("graph rows of %s: %v", id, got)
		}
	}

	list, err := store.ListEntities(ctx, c.Conn, bank, "", pg.TagFilter{Tags: []string{"audience:company"}, Match: tags.AllStrict}, 100, big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	for _, e := range list.Items {
		counts[e.CanonicalName] = e.MentionCount
	}
	if want := map[string]int64{"Marta": 3, "Paolo": 3}; !maps.Equal(counts, want) {
		t.Errorf("entity list %v, want %v", counts, want)
	}
}
