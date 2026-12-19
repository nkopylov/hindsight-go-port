package schema

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

const (
	hnswMaxDim    = 2000
	migrationsDim = 384
	vectorExt     = "pgvector"
)

// RefError is a startup failure whose text is the reference's exception text, byte for byte.
type RefError string

func (e RefError) Error() string { return string(e) }

// vectorIndexNames are the hnsw/vchordrq/diskann/scann indexes on table.embedding, read from the
// catalog of that one table.
func vectorIndexNames(ctx context.Context, conn *pgx.Conn, schema, table string) ([]string, error) {
	rows, err := conn.Query(ctx, `
            SELECT i.relname
            FROM pg_class t
            JOIN pg_namespace n ON n.oid = t.relnamespace
            JOIN pg_index x ON x.indrelid = t.oid
            JOIN pg_class i ON i.oid = x.indexrelid
            JOIN pg_am am ON am.oid = i.relam
            JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(x.indkey)
            WHERE n.nspname = $1
              AND t.relname = $2
              AND a.attname = 'embedding'
              AND am.amname IN ('hnsw', 'vchordrq', 'diskann', 'scann')
        `, schema, table)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func countEmbedded(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, schema, table string) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, fmt.Sprintf("SELECT COUNT(*) FROM %s.%s WHERE embedding IS NOT NULL", fq.Quote(schema), table)).Scan(&n)
	return n, err
}

func embeddingTypmod(ctx context.Context, conn *pgx.Conn, schema, table string) (*int32, error) {
	var mod *int32
	err := conn.QueryRow(ctx, `
            SELECT atttypmod
            FROM pg_attribute a
            JOIN pg_class c ON a.attrelid = c.oid
            JOIN pg_namespace n ON c.relnamespace = n.oid
            WHERE n.nspname = $1
              AND c.relname = $2
              AND a.attname = 'embedding'
        `, schema, table).Scan(&mod)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return mod, err
}

// ensureEmbeddingDimension retypes the embedding columns of memory_units and mental_models to dim
// when they are empty, refuses when they hold embeddings, and builds a missing mental_models
// HNSW index (memory_units has none: its indexes are per bank).
func ensureEmbeddingDimension(ctx context.Context, conn *pgx.Conn, schema string, dim int) error {
	var exists bool
	if err := conn.QueryRow(ctx, `
                SELECT EXISTS (
                    SELECT 1 FROM information_schema.tables
                    WHERE table_schema = $1 AND table_name = 'memory_units'
                )
            `, schema).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		slog.Debug(fmt.Sprintf("memory_units table does not exist in schema '%s', skipping dimension check", schema))
		return nil
	}
	var ok bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = $1)", "vector").Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return RefError(fmt.Sprintf("Configured vector extension '%s' not found. Install it with: CREATE EXTENSION vector;", vectorExt))
	}
	slog.Info("Using vector extension: " + vectorExt)
	for _, table := range []string{"memory_units", "mental_models"} {
		if err := migrateEmbeddingDimension(ctx, conn, schema, table, dim); err != nil {
			return err
		}
	}
	names, err := vectorIndexNames(ctx, conn, schema, "mental_models")
	if err != nil || len(names) > 0 {
		return err
	}
	return createEmbeddingIndex(ctx, conn, schema, "mental_models", dim)
}

func migrateEmbeddingDimension(ctx context.Context, conn *pgx.Conn, schema, table string, dim int) error {
	cur, err := embeddingTypmod(ctx, conn, schema, table)
	if err != nil {
		return err
	}
	if cur == nil {
		slog.Debug(fmt.Sprintf("No embedding column found on %s, skipping", table))
		return nil
	}
	if int(*cur) == dim {
		slog.Debug(fmt.Sprintf("Embedding dimension OK for %s: %d", table, *cur))
		return nil
	}
	slog.Info(fmt.Sprintf("Embedding dimension mismatch on %s: database has %d, model requires %d", table, *cur, dim))
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	n, err := countEmbedded(ctx, tx, schema, table)
	if err != nil {
		return err
	}
	if n > 0 {
		return RefError(fmt.Sprintf("Cannot change embedding dimension from %d to %d: ", *cur, dim) +
			fmt.Sprintf("%s table contains %d rows with embeddings. ", table, n) +
			"To change dimensions, you must either:\n" +
			fmt.Sprintf("  1. Re-embed all data: DELETE FROM %s.%s; then restart\n", schema, table) +
			fmt.Sprintf("  2. Use a model with %d-dimensional embeddings", *cur))
	}
	slog.Info(fmt.Sprintf("Altering %s.embedding column dimension from %d to %d", table, *cur, dim))
	names, err := vectorIndexNames(ctx, conn, schema, table)
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, err := tx.Exec(ctx, "DROP INDEX IF EXISTS "+fq.Quote(schema)+"."+fq.Quote(name)); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("ALTER TABLE %s.%s ALTER COLUMN embedding TYPE vector(%d)", fq.Quote(schema), table, dim)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if err := createEmbeddingIndex(ctx, conn, schema, table, dim); err != nil {
		return err
	}
	slog.Info(fmt.Sprintf("Successfully changed %s.embedding dimension to %d", table, dim))
	return nil
}

func createEmbeddingIndex(ctx context.Context, conn *pgx.Conn, schema, table string, dim int) error {
	if table == "memory_units" {
		slog.Debug(fmt.Sprintf("Per-bank vector backend (%s); no global vector index on memory_units", vectorExt))
		return nil
	}
	if dim > hnswMaxDim {
		return RefError(fmt.Sprintf("Embedding dimension %d exceeds pgvector HNSW index limit of 2000. ", dim) +
			"Use an embedding model with <= 2000 dimensions, or switch to a vector extension " +
			"that supports higher dimensions (e.g., pgvectorscale/DiskANN or AlloyDB ScaNN).")
	}
	if _, err := conn.Exec(ctx, fmt.Sprintf(`
            CREATE INDEX IF NOT EXISTS idx_%s_embedding_hnsw
            ON %s.%s
            USING hnsw (embedding vector_cosine_ops)
        `, table, fq.Quote(schema), table)); err != nil {
		return err
	}
	slog.Info(fmt.Sprintf("Created hnsw index on %s for %d-dimensional embeddings", table, dim))
	return nil
}

// ensureTextSearch rebuilds a missing native text-search index; verify has already pinned the
// tsvector columns and the definition of any index present.
func ensureTextSearch(ctx context.Context, conn *pgx.Conn, schema string) error {
	missing, err := missingTextSearchIndexes(ctx, conn, schema)
	if err != nil {
		return err
	}
	for _, table := range missing {
		slog.Info(fmt.Sprintf("Text search index missing on %s; rebuilding it", table))
		sql := fmt.Sprintf(`
                CREATE INDEX IF NOT EXISTS idx_%s_text_search
                ON %s.%s
                USING gin(search_vector)
            `, table, fq.Quote(schema), table)
		if table == "session_turns" {
			// create_session_turns_native_index; btree_gin is required at bootstrap (DV-27 b).
			sql = "CREATE INDEX IF NOT EXISTS idx_session_turns_text_search ON " + fq.Quote(schema) +
				".session_turns USING GIN (bank_id, search_vector) WITH (fastupdate = off)"
		}
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
	}
	return nil
}

func missingTextSearchIndexes(ctx context.Context, conn *pgx.Conn, schema string) ([]string, error) {
	var missing []string
	for _, table := range []string{"memory_units", "mental_models", "session_turns"} {
		var found bool
		if err := conn.QueryRow(ctx, `
                    SELECT to_regclass(format('%I.%I', $1::text, $2::text)) IS NULL OR EXISTS (SELECT 1
                    FROM pg_class t
                    JOIN pg_namespace n ON n.oid = t.relnamespace
                    JOIN pg_index x ON x.indrelid = t.oid
                    JOIN pg_class i ON i.oid = x.indexrelid
                    WHERE n.nspname = $1
                      AND t.relname = $2
                      AND i.relname = $3)
                `, schema, table, "idx_"+table+"_text_search").Scan(&found); err != nil {
			return nil, err
		}
		if !found {
			missing = append(missing, table)
		}
	}
	return missing, nil
}

// ReconcileError is a schema that startup without migrations would have to change.
type ReconcileError struct{ Schema, Msg string }

func (e *ReconcileError) Error() string {
	return fmt.Sprintf("schema %q: %s, and HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false forbids the DDL that would fix it", e.Schema, e.Msg)
}

// checkReconciled is the dimension and text-search steps without DDL: anything they would change
// is an error.
func checkReconciled(ctx context.Context, conn *pgx.Conn, schema string, dim int) error {
	for _, table := range []string{"memory_units", "mental_models"} {
		cur, err := embeddingTypmod(ctx, conn, schema, table)
		if err != nil {
			return err
		}
		if cur != nil && int(*cur) != dim {
			return &ReconcileError{schema, fmt.Sprintf("%s.embedding has dimension %d, the model %d", table, *cur, dim)}
		}
	}
	names, err := vectorIndexNames(ctx, conn, schema, "mental_models")
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return &ReconcileError{schema, "mental_models has no vector index"}
	}
	missing, err := missingTextSearchIndexes(ctx, conn, schema)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return &ReconcileError{schema, fmt.Sprintf("text search index missing on %s", missing[0])}
	}
	return nil
}
