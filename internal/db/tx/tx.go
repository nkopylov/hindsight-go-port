// Package tx wraps one database connection: per-statement timeout, transactions that nest as
// savepoints, writes held back to just before COMMIT, rows-affected and unnest bulk inserts.
package tx

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Conn is a connection with transaction state. It is not safe for concurrent use.
type Conn struct {
	raw            *pgx.Conn
	commandTimeout time.Duration
	txs            []pgx.Tx
	held           map[string]*heldWrite
}

type heldWrite struct {
	ids   any
	flush func(ctx context.Context, c *Conn) error
}

// New wraps raw; commandTimeout bounds each statement (0: no bound).
func New(raw *pgx.Conn, commandTimeout time.Duration) *Conn {
	return &Conn{raw: raw, commandTimeout: commandTimeout}
}

// Raw is the underlying pgx connection.
func (c *Conn) Raw() *pgx.Conn { return c.raw }

func (c *Conn) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.commandTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.commandTimeout)
}

// Exec runs a statement and returns its command tag.
func (c *Conn) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	return c.raw.Exec(ctx, sql, args...)
}

// Query runs a query; the statement timeout lasts until the rows are closed.
func (c *Conn) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	ctx, cancel := c.bound(ctx)
	rows, err := c.raw.Query(ctx, sql, args...)
	if err != nil {
		cancel()
		return nil, err
	}
	return &boundRows{Rows: rows, cancel: cancel}, nil
}

// DirectKey is set in a connection's CustomData when it talks to its own server process, not to a
// pooler: only there does a prepared statement stay where it was made.
const DirectKey = "hindsight.direct"

// Prepared runs statements that the server keeps parsed on this connection. After a few runs it may
// also keep one plan for all values, so use it only for rows found by id, never for a search whose
// index depends on the bank, nor where equal rows come in the order the plan gives them.
type Prepared struct {
	c    *Conn
	mode pgx.QueryExecMode
}

// Prepared falls back to otherwise behind a pooler.
func (c *Conn) Prepared(otherwise pgx.QueryExecMode) Prepared {
	if c.raw.PgConn().CustomData()[DirectKey] != nil {
		return Prepared{c, pgx.QueryExecModeCacheStatement}
	}
	return Prepared{c, otherwise}
}

func (p Prepared) args(args []any) []any { return append([]any{p.mode}, args...) }

// Exec is Conn.Exec.
func (p Prepared) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.c.Exec(ctx, sql, p.args(args)...)
}

// Query is Conn.Query.
func (p Prepared) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.c.Query(ctx, sql, p.args(args)...)
}

// QueryRow is Conn.QueryRow.
func (p Prepared) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.c.QueryRow(ctx, sql, p.args(args)...)
}

// SendBatch sends b as one pipeline and discards its results.
func (c *Conn) SendBatch(ctx context.Context, b *pgx.Batch) error {
	ctx, cancel := c.bound(ctx)
	defer cancel()
	return c.raw.SendBatch(ctx, b).Close()
}

// QueryRow runs a query expected to return at most one row.
func (c *Conn) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, err := c.Query(ctx, sql, args...)
	return &row{rows: rows, err: err}
}

// RowsAffected runs a statement and returns the trailing count of its command tag (0 when
// the tag has none).
func (c *Conn) RowsAffected(ctx context.Context, sql string, args ...any) (int64, error) {
	tag, err := c.Exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// BulkInsertFromArrays inserts one row per array index with
// INSERT INTO table (cols) SELECT * FROM unnest($1::type, …). types defaults to text[] for
// every column. With returning set the rows come back; otherwise rows is nil.
func (c *Conn) BulkInsertFromArrays(ctx context.Context, table string, columns []string, arrays []any, types []string, returning string) (pgx.Rows, pgconn.CommandTag, error) {
	if types == nil {
		types = make([]string, len(columns))
		for i := range types {
			types[i] = "text[]"
		}
	}
	args := make([]string, len(columns))
	for i := range columns {
		args[i] = fmt.Sprintf("$%d::%s", i+1, types[i])
	}
	query := fmt.Sprintf("INSERT INTO %s (%s) SELECT * FROM unnest(%s)", table, strings.Join(columns, ", "), strings.Join(args, ", "))
	if returning != "" {
		rows, err := c.Query(ctx, query+" RETURNING "+returning, arrays...)
		return rows, pgconn.CommandTag{}, err
	}
	tag, err := c.Exec(ctx, query, arrays...)
	return nil, tag, err
}

// InTransaction reports whether a Transaction is open on c.
func (c *Conn) InTransaction() bool { return len(c.txs) > 0 }

// Transaction runs fn in a transaction, or in a savepoint when one is already open. An error
// or panic from fn rolls back. At the outermost commit the held writes flush first; they are
// dropped when the outermost transaction ends either way.
func (c *Conn) Transaction(ctx context.Context, fn func(ctx context.Context) error) (err error) {
	outermost := len(c.txs) == 0
	var t pgx.Tx
	if outermost {
		t, err = c.raw.Begin(ctx)
	} else {
		t, err = c.txs[len(c.txs)-1].Begin(ctx)
	}
	if err != nil {
		return err
	}
	c.txs = append(c.txs, t)
	done := false
	defer func() {
		c.txs = c.txs[:len(c.txs)-1]
		if outermost {
			c.held = nil
		}
		if !done {
			_ = t.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if err = fn(ctx); err != nil {
		return err
	}
	if outermost {
		if err = c.runHeld(ctx); err != nil {
			return err
		}
	}
	done = true
	if err = t.Commit(ctx); err != nil {
		return err
	}
	return nil
}

func (c *Conn) runHeld(ctx context.Context) error {
	held := c.held
	c.held = nil
	keys := make([]string, 0, len(held))
	for k := range held {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := held[k].flush(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// BeforeCommit runs flush with ids as the last statements before the open transaction
// commits. Calls with the same key merge into one flush over the sorted union of their ids
// (the first call's flush is kept); keys flush in sorted order. With no transaction open,
// flush runs at once. A savepoint rolled back after the call does not drop the ids.
func BeforeCommit[T comparable](ctx context.Context, c *Conn, key string, ids []T, compare func(a, b T) int, flush func(ctx context.Context, c *Conn, ids []T) error) error {
	if !c.InTransaction() {
		return flush(ctx, c, sortedSet(ids, compare))
	}
	if c.held == nil {
		c.held = map[string]*heldWrite{}
	}
	h, ok := c.held[key]
	if !ok {
		set := map[T]struct{}{}
		h = &heldWrite{ids: set, flush: func(ctx context.Context, c *Conn) error {
			all := make([]T, 0, len(set))
			for id := range set {
				all = append(all, id)
			}
			slices.SortFunc(all, compare)
			return flush(ctx, c, all)
		}}
		c.held[key] = h
	}
	set, ok := h.ids.(map[T]struct{})
	if !ok {
		return fmt.Errorf("tx: before-commit key %q holds ids of another type", key)
	}
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return nil
}

func sortedSet[T comparable](ids []T, compare func(a, b T) int) []T {
	seen := map[T]struct{}{}
	out := make([]T, 0, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	slices.SortFunc(out, compare)
	return out
}

type boundRows struct {
	pgx.Rows
	cancel context.CancelFunc
}

func (r *boundRows) Close() {
	r.Rows.Close()
	r.cancel()
}

func (r *boundRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.cancel()
	return false
}

type row struct {
	rows pgx.Rows
	err  error
}

func (r *row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	defer r.rows.Close()
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	if err := r.rows.Scan(dest...); err != nil {
		return err
	}
	r.rows.Close()
	return r.rows.Err()
}
