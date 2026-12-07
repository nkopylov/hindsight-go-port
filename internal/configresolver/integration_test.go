//go:build integration

package configresolver

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const testSchema = "configresolver_test"

func openDB(t *testing.T) *pool.Pool {
	t.Helper()
	db, err := pool.Open(context.Background(), pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	setupSchema(t, db)
	return db
}

func TestPersistAndReset(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, db, fq.Names{Configured: testSchema})
	insertBank(t, db, "b", `{"retain_mission": "old", "observations_mission": "m"}`)

	updates := pyjson.NewOrderedMap()
	updates.Set("HINDSIGHT_API_RETAIN_MISSION", "new ✓")
	updates.Set("observations_mission", nil)
	v, err := r.Validate(ctx, "b", updates, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Persist(ctx, "b", v); err != nil {
		t.Fatal(err)
	}
	if got := *storedText(t, db, "b"); got != `{"retain_mission": "new ✓", "observations_mission": null}` {
		t.Errorf("after persist: %s", got)
	}
	res, err := r.Resolve(ctx, "b", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Get("retain_mission") != "new ✓" || res.Get("observations_mission") != r.global["observations_mission"] {
		t.Errorf("resolved: %v %v", res.Get("retain_mission"), res.Get("observations_mission"))
	}

	if err := r.Reset(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if got := *storedText(t, db, "b"); got != "{}" {
		t.Errorf("after reset: %s", got)
	}

	err = r.Persist(ctx, "missing", v)
	if err == nil || err.Error() != "Cannot update config for bank 'missing': the bank does not exist" {
		t.Errorf("persist to a missing bank: %v", err)
	}
}

func TestPersistRechecksCrossField(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, db, fq.Names{Configured: testSchema})
	insertBank(t, db, "b", `{}`)
	updates := pyjson.NewOrderedMap()
	updates.Set("recall_budget_min", int64(40))
	v, err := r.Validate(ctx, "b", updates, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `UPDATE `+fq.Quote(testSchema)+`.banks SET config = '{"recall_budget_max": 10}' WHERE bank_id = 'b'`)
	if err := r.Persist(ctx, "b", v); err == nil {
		t.Fatal("persist accepted a minimum above the concurrently stored maximum")
	}
	if got := *storedText(t, db, "b"); got != `{"recall_budget_max": 10}` {
		t.Errorf("stored after a rejected persist: %s", got)
	}
}

func setupSchema(t *testing.T, db *pool.Pool) {
	t.Helper()
	ctx := context.Background()
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	for _, q := range []string{
		`DROP SCHEMA IF EXISTS ` + fq.Quote(testSchema) + ` CASCADE`,
		`CREATE SCHEMA ` + fq.Quote(testSchema),
		`CREATE TABLE ` + fq.Quote(testSchema) + `.banks (bank_id text PRIMARY KEY, name text,
			updated_at timestamp with time zone DEFAULT now() NOT NULL, config jsonb DEFAULT '{}'::jsonb NOT NULL)`,
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c, err := db.Acquire(context.Background())
		if err == nil {
			_, _ = c.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+fq.Quote(testSchema)+` CASCADE`)
			c.Release()
		}
	})
}

func exec(t *testing.T, db *pool.Pool, q string, args ...any) {
	t.Helper()
	c, err := db.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := c.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func storedText(t *testing.T, db *pool.Pool, bank string) *string {
	t.Helper()
	c, err := db.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var s *string
	err = c.QueryRow(context.Background(), `SELECT config::text FROM `+fq.Quote(testSchema)+`.banks WHERE bank_id = $1`, bank).Scan(&s)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return s
}

func insertBank(t *testing.T, db *pool.Pool, bank, config string) {
	exec(t, db, `INSERT INTO `+fq.Quote(testSchema)+`.banks (bank_id, name, config) VALUES ($1, $1, $2::jsonb)`, bank, config)
}
