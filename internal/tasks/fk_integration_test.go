//go:build integration

package tasks_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
)

const fkSchema = "tasks_fk_it"

// TestRetainFKViolationFromConcurrentDeleteIsRetryable ports test_fk_violation_is_retryable.py:
// a retain posting a unit that a concurrent delete removed between its batches fails on the
// unit_entities foreign key, and that error is retryable.
func TestRetainFKViolationFromConcurrentDeleteIsRetryable(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{fkSchema}, Configured: fkSchema, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 3, MaxSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	store := pg.New(fq.Names{Configured: fkSchema})
	conn := func() *pool.Conn {
		c, err := p.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Release)
		return c
	}
	setup, retain, deleter := conn(), conn(), conn()
	bankID := "fk-retryable-" + ids.NewUUID().String()
	docID := "doc-" + ids.NewUUID().String()
	if _, err := setup.Exec(ctx, `INSERT INTO `+fkSchema+`.documents (id, bank_id, original_text, content_hash) VALUES ($1, $2, 'text', 'hash')`, docID, bankID); err != nil {
		t.Fatal(err)
	}
	var unitID, entityID string
	if err := setup.QueryRow(ctx, `INSERT INTO `+fkSchema+`.memory_units (bank_id, text, event_date, fact_type, document_id)
		VALUES ($1, 'unit', now(), 'world', $2) RETURNING id::text`, bankID, docID).Scan(&unitID); err != nil {
		t.Fatal(err)
	}
	if err := setup.QueryRow(ctx, `INSERT INTO `+fkSchema+`.entities (bank_id, canonical_name) VALUES ($1, $2) RETURNING id::text`,
		bankID, "entity-"+ids.NewUUID().String()[:8]).Scan(&entityID); err != nil {
		t.Fatal(err)
	}

	if _, err := deleter.Exec(ctx, `DELETE FROM `+fkSchema+`.memory_units WHERE document_id = $1 AND bank_id = $2`, docID, bankID); err != nil {
		t.Fatal(err)
	}

	err = retain.Transaction(ctx, func(ctx context.Context) error {
		return store.BulkInsertUnitEntities(ctx, retain.Conn, []string{unitID}, []string{entityID})
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("want the unit_entities insert to fail on the foreign key against the deleted unit, got %v", err)
	}
	if !strings.Contains(err.Error(), "fk_unit_entities_unit_id_memory_units") {
		t.Fatalf("error does not name the constraint: %v", err)
	}
	if tasks.IsNonRetryable(err) {
		t.Fatal("a foreign-key violation from a concurrent delete must be retryable")
	}
}
