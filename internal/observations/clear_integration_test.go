//go:build integration

package observations_test

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/observations"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const clearSchema = "observations_clear_it"

// TestHistoryIsReclaimedWhenObservationsAreCleared ports
// test_observation_history.py::TestObservationHistory::test_history_is_reclaimed_when_observations_are_cleared.
func TestHistoryIsReclaimedWhenObservationsAreCleared(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{clearSchema}, Configured: clearSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + clearSchema, "HINDSIGHT_API_LLM_PROVIDER=mock"})
	if err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "observations-clear")
	opts.MinSize, opts.MaxSize = 1, 4
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, p, nil, clock.Real{})
	t.Cleanup(e.Close)
	rc := &engine.RequestContext{Internal: true}
	b := banks.New(e)
	svc := observations.New(e, b)

	bankID := "test-obs-hist-clear-" + ids.NewUUID().String()[:8]
	obsID := ids.NewUUID().String()
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(ctx, `INSERT INTO `+clearSchema+`.banks (bank_id, name) VALUES ($1, $1)`, bankID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO `+clearSchema+`.memory_units (id, bank_id, text, event_date, fact_type)
        VALUES ($1, $2, 'current observation', now(), 'observation')`, obsID, bankID); err != nil {
		t.Fatal(err)
	}
	text := "observation v1"
	if err := pg.New(e.Names).AppendObservationHistory(ctx, c.Conn, bankID, obsID,
		pg.ObservationHistorySnapshot{PreviousText: &text, PreviousTags: []string{}, NewSourceMemoryIDs: []string{}}, 5); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		t.Helper()
		var n int
		if err := c.QueryRow(ctx, `SELECT COUNT(*) FROM `+clearSchema+`.observation_history WHERE bank_id = $1`, bankID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("history rows before clear = %d, want 1", n)
	}
	if _, err := svc.Clear(ctx, rc, bankID); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("observation_history rows leaked after clear_observations: %d", n)
	}
	if _, err := b.DeleteBank(ctx, rc, bankID, true); err != nil {
		t.Fatal(err)
	}
}
