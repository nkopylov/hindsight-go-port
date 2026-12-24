//go:build integration

package curation_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/memories/curation"
)

const (
	testSchema = "curation_it"
	bank       = "b"
	unit       = "00000000-0000-4000-8000-0000000000c1"
	harbour    = "00000000-0000-4000-8000-0000000000e1"
)

type env struct {
	t *testing.T
	e *engine.Engine
	// during runs inside each embedding call, between the plan and the write transaction.
	during func(texts []string) error
	texts  []string
	svc    *curation.Service
}

// The pool has one connection, so an embedding made while one is held deadlocks the during hook.
func open(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_SCHEMA=" + testSchema, "HINDSIGHT_API_LLM_PROVIDER=mock",
		"HINDSIGHT_API_ENABLE_AUTO_CONSOLIDATION=false"})
	if err != nil {
		t.Fatal(err)
	}
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{testSchema}, Configured: testSchema, Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	opts := pool.OptionsFromConfig(&cfg.Static, url, "test-model")
	opts.MinSize, opts.MaxSize = 1, 1
	p, err := pool.Open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	v := &env{t: t, e: engine.New(cfg, p, nil, clock.Real{})}
	t.Cleanup(v.e.Close)
	v.svc = curation.New(v.e, banks.New(v.e), func(_ context.Context, texts []string) ([][]float64, error) {
		v.texts = append(v.texts, texts...)
		if v.during != nil {
			if err := v.during(texts); err != nil {
				return nil, err
			}
		}
		return [][]float64{{1, 0, 0}}, nil
	})
	v.exec("DELETE FROM memory_units")
	v.exec("DELETE FROM invalidated_memory_units")
	v.exec("DELETE FROM banks")
	v.exec("DELETE FROM async_operations")
	v.exec("DELETE FROM entities")
	v.exec("INSERT INTO banks (bank_id, name) VALUES ('b', 'b')")
	v.exec("INSERT INTO memory_units (id, bank_id, text, fact_type, embedding, event_date, consolidated_at) " +
		"VALUES ('" + unit + "', 'b', 'The guild meets on Monday.', 'world', '[0,1,0]', now(), now())")
	v.exec("INSERT INTO entities (id, bank_id, canonical_name, mention_count) VALUES ('" + harbour + "', 'b', 'Harbour Guild', 1)")
	return v
}

func (v *env) exec(sql string) {
	v.t.Helper()
	c, err := v.e.Pool.Acquire(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), "SET search_path TO "+testSchema+", public"); err != nil {
		v.t.Fatal(err)
	}
	if _, err := c.Exec(context.Background(), sql); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
}

func (v *env) one(sql string) (s string) {
	v.t.Helper()
	c, err := v.e.Pool.Acquire(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	defer c.Release()
	if err := c.QueryRow(context.Background(), strings.ReplaceAll(sql, "@", testSchema+".")).Scan(&s); err != nil {
		v.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

func (v *env) update(u curation.Update) (bool, error) {
	m, err := v.svc.Update(context.Background(), &engine.RequestContext{Internal: true}, bank, unit, u)
	return m != nil, err
}

func (v *env) graphOps() string {
	return v.one("SELECT count(*)::text FROM @async_operations WHERE operation_type = 'graph_maintenance'")
}

func ptr(s string) *string { return &s }

func TestUpdateRacesWithItsEmbedding(t *testing.T) {
	t.Run("memory deleted", func(t *testing.T) {
		v := open(t)
		v.during = func([]string) error { v.exec("DELETE FROM memory_units"); return nil }
		found, err := v.update(curation.Update{Entities: []string{"Night Watch"}})
		if err != nil || found {
			t.Fatalf("found %v, err %v", found, err)
		}
		if got := v.graphOps(); got != "1" {
			t.Errorf("%s graph maintenance operations for the entity left behind, want 1", got)
		}
	})
	t.Run("memory archived", func(t *testing.T) {
		v := open(t)
		v.during = func([]string) error {
			v.exec("INSERT INTO invalidated_memory_units (id, bank_id, text, fact_type, event_date) SELECT id, bank_id, text, fact_type, event_date FROM memory_units")
			v.exec("DELETE FROM memory_units")
			return nil
		}
		found, err := v.update(curation.Update{Text: ptr("The guild meets on Friday.")})
		if err != nil || !found {
			t.Fatalf("found %v, err %v", found, err)
		}
		if got := v.one("SELECT text FROM @invalidated_memory_units"); got != "The guild meets on Monday." {
			t.Errorf("archived text %q was edited", got)
		}
		if got := v.graphOps(); got != "0" {
			t.Errorf("%s graph maintenance operations, want 0", got)
		}
	})
	t.Run("entities changed", func(t *testing.T) {
		v := open(t)
		v.during = func([]string) error {
			if len(v.texts) == 1 {
				v.exec("INSERT INTO unit_entities (unit_id, entity_id) VALUES ('" + unit + "', '" + harbour + "')")
			}
			return nil
		}
		if found, err := v.update(curation.Update{Text: ptr("The guild meets on Friday.")}); err != nil || !found {
			t.Fatalf("found %v, err %v", found, err)
		}
		if len(v.texts) != 2 || strings.Contains(v.texts[0], "[") || !strings.HasSuffix(v.texts[1], " [Harbour Guild]") {
			t.Errorf("embedded %q", v.texts)
		}
	})
	t.Run("embedder down", func(t *testing.T) {
		v := open(t)
		down := errors.New("down")
		v.during = func([]string) error { return down }
		if _, err := v.update(curation.Update{Text: ptr("x"), Entities: []string{"Night Watch"}}); !errors.Is(err, down) {
			t.Fatalf("err %v", err)
		}
		if got := v.one("SELECT text FROM @memory_units"); got != "The guild meets on Monday." {
			t.Errorf("text %q", got)
		}
	})
}

func TestLastCausalEndpointRestoresTheEdge(t *testing.T) {
	const peer = "00000000-0000-4000-8000-0000000000c2"
	v := open(t)
	v.exec("INSERT INTO memory_units (id, bank_id, text, fact_type, event_date) VALUES ('" + peer + "', 'b', 'The bell broke.', 'world', now())")
	v.exec("INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ('" + unit + "', '" + peer + "', 'caused_by', 0.5, 'b')")
	set := func(id, state string) {
		t.Helper()
		if m, err := v.svc.Update(context.Background(), &engine.RequestContext{Internal: true}, bank, id, curation.Update{State: &state}); err != nil || m == nil {
			t.Fatalf("%s %s: %v", id, state, err)
		}
	}
	edges := func() string {
		return v.one("SELECT coalesce(string_agg(link_type || weight, ','), '') FROM @memory_links WHERE link_type = 'caused_by'")
	}
	set(unit, "invalidated")
	set(peer, "invalidated")
	set(peer, "valid")
	if got := edges(); got != "" {
		t.Errorf("edge %q with one endpoint archived", got)
	}
	set(unit, "valid")
	if got := edges(); got != "caused_by0.5" {
		t.Errorf("edge %q after both came back", got)
	}
}

// Upstream test_memory_curation.py::TestBulkInvalidate: an edge between two memories of the batch
// lands on both archive rows and comes back when both are reverted one at a time.
func TestBulkInvalidateArchivesAndReverts(t *testing.T) {
	const peer = "00000000-0000-4000-8000-0000000000c2"
	v := open(t)
	v.exec("INSERT INTO memory_units (id, bank_id, text, fact_type, event_date) VALUES ('" + peer + "', 'b', 'The bell broke.', 'world', now())")
	v.exec("INSERT INTO memory_links (from_unit_id, to_unit_id, link_type, weight, bank_id) VALUES ('" + unit + "', '" + peer + "', 'caused_by', 0.5, 'b')")
	res, err := v.svc.InvalidateMany(context.Background(), &engine.RequestContext{Internal: true}, bank, []string{peer, unit}, ptr("cleanup"))
	if err != nil || len(res) != 2 || res[0] != (curation.InvalidateResult{MemoryID: peer, Status: curation.StatusInvalidated}) ||
		res[1].Status != curation.StatusInvalidated {
		t.Fatalf("%v %v", res, err)
	}
	if got := v.one("SELECT count(*)::text FROM @invalidated_memory_units WHERE invalidation_reason = 'cleanup' AND jsonb_array_length(causal_links) = 1"); got != "2" {
		t.Errorf("%s archive rows carry the edge, want 2", got)
	}
	if got := v.graphOps(); got != "1" {
		t.Errorf("%s graph maintenance operations, want 1", got)
	}
	for _, id := range []string{unit, peer} {
		state := "valid"
		if m, err := v.svc.Update(context.Background(), &engine.RequestContext{Internal: true}, bank, id, curation.Update{State: &state}); err != nil || m == nil {
			t.Fatalf("revert %s: %v", id, err)
		}
	}
	if got := v.one("SELECT coalesce(string_agg(link_type || weight, ','), '') FROM @memory_links WHERE link_type = 'caused_by'"); got != "caused_by0.5" {
		t.Errorf("edge %q after both came back", got)
	}
}

// Upstream TestBulkInvalidate::test_bulk_invalidate_rejects_bad_input.
func TestBulkInvalidateRejectsBadInput(t *testing.T) {
	v := open(t)
	rc := &engine.RequestContext{Internal: true}
	var ve *engine.ErrValue
	if _, err := v.svc.InvalidateMany(context.Background(), rc, "nope-bank", []string{"nope"}, nil); !errors.As(err, &ve) || !strings.Contains(ve.Msg, "not a valid UUID") {
		t.Errorf("bad id: %v", err)
	}
	many := make([]string, 1001)
	for i := range many {
		many[i] = ids.NewUUID().String()
	}
	if _, err := v.svc.InvalidateMany(context.Background(), rc, "nope-bank", many, nil); !errors.As(err, &ve) || ve.Msg != "At most 1000 memory_ids per request." {
		t.Errorf("too many: %v", err)
	}
}
