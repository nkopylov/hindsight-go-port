package admin

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// KeyError is a lookup the backup cannot answer: a table whose stream has no manifest entry.
type KeyError struct{ Key string }

func (e *KeyError) Error() string { return "'" + e.Key + "'" }

// pyStr renders a decoded JSON value for a message: None/True/False for null and booleans, strings
// bare, numbers as digits, anything else as ASCII-escaped JSON.
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int64:
		return strconv.FormatInt(x, 10)
	case *big.Int:
		return x.String()
	}
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return fmt.Sprint(v)
	}
	return s
}

func readZipFile(zr *zip.Reader, name string) ([]byte, error) {
	f, err := zr.Open(name)
	if err != nil {
		return nil, &KeyError{Key: "There is no item named '" + name + "' in the archive"}
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// restoreTable streams one zip member into COPY FROM STDIN, never holding it whole; the fields
// of columns the target lacks are stripped on the way.
func restoreTable(ctx context.Context, conn *pgx.Conn, zr *zip.Reader, filename, sql string, plan RestorePlan) error {
	member, err := zr.Open(filename)
	if err != nil {
		return &KeyError{Key: "There is no item named '" + filename + "' in the archive"}
	}
	defer func() { _ = member.Close() }()
	var src io.Reader = member
	if len(plan.DroppedFieldIndices) > 0 {
		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			pw.CloseWithError(WriteStrippedCopy(pw, member, plan, 1<<20))
		}()
		// The writer must be gone before the member closes under it.
		defer func() { _ = pr.Close(); <-done }()
		src = pr
	}
	_, err = conn.PgConn().CopyFrom(ctx, src, sql)
	return err
}

func manifestColumns(entry any) ([]Column, error) {
	m, ok := entry.(*pyjson.OrderedMap)
	if !ok {
		return nil, &ValueError{Msg: "manifest table entry is not an object"}
	}
	v, _ := m.Get("columns")
	list, ok := v.([]any)
	if !ok {
		return nil, &KeyError{Key: "columns"}
	}
	out := make([]Column, len(list))
	for i, c := range list {
		cm, ok := c.(*pyjson.OrderedMap)
		if !ok {
			return nil, &ValueError{Msg: "manifest column is not an object"}
		}
		n, _ := cm.Get("name")
		tn, _ := cm.Get("type_name")
		name, ok1 := n.(string)
		typeName, ok2 := tn.(string)
		if !ok1 || !ok2 {
			return nil, &ValueError{Msg: "manifest column needs name and type_name"}
		}
		out[i] = Column{Name: name, TypeName: typeName}
	}
	return out, nil
}

// validateRestoreSchema checks every stream of the manifest against the target before anything is
// truncated: a column the target lacks is dropped from the stream, a type mismatch is fatal.
func validateRestoreSchema(ctx context.Context, conn *pgx.Conn, tables *pyjson.OrderedMap, o Options) (map[string]RestorePlan, error) {
	plans := map[string]RestorePlan{}
	var errs []string
	for _, table := range tables.Keys() {
		entry, _ := tables.Get(table)
		source, err := manifestColumns(entry)
		if err != nil {
			return nil, err
		}
		target, err := tableColumns(ctx, conn, o.Schema, table)
		if err != nil {
			return nil, err
		}
		byName := map[string]Column{}
		for _, c := range target {
			byName[c.Name] = c
		}
		var unknownIdx []int
		var unknownNames, mismatched, columns []string
		for i, c := range source {
			t, ok := byName[c.Name]
			if !ok {
				unknownIdx = append(unknownIdx, i)
				unknownNames = append(unknownNames, c.Name)
				continue
			}
			columns = append(columns, c.Name)
			if t.TypeName != c.TypeName {
				mismatched = append(mismatched, fmt.Sprintf("%s (%s in backup, %s in target)", c.Name, c.TypeName, t.TypeName))
			}
		}
		if len(mismatched) > 0 {
			errs = append(errs, fmt.Sprintf("%s: incompatible column types: %s", table, strings.Join(mismatched, ", ")))
		}
		if len(unknownIdx) > 0 {
			o.echo("  %s: ignoring %d backup column(s) absent from the target schema: %s\n", table, len(unknownIdx), strings.Join(unknownNames, ", "))
		}
		plans[table] = RestorePlan{Columns: columns, DroppedFieldIndices: unknownIdx, SourceFieldCount: len(source)}
	}
	if len(errs) > 0 {
		return nil, &ValueError{Msg: fmt.Sprintf("Backup schema is incompatible with target schema '%s': %s", o.Schema, strings.Join(errs, "; "))}
	}
	return plans, nil
}

// Restore replaces the content of o.Tables with the backup at path in one transaction and returns
// its manifest. Tables the zip lacks are truncated and left empty.
func Restore(ctx context.Context, conn *pgx.Conn, path string, o Options) (_ *pyjson.OrderedMap, err error) {
	tableList := o.tables()
	zf, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = zf.Close() }()
	raw, err := readZipFile(&zf.Reader, "manifest.json")
	if err != nil {
		return nil, err
	}
	decoded, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	manifest, ok := decoded.(*pyjson.OrderedMap)
	if !ok {
		return nil, &ValueError{Msg: "manifest is not an object"}
	}
	if v, _ := manifest.Get("version"); v != ManifestVersion {
		return nil, &ValueError{Msg: "Unsupported backup version: " + pyStr(v)}
	}
	tv, _ := manifest.Get("tables")
	tables, ok := tv.(*pyjson.OrderedMap)
	if !ok {
		return nil, &KeyError{Key: "tables"}
	}
	plans, err := validateRestoreSchema(ctx, conn, tables, o)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, f := range zf.File {
		names[f.Name] = true
	}

	if _, err := conn.Exec(ctx, "BEGIN;"); err != nil {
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
	o.echo("  Clearing existing data...\n")
	for i := len(tableList) - 1; i >= 0; i-- {
		if _, err := conn.Exec(ctx, "TRUNCATE TABLE "+storeTable(o.Schema, tableList[i])+" CASCADE"); err != nil {
			return nil, err
		}
	}
	for i, table := range tableList {
		filename := table + ".bin"
		if !names[filename] {
			o.echo("  [%d/%d] %s: skipped (not in backup)\n", i+1, len(tableList), table)
			continue
		}
		expected := "?"
		if e, ok := tables.Get(table); ok {
			if m, ok := e.(*pyjson.OrderedMap); ok {
				if r, ok := m.Get("rows"); ok {
					expected = pyStr(r)
				}
			}
		}
		o.echo("  [%d/%d] Restoring %s... %s rows\n", i+1, len(tableList), table, expected)
		plan, ok := plans[table]
		if !ok {
			return nil, &KeyError{Key: table}
		}
		if err := restoreTable(ctx, conn, &zf.Reader, filename, copySQL(o.Schema, table, plan.Columns, "in"), plan); err != nil {
			return nil, err
		}
	}
	o.echo("  Synchronizing identity sequences...\n")
	if err := syncOwnedSequences(ctx, conn, o.Schema, tableList); err != nil {
		return nil, err
	}
	return manifest, nil
}
