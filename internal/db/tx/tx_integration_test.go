//go:build integration

package tx_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

func open(t *testing.T, commandTimeout time.Duration) *tx.Conn {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	raw, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close(ctx) })
	c := tx.New(raw, commandTimeout)
	for _, q := range []string{
		"CREATE TEMP TABLE events (seq serial PRIMARY KEY, what text NOT NULL)",
		"CREATE TEMP TABLE items (id text PRIMARY KEY, n int)",
	} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func logEvent(ctx context.Context, c *tx.Conn, what string) error {
	_, err := c.Exec(ctx, "INSERT INTO events (what) VALUES ($1)", what)
	return err
}

func events(t *testing.T, c *tx.Conn) []string {
	t.Helper()
	rows, err := c.Query(context.Background(), "SELECT what FROM events ORDER BY seq")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func flushTo(label string) func(ctx context.Context, c *tx.Conn, ids []string) error {
	return func(ctx context.Context, c *tx.Conn, ids []string) error {
		return logEvent(ctx, c, label+":"+strings.Join(ids, ","))
	}
}

// Held writes run after the body, keys in sorted order, each over the sorted union of its ids;
// a rolled-back savepoint keeps the ids it registered; a key's first flush function is kept.
func TestBeforeCommit(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	err := c.Transaction(ctx, func(ctx context.Context) error {
		if err := tx.BeforeCommit(ctx, c, "q:b", []string{"u3", "u1"}, strings.Compare, flushTo("b")); err != nil {
			return err
		}
		if err := tx.BeforeCommit(ctx, c, "q:a", []string{"z"}, strings.Compare, flushTo("a")); err != nil {
			return err
		}
		inner := c.Transaction(ctx, func(ctx context.Context) error {
			if err := tx.BeforeCommit(ctx, c, "q:b", []string{"u2", "u1"}, strings.Compare, flushTo("ignored")); err != nil {
				return err
			}
			if err := logEvent(ctx, c, "rolled back"); err != nil {
				return err
			}
			return errors.New("inner failure")
		})
		if inner == nil || inner.Error() != "inner failure" {
			return fmt.Errorf("inner: %v", inner)
		}
		return logEvent(ctx, c, "body")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := events(t, c), []string{"body", "a:z", "b:u1,u2,u3"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

func TestBeforeCommitWithoutTransactionFlushesAtOnce(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	if err := tx.BeforeCommit(ctx, c, "k", []string{"b", "a", "b"}, strings.Compare, flushTo("k")); err != nil {
		t.Fatal(err)
	}
	if err := logEvent(ctx, c, "after"); err != nil {
		t.Fatal(err)
	}
	if got, want := events(t, c), []string{"k:a,b", "after"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// A failed transaction drops its held writes: they neither run nor leak into the next one.
func TestBeforeCommitDroppedOnRollback(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	err := c.Transaction(ctx, func(ctx context.Context) error {
		if err := tx.BeforeCommit(ctx, c, "k", []string{"x"}, strings.Compare, flushTo("k")); err != nil {
			return err
		}
		return errors.New("boom")
	})
	if err == nil || err.Error() != "boom" {
		t.Fatalf("err %v", err)
	}
	if err := c.Transaction(ctx, func(ctx context.Context) error { return logEvent(ctx, c, "next") }); err != nil {
		t.Fatal(err)
	}
	if got, want := events(t, c), []string{"next"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// A failing flush rolls the whole transaction back.
func TestBeforeCommitFlushErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	err := c.Transaction(ctx, func(ctx context.Context) error {
		if err := logEvent(ctx, c, "body"); err != nil {
			return err
		}
		return tx.BeforeCommit(ctx, c, "k", []int{1}, func(a, b int) int { return a - b },
			func(ctx context.Context, c *tx.Conn, ids []int) error { return errors.New("flush failed") })
	})
	if err == nil || err.Error() != "flush failed" {
		t.Fatalf("err %v", err)
	}
	if got := events(t, c); len(got) != 0 {
		t.Errorf("events %q, want none", got)
	}
	if c.InTransaction() {
		t.Error("still in a transaction")
	}
}

func TestNestedSavepointAndPanic(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	err := c.Transaction(ctx, func(ctx context.Context) error {
		if err := logEvent(ctx, c, "outer"); err != nil {
			return err
		}
		_ = c.Transaction(ctx, func(ctx context.Context) error {
			if err := logEvent(ctx, c, "inner"); err != nil {
				return err
			}
			_, err := c.Exec(ctx, "SELECT 1/0")
			return err
		})
		return c.Transaction(ctx, func(ctx context.Context) error { return logEvent(ctx, c, "inner2") })
	})
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = c.Transaction(ctx, func(ctx context.Context) error {
			_ = logEvent(ctx, c, "panicked")
			panic("x")
		})
	}()
	if c.Raw().PgConn().TxStatus() != 'I' {
		t.Error("transaction left open after panic")
	}
	if got, want := events(t, c), []string{"outer", "inner2"}; !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

func TestRowsAffectedAndBulkInsert(t *testing.T) {
	ctx := context.Background()
	c := open(t, 0)
	rows, _, err := c.BulkInsertFromArrays(ctx, "items", []string{"id", "n"},
		[]any{[]string{"a", "b", "c"}, []int32{1, 2, 3}}, []string{"text[]", "int[]"}, "id")
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("returning %q, %v", ids, err)
	}
	_, tag, err := c.BulkInsertFromArrays(ctx, "items", []string{"id"}, []any{[]string{"d"}}, nil, "")
	if err != nil || tag.String() != "INSERT 0 1" {
		t.Fatalf("tag %q, %v", tag, err)
	}
	for q, want := range map[string]int64{
		"UPDATE items SET n = 0 WHERE id <> 'a'": 3,
		"DELETE FROM items WHERE id = 'zz'":      0,
		"CREATE TEMP TABLE other (x int)":        0,
	} {
		if n, err := c.RowsAffected(ctx, q); err != nil || n != want {
			t.Errorf("%s: %d, %v; want %d", q, n, err, want)
		}
	}
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM items WHERE n = $1", 0).Scan(&n); err != nil || n != 3 {
		t.Errorf("QueryRow %d, %v", n, err)
	}
	if err := c.QueryRow(ctx, "SELECT n FROM items WHERE id = 'none'").Scan(&n); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("QueryRow on no rows: %v", err)
	}
}

func TestCommandTimeout(t *testing.T) {
	c := open(t, 200*time.Millisecond)
	_, err := c.Exec(context.Background(), "SELECT pg_sleep(2)")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want a deadline", err)
	}
}
