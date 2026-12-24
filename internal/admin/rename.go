package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
)

// RenameOptions configures RenameBank.
type RenameOptions struct {
	Schema   string
	From, To string
	DryRun   bool
	// Bucket has the files of the bank; nil means the database has them.
	Bucket *filestore.Bucket
	// FilesLost accepts attachments and knowledge-bank files without bytes in the database.
	FilesLost bool
	// MinRows is HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS.
	MinRows     int
	Out, ErrOut io.Writer
}

// RenameError is a rename precondition that failed; nothing was changed.
type RenameError struct{ Msg string }

func (e *RenameError) Error() string { return e.Msg }

func renameErrorf(format string, a ...any) error { return &RenameError{fmt.Sprintf(format, a...)} }

const (
	lockNotAvailable = "55P03"
	// The foreign keys on bank_id: those that cannot be deferred, and those of our tables that a
	// killed rename left deferrable (the migrations declare none so).
	bankIDKeysSQL = `
    SELECT c.conrelid::regclass::text AS tbl, quote_ident(c.conname), c.condeferrable
    FROM pg_constraint c
    JOIN pg_namespace n ON n.oid = c.connamespace
    JOIN pg_class t ON t.oid = c.conrelid
    WHERE c.contype = 'f' AND n.nspname = $1
      AND (NOT c.condeferrable OR (NOT c.condeferred AND t.relname = ANY($2::text[])))
      AND EXISTS (
          SELECT 1 FROM pg_attribute a
          WHERE a.attrelid = c.conrelid AND a.attnum = ANY (c.conkey) AND a.attname = 'bank_id'
      )`
)

type foreignKey struct {
	table, name string
	deferrable  bool
}

// setKeysDeferrable alters the keys in one short transaction that fails rather than queue behind a
// long one: everything else would queue behind it.
func setKeysDeferrable(ctx context.Context, conn *pgx.Conn, keys []foreignKey, clause string) error {
	return tx.New(conn, 0).Transaction(ctx, func(ctx context.Context) error {
		if _, err := conn.Exec(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
			return err
		}
		for _, k := range keys {
			if _, err := conn.Exec(ctx, "ALTER TABLE "+k.table+" ALTER CONSTRAINT "+k.name+" "+clause); err != nil {
				return err
			}
		}
		return nil
	})
}

// RenameBank moves every row and stored file of a bank to a new id in one transaction, then
// rebuilds its vector indexes. Files in a bucket are copied before the commit and deleted under the
// old id after it, so that no row ever names a file that is not there. It returns the rows moved per
// table; with DryRun it rolls back.
//
// The bank_id foreign keys are deferrable only while it runs: flipping them inside the transaction
// would lock every bank of the schema for its whole length. They are put back even when ctx ends
// or the connection is lost.
func RenameBank(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), o RenameOptions) (map[string]int64, error) {
	conn, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	c := tx.New(conn, 0)
	oldPrefix := banks.StoragePrefix(o.Schema, o.From)
	if !o.FilesLost && o.Bucket == nil {
		refs, err := bankFileRefs(ctx, c, o.Schema, o.From, oldPrefix)
		if err != nil {
			return nil, err
		}
		if err := refuseMissing(refs); err != nil {
			return nil, err
		}
	}
	moved, files, lost, err := renameRows(ctx, connect, c, o, oldPrefix)
	if err != nil || o.DryRun {
		return moved, err
	}
	if o.Bucket != nil {
		if _, err := o.Bucket.DeletePrefix(ctx, oldPrefix); err != nil {
			_, _ = fmt.Fprintf(o.Out, "Warning: could not clear the old prefix %s (%v); its files are now orphans.\n", oldPrefix, err)
		}
	}
	for _, key := range lost {
		_, _ = fmt.Fprintf(o.Out, "Warning: %s has no stored bytes; its row keeps the old key.\n", key)
	}
	_, _ = fmt.Fprintf(o.Out, "Stored files: %d re-keyed under the new bank id\n", files)
	res, err := dbschema.ReconcileBankVectorIndexes(ctx, c, o.Schema, o.To, "embedding", o.MinRows, false)
	if err != nil {
		_, _ = fmt.Fprintf(o.ErrOut, "Vector indexes: could not be rebuilt (%v). The rename itself succeeded. "+
			"Re-run `hindsight-admin repair-bank --bank %s` once the cause is cleared; "+
			"until then recall on this bank runs without its index.\n", err, o.To)
		return moved, ctx.Err()
	}
	_, _ = fmt.Fprintf(o.Out, "Vector indexes: %d rebuilt, %d dropped, %d failed\n", res.Created, res.Dropped, res.Failed)
	if res.Failed > 0 {
		_, _ = fmt.Fprintf(o.ErrOut, "Re-run `hindsight-admin repair-bank --bank %s` to retry.\n", o.To)
	}
	return moved, nil
}

func renameRows(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), c *tx.Conn, o RenameOptions,
	oldPrefix string) (moved map[string]int64, files int64, lost []string, err error) {
	rows, err := c.Query(ctx, bankIDKeysSQL, o.Schema, BackupTables)
	if err != nil {
		return nil, 0, nil, err
	}
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (k foreignKey, err error) {
		return k, r.Scan(&k.table, &k.name, &k.deferrable)
	})
	if err != nil {
		return nil, 0, nil, err
	}
	var rigid []foreignKey
	for _, k := range keys {
		if !k.deferrable {
			rigid = append(rigid, k)
		}
	}
	if err := setKeysDeferrable(ctx, c.Raw(), rigid, "DEFERRABLE INITIALLY IMMEDIATE"); sqlState(err) == lockNotAvailable {
		return nil, 0, nil, renameErrorf("could not lock the bank tables within 5s to prepare the rename; retry when fewer long transactions run")
	} else if err != nil && ctx.Err() == nil {
		return nil, 0, nil, err
	}
	defer func() {
		if rerr := restoreKeys(context.WithoutCancel(ctx), connect, c.Raw(), keys); rerr != nil {
			names := make([]string, len(keys))
			for i, k := range keys {
				names[i] = k.table + "." + k.name
			}
			_, _ = fmt.Fprintf(o.ErrOut, "Warning: could not restore NOT DEFERRABLE on %s (%v). They still enforce every write "+
				"as before; restore with ALTER TABLE ... ALTER CONSTRAINT ... NOT DEFERRABLE.\n", strings.Join(names, ", "), rerr)
		}
	}()
	errDryRun := errors.New("dry run")
	err = c.Transaction(ctx, func(ctx context.Context) error {
		var err error
		if moved, err = moveBankRows(ctx, c, o); err != nil {
			return err
		}
		if o.DryRun {
			return errDryRun
		}
		files, lost, err = moveBankFiles(ctx, c, o.Bucket, o.Schema, o.To, oldPrefix, banks.StoragePrefix(o.Schema, o.To))
		return err
	})
	if err != nil && !errors.Is(err, errDryRun) {
		return nil, 0, nil, err
	}
	return moved, files, lost, nil
}

// restoreKeys uses a new connection when conn is gone: a cancelled statement closes it.
func restoreKeys(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), conn *pgx.Conn, keys []foreignKey) error {
	if conn.IsClosed() {
		var err error
		if conn, err = connect(ctx); err != nil {
			return err
		}
		defer func() { _ = conn.Close(ctx) }()
	}
	return setKeysDeferrable(ctx, conn, keys, "NOT DEFERRABLE")
}

// moveBankRows rewrites bank_id in every table that has it. The lock on the bank row makes writers
// of the bank's rows commit before or fail after; forcing the constraints immediate at the end
// makes a missed table fail the rename.
func moveBankRows(ctx context.Context, c *tx.Conn, o RenameOptions) (map[string]int64, error) {
	bankTable, aliases := storeTable(o.Schema, "banks"), storeTable(o.Schema, "bank_aliases")
	var one int
	err := c.QueryRow(ctx, "SELECT 1 FROM "+bankTable+" WHERE bank_id = $1 FOR UPDATE", o.From).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, renameErrorf("bank '%s' does not exist in schema '%s'", o.From, o.Schema)
	} else if err != nil {
		return nil, err
	}
	err = c.QueryRow(ctx, "SELECT 1 FROM "+bankTable+" WHERE bank_id = $1", o.To).Scan(&one)
	if err == nil {
		return nil, renameErrorf("bank '%s' already exists in schema '%s'", o.To, o.Schema)
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var owner string
	err = c.QueryRow(ctx, "SELECT bank_id FROM "+aliases+" WHERE alias = $1", o.To).Scan(&owner)
	switch {
	case err == nil && owner != o.From:
		return nil, renameErrorf("'%s' is an alias of bank '%s' in schema '%s'", o.To, owner, o.Schema)
	case err == nil:
		if _, err := c.Exec(ctx, "DELETE FROM "+aliases+" WHERE alias = $1", o.To); err != nil {
			return nil, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, err
	}
	var active int64
	if err := c.QueryRow(ctx, "SELECT count(*) FROM "+storeTable(o.Schema, "async_operations")+
		" WHERE bank_id = $1 AND status IN ('pending', 'processing')", o.From).Scan(&active); err != nil {
		return nil, err
	}
	if active > 0 {
		return nil, renameErrorf("bank '%s' has %d pending or processing operation(s); wait for them to finish or cancel them, then retry", o.From, active)
	}
	tables, err := queryStrings(ctx, c, `
            SELECT c.table_name
            FROM information_schema.columns c
            JOIN information_schema.tables t
              ON t.table_schema = c.table_schema AND t.table_name = c.table_name
            WHERE c.table_schema = $1 AND c.column_name = 'bank_id' AND t.table_type = 'BASE TABLE'
            ORDER BY c.table_name
            `, o.Schema)
	if err != nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, "SET CONSTRAINTS ALL DEFERRED"); err != nil {
		return nil, err
	}
	moved := map[string]int64{}
	for _, table := range tables {
		n, err := c.RowsAffected(ctx, "UPDATE "+storeTable(o.Schema, quoteIdent(table))+" SET bank_id = $1 WHERE bank_id = $2", o.To, o.From)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			moved[table] = n
		}
	}
	_, err = c.Exec(ctx, "SET CONSTRAINTS ALL IMMEDIATE")
	return moved, err
}
