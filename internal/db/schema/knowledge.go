package schema

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

const kbSearchIndex = "idx_kb_passages_search"

var (
	indexUsingRe = regexp.MustCompile(` USING (\w+) `)
	// The lines of a verify diff that say no more than: kb_passages is on another text-search backend.
	kbTextSearchRe = regexp.MustCompile(`^[-+](column\tkb_passages\tsearch_vector|index\t` + kbSearchIndex + `)\t`)
	indexExtension = map[string]string{"hnsw": vectorExt, "vchordrq": "vchord", "diskann": "pgvectorscale"}
)

type querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type kbVectorIndex struct{ Table, Name, Def string }

func (i kbVectorIndex) method() string {
	if m := indexUsingRe.FindStringSubmatch(i.Def); m != nil {
		return m[1]
	}
	return "unknown"
}

func kbVectorIndexes(ctx context.Context, q querier, schema string) ([]kbVectorIndex, error) {
	rows, err := q.Query(ctx, `
            SELECT t.relname, i.relname, pg_get_indexdef(i.oid)
            FROM pg_class t
            JOIN pg_namespace n ON n.oid = t.relnamespace
            JOIN pg_index x ON x.indrelid = t.oid
            JOIN pg_class i ON i.oid = x.indexrelid
            WHERE n.nspname = $1
              AND t.relname IN ('kb_passages', 'kb_passage_vectors')
              AND i.relname LIKE 'idx\_kb%emb%'
            ORDER BY t.oid, i.oid
        `, schema)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[kbVectorIndex])
}

// kbTextSearch is the text-search backend kb_passages is on: "" for no column, no index.
type kbTextSearch struct{ column, index, indexDef string }

func (t kbTextSearch) native() bool { return t.column == "tsvector" && t.index == "gin" }

// indexOnly is a native column whose index is gone.
func (t kbTextSearch) indexOnly() bool { return t.column == "tsvector" && t.index == "" }

func (t kbTextSearch) backend() string {
	switch {
	case t.column == "tsvector":
		return "native"
	case t.column == "bm25vector":
		return "vchord"
	case t.column == "text" && t.index == "pgroonga":
		return "pgroonga"
	case t.column == "text" && strings.Contains(t.indexDef, "key_field"):
		return "pg_search"
	case t.column == "text":
		return "pg_textsearch"
	}
	return "unknown"
}

func readKBTextSearch(ctx context.Context, q querier, schema string) (t kbTextSearch, err error) {
	err = q.QueryRow(ctx, `
            SELECT COALESCE((SELECT udt_name::text FROM information_schema.columns
                WHERE table_schema = $1 AND table_name = 'kb_passages' AND column_name = 'search_vector'), ''),
              COALESCE(x.amname, ''), COALESCE(x.def, '')
            FROM (SELECT) one LEFT JOIN (
                SELECT am.amname::text, pg_get_indexdef(i.oid) AS def
                FROM pg_class i
                JOIN pg_namespace n ON n.oid = i.relnamespace
                JOIN pg_am am ON am.oid = i.relam
                WHERE n.nspname = $1 AND i.relname = $2) x ON true
        `, schema, kbSearchIndex).Scan(&t.column, &t.index, &t.indexDef)
	return t, err
}

func kbRefusal(what, current, target string, tables []string) error {
	return RefError(fmt.Sprintf("Cannot start: knowledge-bank passages are on %s %s, but %s is configured: "+
		"%s. With the server stopped, run `hindsight-admin repair-knowledge-bank --all` with the "+
		"same settings to move them onto %s (nothing is re-embedded), then start the server.",
		what, current, target, strings.Join(tables, ", "), target))
}

// CheckKnowledgeBackends refuses stored knowledge-bank passages under vector indexes or a text search of another
// backend; the indexes of empty tables are left to the store.
func CheckKnowledgeBackends(ctx context.Context, q querier, schema string) error {
	indexes, err := kbVectorIndexes(ctx, q, schema)
	if err != nil {
		return err
	}
	var tables []string
	current, seen := "", map[string]bool{}
	for _, i := range indexes {
		if i.method() == "hnsw" || seen[i.Table] {
			continue
		}
		seen[i.Table] = true
		var n int64
		if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM "+fq.Quote(schema)+"."+i.Table+" WHERE embedding IS NOT NULL").Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if len(tables) == 0 {
			if current = indexExtension[i.method()]; current == "" {
				current = i.method()
			}
		}
		tables = append(tables, fmt.Sprintf("%s(%d rows)", i.Table, n))
	}
	if len(tables) > 0 {
		return kbRefusal("vector extension", current, vectorExt, tables)
	}
	t, err := readKBTextSearch(ctx, q, schema)
	if err != nil || t.native() || t.indexOnly() {
		return err
	}
	var n int64
	if err := q.QueryRow(ctx, "SELECT COUNT(*) FROM "+fq.Quote(schema)+".kb_passages").Scan(&n); err != nil || n == 0 {
		return err
	}
	return kbRefusal("text search", t.backend(), "native", []string{fmt.Sprintf("kb_passages(%d rows)", n)})
}

// kbTextSearchOnly reports a verify error that says no more than what CheckKnowledgeBackends and
// rebuildKBTextSearch handle.
func kbTextSearchOnly(err error) bool {
	var v *VerifyError
	if !errors.As(err, &v) {
		return false
	}
	for _, line := range v.Diff {
		if !kbTextSearchRe.MatchString(line) {
			return false
		}
	}
	return true
}

// rebuildKBTextSearch gives kb_passages the native column, filled as the store writes it, and its index.
func rebuildKBTextSearch(ctx context.Context, tx pgx.Tx, schema string, t kbTextSearch) error {
	table := fq.Quote(schema) + ".kb_passages"
	slog.Info(fmt.Sprintf("Converting %s text search to native", table))
	var steps []string
	if !t.indexOnly() {
		steps = []string{
			"DROP INDEX IF EXISTS " + fq.Quote(schema) + "." + kbSearchIndex,
			"ALTER TABLE " + table + " DROP COLUMN IF EXISTS search_vector",
			"ALTER TABLE " + table + " ADD COLUMN search_vector tsvector",
			"UPDATE " + table + " SET search_vector = to_tsvector('simple', coalesce(text, ''))",
		}
	}
	for _, sql := range append(steps, "CREATE INDEX IF NOT EXISTS "+kbSearchIndex+" ON "+table+" USING gin(search_vector)") {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

// KnowledgeConversion is what ConvertKnowledgeBackends changed, or would change.
type KnowledgeConversion struct {
	DroppedVectorIndexes []string
	TextSearchConverted  bool
	// NoTables is a schema without knowledge-bank tables.
	NoTables bool
}

// ConvertKnowledgeBackends moves the stored passages of schema onto pgvector and the native text search: vector
// indexes of another type are dropped (kbstore.BuildVectorIndexes builds the banks' again) and the text search is
// rebuilt. Nothing is re-embedded.
func ConvertKnowledgeBackends(ctx context.Context, conn *pgx.Conn, schema string, dryRun bool) (*KnowledgeConversion, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables
            WHERE table_schema = $1 AND table_name = 'kb_passages')`, schema).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return &KnowledgeConversion{NoTables: true}, nil
	}
	if !dryRun {
		if err := bootstrapVectorExtension(ctx, conn); err != nil {
			return nil, err
		}
	}
	out := &KnowledgeConversion{}
	indexes, err := kbVectorIndexes(ctx, tx, schema)
	if err != nil {
		return nil, err
	}
	for _, i := range indexes {
		if i.method() == "hnsw" {
			continue
		}
		if !dryRun {
			slog.Info(fmt.Sprintf("Dropping %s on %s.%s: not a pgvector index", i.Name, schema, i.Table))
			if _, err := tx.Exec(ctx, "DROP INDEX IF EXISTS "+fq.Quote(schema)+"."+fq.Quote(i.Name)); err != nil {
				return nil, err
			}
		}
		out.DroppedVectorIndexes = append(out.DroppedVectorIndexes, i.Name)
	}
	t, err := readKBTextSearch(ctx, tx, schema)
	if err != nil {
		return nil, err
	}
	out.TextSearchConverted = !t.native()
	if out.TextSearchConverted && !dryRun {
		if err := rebuildKBTextSearch(ctx, tx, schema, t); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit(ctx)
}

// ensureKnowledgeBackends is the startup's half: it refuses what CheckKnowledgeBackends does and rebuilds the text
// search of an empty table, or an index that is gone.
func ensureKnowledgeBackends(ctx context.Context, conn *pgx.Conn, schema string, textSearchOff bool) error {
	if err := CheckKnowledgeBackends(ctx, conn, schema); err != nil || !textSearchOff {
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	t, err := readKBTextSearch(ctx, tx, schema)
	if err != nil {
		return err
	}
	if err := rebuildKBTextSearch(ctx, tx, schema, t); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
