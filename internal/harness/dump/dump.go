package dump

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

type kind int

const (
	kText kind = iota // text, varchar, uuid, tsvector (as ::text)
	kTime
	kInt
	kFloat
	kBool
	kJSON
	kVector
	kTextArray // uuid[], text[], varchar[]
)

type column struct {
	name string
	kind kind
}

type row = map[string]any

type table struct {
	name string
	pol  *Table
	cols []column
	rows []row
}

// Options select what to dump.
type Options struct {
	Schema string    // the profile's HINDSIGHT_API_DATABASE_SCHEMA; other schemas (e.g. harness) are ignored
	T0     time.Time // initial value of the harness clock file
	Config *Config
}

// Result is one canonical dump.
type Result struct {
	Schema   string
	T0       time.Time
	Policies map[string]Policy   // every table of the schema
	Tables   map[string][]string // dumped tables → sorted JCS lines
	Labels   map[string]string   // live id key → label
	Groups   [][]string          // labels of interchangeable rows, compared as multisets by the differ
	Vectors  map[string][]float32
}

// snapshot is the raw content of the dumped tables before canonicalisation.
type snapshot struct {
	present []string
	tables  map[string]*table // non-excluded tables
	vectors map[string][]float32
}

// Dump reads the schema in one read-only REPEATABLE READ transaction and canonicalises it.
func Dump(ctx context.Context, conn *pgx.Conn, o Options) (*Result, error) {
	snap, err := read(ctx, conn, o)
	if err != nil {
		return nil, err
	}
	return canonicalize(o, snap)
}

func read(ctx context.Context, conn *pgx.Conn, o Options) (*snapshot, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	present, err := listTables(ctx, tx, o.Schema)
	if err != nil {
		return nil, err
	}
	if err := o.Config.CheckComplete(present); err != nil {
		return nil, err
	}
	snap := &snapshot{present: present, tables: map[string]*table{}, vectors: map[string][]float32{}}
	for _, name := range present {
		pol := o.Config.Tables[name]
		if pol.Policy == Excluded {
			continue
		}
		t, err := readTable(ctx, tx, o.Schema, name, pol, snap.vectors)
		if err != nil {
			return nil, err
		}
		snap.tables[name] = t
	}
	return snap, nil
}

func canonicalize(o Options, snap *snapshot) (*Result, error) {
	res := &Result{Schema: o.Schema, T0: o.T0.UTC(), Policies: map[string]Policy{}, Vectors: snap.vectors}
	var names []string
	for _, name := range snap.present {
		res.Policies[name] = o.Config.Tables[name].Policy
		if _, ok := snap.tables[name]; ok {
			names = append(names, name)
		}
	}
	var err error
	l := newLabeler(o.Config, o.T0, snap.tables)
	if err := l.run(); err != nil {
		return nil, err
	}
	if res.Tables, err = l.render(names); err != nil {
		return nil, err
	}
	res.Labels, res.Groups = l.labels, l.groups
	return res, nil
}

func listTables(ctx context.Context, tx pgx.Tx, schema string) ([]string, error) {
	rows, err := tx.Query(ctx, "SELECT tablename::text FROM pg_tables WHERE schemaname = $1 ORDER BY 1", schema)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err == nil && len(names) == 0 {
		err = fmt.Errorf("schema %q has no tables", schema)
	}
	return names, err
}

func readTable(ctx context.Context, tx pgx.Tx, schema, name string, pol *Table, vectors map[string][]float32) (*table, error) {
	cols, err := columns(ctx, tx, schema, name)
	if err != nil {
		return nil, err
	}
	if err := checkPolicyColumns(name, pol, cols); err != nil {
		return nil, err
	}
	exprs := make([]string, len(cols))
	for i, c := range cols {
		id := pgx.Identifier{c.name}.Sanitize()
		switch c.kind {
		case kText, kJSON:
			exprs[i] = id + "::text"
		case kInt:
			exprs[i] = id + "::bigint"
		case kFloat:
			exprs[i] = id + "::float8"
		case kVector:
			exprs[i] = id + "::real[]"
		case kTextArray:
			exprs[i] = id + "::text[]"
		default:
			exprs[i] = id
		}
	}
	q := "SELECT " + strings.Join(exprs, ", ") + " FROM " + pgx.Identifier{schema, name}.Sanitize()
	var args []any
	for i, e := range pol.ExcludeRows {
		if i == 0 {
			q += " WHERE "
		} else {
			q += " AND "
		}
		args = append(args, e.Value)
		q += fmt.Sprintf("%s::text IS DISTINCT FROM $%d", pgx.Identifier{e.Column}.Sanitize(), len(args))
	}
	rows, err := tx.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	defer rows.Close()
	t := &table{name: name, pol: pol, cols: cols}
	for rows.Next() {
		dest := make([]any, len(cols))
		for i, c := range cols {
			switch c.kind {
			case kText, kJSON:
				dest[i] = new(pgtype.Text)
			case kTime:
				dest[i] = new(pgtype.Timestamptz)
			case kInt:
				dest[i] = new(pgtype.Int8)
			case kFloat:
				dest[i] = new(pgtype.Float8)
			case kBool:
				dest[i] = new(pgtype.Bool)
			case kVector:
				dest[i] = new(pgtype.FlatArray[float32])
			case kTextArray:
				dest[i] = new(pgtype.FlatArray[pgtype.Text])
			}
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		rw := make(row, len(cols))
		for i, c := range cols {
			v, err := rawValue(c, dest[i], vectors)
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", name, c.name, err)
			}
			rw[c.name] = v
		}
		t.rows = append(t.rows, rw)
	}
	return t, rows.Err()
}

func rawValue(c column, d any, vectors map[string][]float32) (any, error) {
	switch x := d.(type) {
	case *pgtype.Text:
		if !x.Valid {
			return nil, nil
		}
		if c.kind == kJSON {
			v, err := jcs.Decode([]byte(x.String))
			return jsonValue{v}, err
		}
		return x.String, nil
	case *pgtype.Timestamptz:
		switch {
		case !x.Valid:
			return nil, nil
		case x.InfinityModifier == pgtype.Infinity:
			return infinity("infinity"), nil
		case x.InfinityModifier == pgtype.NegativeInfinity:
			return infinity("-infinity"), nil
		}
		return x.Time.UTC(), nil
	case *pgtype.Int8:
		if !x.Valid {
			return nil, nil
		}
		return x.Int64, nil
	case *pgtype.Float8:
		if !x.Valid {
			return nil, nil
		}
		return x.Float64, nil
	case *pgtype.Bool:
		if !x.Valid {
			return nil, nil
		}
		return x.Bool, nil
	case *pgtype.FlatArray[float32]:
		if *x == nil {
			return nil, nil
		}
		v := []float32(*x)
		dg := VectorDigest(v)
		vectors[dg] = v
		return vectorValue(dg), nil
	case *pgtype.FlatArray[pgtype.Text]:
		if *x == nil {
			return nil, nil
		}
		out := make([]*string, len(*x))
		for i, e := range *x {
			if e.Valid {
				out[i] = &e.String
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("unexpected scan target %T", d)
}

func columns(ctx context.Context, tx pgx.Tx, schema, name string) ([]column, error) {
	rows, err := tx.Query(ctx, `
		SELECT a.attname::text, format_type(a.atttypid, a.atttypmod), t.typname::text
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_type t ON t.oid = a.atttypid
		WHERE n.nspname = $1 AND c.relname = $2 AND a.attnum > 0 AND NOT a.attisdropped
		ORDER BY a.attnum`, schema, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []column
	for rows.Next() {
		var col, typ, typname string
		if err := rows.Scan(&col, &typ, &typname); err != nil {
			return nil, err
		}
		k, err := kindOf(typ, typname)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", name, col, err)
		}
		cols = append(cols, column{name: col, kind: k})
	}
	return cols, rows.Err()
}

func kindOf(typ, typname string) (kind, error) {
	switch {
	case typname == "vector":
		return kVector, nil
	case typ == "timestamp with time zone":
		return kTime, nil
	case typ == "uuid" || typ == "text" || typ == "tsvector" || strings.HasPrefix(typ, "character varying") && !strings.HasSuffix(typ, "[]"):
		return kText, nil
	case typ == "uuid[]" || typ == "text[]" || strings.HasPrefix(typ, "character varying") && strings.HasSuffix(typ, "[]"):
		return kTextArray, nil
	case typ == "integer" || typ == "bigint" || typ == "smallint":
		return kInt, nil
	case typ == "double precision" || typ == "real":
		return kFloat, nil
	case typ == "boolean":
		return kBool, nil
	case typ == "jsonb" || typ == "json":
		return kJSON, nil
	}
	return 0, fmt.Errorf("unsupported column type %q", typ)
}

func checkPolicyColumns(name string, pol *Table, cols []column) error {
	has := func(c string) bool { return slices.ContainsFunc(cols, func(x column) bool { return x.name == c }) }
	var errs []error
	for _, c := range pol.Columns {
		if !has(c) {
			errs = append(errs, fmt.Errorf("%s: multiset column %q does not exist", name, c))
		}
	}
	for _, e := range pol.UnorderedPairs {
		for _, c := range e.Columns {
			if !has(c) {
				errs = append(errs, fmt.Errorf("%s: column %q from tables.yaml does not exist", name, c))
			}
		}
	}
	for _, e := range pol.SumRows {
		for _, c := range e.Columns {
			if !has(c) {
				errs = append(errs, fmt.Errorf("%s: column %q from tables.yaml does not exist", name, c))
			}
		}
	}
	for _, list := range [][]Reasoned{pol.Volatile, pol.FloatTol, pol.Transforms, pol.UnorderedArrays, pol.ExcludeRows, pol.SumRows} {
		for _, e := range list {
			if !has(e.Column) {
				errs = append(errs, fmt.Errorf("%s: column %q from tables.yaml does not exist", name, e.Column))
			}
		}
	}
	return errors.Join(errs...)
}

// Write stores the dump as <dir>/<table>.jsonl, labels.json, groups.json, vectors.jsonl and manifest.json.
func (r *Result) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, lines := range r.Tables {
		if err := writeLines(filepath.Join(dir, name+".jsonl"), lines); err != nil {
			return err
		}
	}
	labels := make(map[string]any, len(r.Labels))
	for k, v := range r.Labels {
		labels[k] = v
	}
	groups := make([]any, len(r.Groups))
	for i, g := range r.Groups {
		groups[i] = toAny(g)
	}
	policies := map[string]any{}
	for name, p := range r.Policies {
		e := map[string]any{"policy": string(p)}
		if lines, ok := r.Tables[name]; ok {
			e["rows"] = json.Number(fmt.Sprint(len(lines)))
		}
		policies[name] = e
	}
	manifest := map[string]any{"schema": r.Schema, "t0": r.T0.Format(time.RFC3339Nano), "tables": policies}
	vecs := make([]string, 0, len(r.Vectors))
	for _, dg := range slices.Sorted(maps.Keys(r.Vectors)) {
		b, err := jcs.Marshal(map[string]any{"vec": dg, "f32le": base64.StdEncoding.EncodeToString(vectorBytes(r.Vectors[dg]))})
		if err != nil {
			return err
		}
		vecs = append(vecs, string(b))
	}
	if err := writeLines(filepath.Join(dir, "vectors.jsonl"), vecs); err != nil {
		return err
	}
	for file, v := range map[string]any{"labels.json": labels, "groups.json": groups, "manifest.json": manifest} {
		b, err := jcs.Marshal(v)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, file), append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeLines(file string, lines []string) error {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return os.WriteFile(file, []byte(b.String()), 0o644)
}

func toAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
