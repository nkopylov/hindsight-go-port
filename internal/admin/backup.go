package admin

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Options are shared by Backup and Restore.
type Options struct {
	Schema string
	Tables []string  // nil: BackupTables
	Out    io.Writer // progress lines
	Clock  clock.Clock
}

func (o Options) tables() []string {
	if o.Tables == nil {
		return BackupTables
	}
	return o.Tables
}

func (o Options) echo(format string, a ...any) {
	if o.Out != nil {
		_, _ = fmt.Fprintf(o.Out, format, a...)
	}
}

// Column is a backed-up column: its name and format_type.
type Column struct {
	Name     string
	TypeName string
}

const tableColumnsSQL = `
        SELECT a.attname AS name, pg_catalog.format_type(a.atttypid, a.atttypmod) AS type_name
        FROM pg_catalog.pg_attribute AS a
        JOIN pg_catalog.pg_class AS c ON c.oid = a.attrelid
        JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
        WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
          AND a.attgenerated = ''
        ORDER BY a.attnum
        `

func tableColumns(ctx context.Context, conn *pgx.Conn, schema, table string) ([]Column, error) {
	rows, err := conn.Query(ctx, tableColumnsSQL, schema, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Column, error) {
		var c Column
		err := r.Scan(&c.Name, &c.TypeName)
		return c, err
	})
}

// copySQL is the binary-format COPY TO STDOUT ("out") or COPY FROM STDIN statement for one table.
func copySQL(schema, table string, columns []string, direction string) string {
	tab := quoteIdent(table)
	if schema != "" {
		tab = quoteIdent(schema) + "." + tab
	}
	cols := ""
	if len(columns) > 0 {
		q := make([]string, len(columns))
		for i, c := range columns {
			q[i] = quoteIdent(c)
		}
		cols = "(" + strings.Join(q, ", ") + ")"
	}
	if direction == "out" {
		return "COPY " + tab + cols + " TO STDOUT (FORMAT 'binary')"
	}
	return "COPY " + tab + cols + " FROM STDIN (FORMAT 'binary') "
}

// countingWriter counts what passes into a zip member: its uncompressed size.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Backup writes every table of o.Tables to a zip at path, from one REPEATABLE READ snapshot, and
// returns the manifest.
func Backup(ctx context.Context, conn *pgx.Conn, path string, o Options) (_ *pyjson.OrderedMap, err error) {
	tableList := o.tables()
	tables := pyjson.NewOrderedMap()
	manifest := pyjson.NewOrderedMap()
	manifest.Set("version", ManifestVersion)
	manifest.Set("created_at", pyfmt.Isoformat(o.Clock.Now().UTC()))
	manifest.Set("schema", o.Schema)
	manifest.Set("tables", tables)

	if _, err := conn.Exec(ctx, "BEGIN ISOLATION LEVEL REPEATABLE READ;"); err != nil {
		return nil, err
	}
	defer func() {
		end := "COMMIT;"
		if err != nil {
			end = "ROLLBACK;"
		}
		if _, cerr := conn.Exec(context.WithoutCancel(ctx), end); cerr != nil && err == nil {
			err = cerr
		}
	}()

	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}()
	zw := zip.NewWriter(f)
	for i, table := range tableList {
		o.echo("  [%d/%d] Backing up %s...", i+1, len(tableList), table)
		columns, err := tableColumns(ctx, conn, o.Schema, table)
		if err != nil {
			return nil, err
		}
		names := make([]string, len(columns))
		for j, c := range columns {
			names[j] = c.Name
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: table + ".bin", Method: zip.Deflate, Modified: o.Clock.Now()})
		if err != nil {
			return nil, err
		}
		member := &countingWriter{w: w}
		if _, err := conn.PgConn().CopyTo(ctx, member, copySQL(o.Schema, table, names, "out")); err != nil {
			return nil, err
		}
		var rows int64
		if err := conn.QueryRow(ctx, "SELECT COUNT(*) FROM "+storeTable(o.Schema, table)).Scan(&rows); err != nil {
			return nil, err
		}
		cols := make([]any, len(columns))
		for j, c := range columns {
			m := pyjson.NewOrderedMap()
			m.Set("name", c.Name)
			m.Set("type_name", c.TypeName)
			cols[j] = m
		}
		entry := pyjson.NewOrderedMap()
		entry.Set("rows", rows)
		entry.Set("size_bytes", member.n)
		entry.Set("columns", cols)
		tables.Set(table, entry)
		o.echo(" %d rows\n", rows)
	}
	text, err := pyjson.Dumps(manifest, pyjson.Options{Indent: pyjson.Spaces(2), EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	w, err := zw.CreateHeader(&zip.FileHeader{Name: "manifest.json", Method: zip.Deflate, Modified: o.Clock.Now()})
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, text); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return manifest, nil
}

// TotalRows is the sum of the manifest's per-table row counts.
func TotalRows(manifest *pyjson.OrderedMap) (int64, int) {
	v, _ := manifest.Get("tables")
	tables, _ := v.(*pyjson.OrderedMap)
	if tables == nil {
		return 0, 0
	}
	var total int64
	for _, k := range tables.Keys() {
		e, _ := tables.Get(k)
		if m, ok := e.(*pyjson.OrderedMap); ok {
			r, _ := m.Get("rows")
			n, _ := r.(int64)
			total += n
		}
	}
	return total, tables.Len()
}
