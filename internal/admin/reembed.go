package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

// Embedder is the new embedding model.
type Embedder interface {
	Embed(ctx context.Context, texts []string, inputType embeddings.InputType) ([][]float64, error)
	Dimension() int
	ModelID() string
}

// ReembedOptions configures ReembedSchema.
type ReembedOptions struct {
	BatchSize   int
	Concurrency int
	Sleep       time.Duration
	// MinRows is HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS.
	MinRows int
}

// ReembedResult is what one schema's run did.
type ReembedResult struct {
	Schema string
	Status string // "swapped", "already swapped" or "finished"
	Rows   int
}

const (
	nextColumn       = "embedding_next"
	reembedTrigger   = "hindsight_reembed"
	hnswMaxDimension = 2000
	swapLockAttempts = 20
	deadlockDetected = "40P01"
	reembedTodo      = nextColumn + " IS NULL AND embedding IS NOT NULL"
)

type reembedTable struct {
	name string
	keys []string // primary key; a mental model's id is unique only within its bank
	// sources are the columns whose change makes a freshly computed vector stale.
	sources []string
}

var reembedTables = []reembedTable{
	{"memory_units", []string{"id"}, []string{"embedding", "text"}},
	{"mental_models", []string{"bank_id", "id"}, []string{"embedding", "name", "content"}},
}

type reembedder struct {
	c      *tx.Conn
	schema string
	model  Embedder
	o      ReembedOptions
}

func (r *reembedder) table(name string) string { return fq.Quote(r.schema) + "." + fq.Quote(name) }

func (r *reembedder) function(table string) string { return r.table(reembedTrigger + "_" + table) }

func sqlLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (r *reembedder) exec(ctx context.Context, sql string) error {
	_, err := r.c.Exec(ctx, sql)
	return err
}

type reembedColumn struct {
	dim   int
	typ   string
	model *string // the model its vectors are from: the column comment
}

// column is nil when the table has no such column.
func (r *reembedder) column(ctx context.Context, table, column string) (*reembedColumn, error) {
	var c reembedColumn
	err := r.c.QueryRow(ctx, `
        SELECT a.atttypmod, format_type(a.atttypid, a.atttypmod), col_description(a.attrelid, a.attnum) FROM pg_attribute a
        JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = $1 AND c.relname = $2 AND a.attname = $3 AND NOT a.attisdropped
        `, r.schema, table, column).Scan(&c.dim, &c.typ, &c.model)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

// functions counts the trigger functions of a re-embed: those of the fill and those of the guard
// that the swap puts in their place.
func (r *reembedder) functions(ctx context.Context) (fill, guard int, err error) {
	names := make([]string, len(reembedTables))
	for i, t := range reembedTables {
		names[i] = reembedTrigger + "_" + t.name
	}
	err = r.c.QueryRow(ctx, `
        SELECT count(*) FILTER (WHERE strpos(p.prosrc, $3) = 0), count(*) FILTER (WHERE strpos(p.prosrc, $3) > 0)
        FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = $1 AND p.proname = ANY($2::text[])
        `, r.schema, names, dimension.Setting).Scan(&fill, &guard)
	return fill, guard, err
}

func (r *reembedder) installFunction(ctx context.Context, table, body string) error {
	return r.exec(ctx, "CREATE OR REPLACE FUNCTION "+r.function(table)+"() RETURNS trigger LANGUAGE plpgsql AS $hs$\n"+
		"BEGIN\n"+body+"\nRETURN NEW;\nEND\n$hs$")
}

func fillBody(t reembedTable) string {
	changed := make([]string, len(t.sources))
	for i, col := range t.sources {
		changed[i] = "NEW." + col + " IS DISTINCT FROM OLD." + col
	}
	return "IF TG_OP = 'UPDATE' AND (" + strings.Join(changed, " OR ") + ") THEN NEW." + nextColumn + " := NULL; END IF;"
}

func guardBody(modelID string) string {
	literal := sqlLiteral(modelID)
	return "IF current_setting('" + dimension.Setting + "', true) IS DISTINCT FROM " + literal + "\n" +
		"   AND ((TG_OP = 'INSERT' AND NEW.embedding IS NOT NULL)\n" +
		"        OR (TG_OP = 'UPDATE' AND NEW.embedding IS DISTINCT FROM OLD.embedding)) THEN\n" +
		"  RAISE EXCEPTION USING MESSAGE = 'hindsight re-embed: writes are shed until this server runs embedding model ' || " +
		literal + ", ERRCODE = 'HS503';\n" +
		"END IF;"
}

// createIndex builds the index CONCURRENTLY, replacing an invalid one an interrupted run left.
func (r *reembedder) createIndex(ctx context.Context, name, definition string) error {
	var valid bool
	err := r.c.QueryRow(ctx, `
        SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2
        `, r.schema, name).Scan(&valid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case valid:
		return nil
	default:
		if err := r.exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+r.table(name)); err != nil {
			return err
		}
	}
	return r.exec(ctx, "CREATE INDEX CONCURRENTLY "+fq.Quote(name)+" ON "+definition)
}

// prepare gives the table its new column, the trigger that clears it when a row changes and the
// index of the rows still to do, and drops the old vector indexes.
func (r *reembedder) prepare(ctx context.Context, t reembedTable) error {
	table := r.table(t.name)
	// In one transaction: a trigger without its column fails every write, and a filled column
	// without its trigger keeps vectors of text that has changed.
	err := r.c.Transaction(ctx, func(ctx context.Context) error {
		next, err := r.column(ctx, t.name, nextColumn)
		if err != nil {
			return err
		}
		if next != nil && (next.dim != r.model.Dimension() || next.model == nil || *next.model != r.model.ModelID()) {
			if err := r.exec(ctx, "ALTER TABLE "+table+" DROP COLUMN "+nextColumn); err != nil {
				return err
			}
			next = nil
		}
		if next == nil {
			if err := r.exec(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s vector(%d)", table, nextColumn, r.model.Dimension())); err != nil {
				return err
			}
			// On the column, so that the rename at the swap carries it to embedding.
			if err := r.exec(ctx, "COMMENT ON COLUMN "+table+"."+fq.Quote(nextColumn)+" IS "+sqlLiteral(r.model.ModelID())); err != nil {
				return err
			}
		}
		if err := r.installFunction(ctx, t.name, fillBody(t)); err != nil {
			return err
		}
		if err := r.exec(ctx, "DROP TRIGGER IF EXISTS "+reembedTrigger+" ON "+table); err != nil {
			return err
		}
		return r.exec(ctx, "CREATE TRIGGER "+reembedTrigger+" BEFORE INSERT OR UPDATE ON "+table+
			" FOR EACH ROW EXECUTE FUNCTION "+r.function(t.name)+"()")
	})
	if err != nil {
		return err
	}
	indexes, err := queryStrings(ctx, r.c, `
        SELECT DISTINCT c.relname FROM pg_index i
        JOIN pg_class c ON c.oid = i.indexrelid
        JOIN pg_class t ON t.oid = i.indrelid
        JOIN pg_namespace n ON n.oid = t.relnamespace
        JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(i.indkey)
        WHERE n.nspname = $1 AND t.relname = $2 AND a.attname = 'embedding'
        `, r.schema, t.name)
	if err != nil {
		return err
	}
	for _, name := range indexes {
		if err := r.exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+r.table(name)); err != nil {
			return err
		}
	}
	// Its predicate names embedding, so it goes with that column at the swap.
	return r.createIndex(ctx, reembedTrigger+"_todo_"+t.name, table+" ("+strings.Join(t.keys, ", ")+") WHERE "+reembedTodo)
}

type reembedRow struct {
	keys    []string
	version string // xmin when read
	text    string
}

func utcZoned(t *time.Time) *pyiso.Zoned {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &pyiso.Zoned{DateTime: pyiso.DateTime{Year: u.Year(), Month: int(u.Month()), Day: u.Day(), Hour: u.Hour(),
		Minute: u.Minute(), Second: u.Second(), Microsecond: u.Nanosecond() / 1000, Aware: true}}
}

// factEmbeddingText is the text the write paths embed for a memory unit: an observation's text
// alone, a fact's with its dates and entity names.
func factEmbeddingText(factType, text string, entities []string, start, end, mentioned *time.Time) string {
	if factType == "observation" {
		return text
	}
	return embed.AugmentText(extract.ExtractedFact{FactText: text, FactType: factType, Entities: entities,
		OccurredStart: utcZoned(start), OccurredEnd: utcZoned(end), MentionedAt: utcZoned(mentioned)})
}

// todo is the next batch of rows still to embed, paged on the primary key.
func (r *reembedder) todo(ctx context.Context, t reembedTable, keyTypes, after []string) ([]reembedRow, error) {
	cols, texts := make([]string, len(t.keys)), make([]string, len(t.keys))
	for i, k := range t.keys {
		cols[i] = "x." + k
		texts[i] = "x." + k + "::text"
	}
	args := []any{r.o.BatchSize}
	cursor := ""
	if after != nil {
		params := make([]string, len(after))
		for i, k := range after {
			args = append(args, k)
			params[i] = fmt.Sprintf("$%d::text::%s", i+2, keyTypes[i])
		}
		cursor = " AND (" + strings.Join(cols, ", ") + ") > (" + strings.Join(params, ", ") + ")"
	}
	key := "ARRAY[" + strings.Join(texts, ", ") + "], x.xmin::text"
	where := " FROM " + r.table(t.name) + " x WHERE " + reembedTodo + cursor + " ORDER BY " + strings.Join(cols, ", ") + " LIMIT $1"
	mentalModels := t.name == "mental_models"
	sql := "SELECT " + key + ", COALESCE(x.name, '') || ' ' || COALESCE(x.content, '')" + where
	if !mentalModels {
		sql = "SELECT " + key + ", x.fact_type, x.text, x.occurred_start, x.occurred_end, x.mentioned_at, " +
			"ARRAY(SELECT e.canonical_name FROM " + r.table("unit_entities") + " ue " +
			"JOIN " + r.table("entities") + " e ON e.id = ue.entity_id WHERE ue.unit_id = x.id)" + where
	}
	rows, err := r.c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (out reembedRow, err error) {
		if mentalModels {
			return out, row.Scan(&out.keys, &out.version, &out.text)
		}
		var factType, text string
		var start, end, mentioned *time.Time
		var entities []string
		if err := row.Scan(&out.keys, &out.version, &factType, &text, &start, &end, &mentioned, &entities); err != nil {
			return out, err
		}
		out.text = factEmbeddingText(factType, text, entities, start, end, mentioned)
		return out, nil
	})
}

func vectorText(v []float64) string {
	b := []byte{'['}
	for i, x := range v {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendFloat(b, x, 'g', -1, 64)
	}
	return string(append(b, ']'))
}

// fillPass walks once over the rows still to embed and returns how many it read. Up to
// Concurrency batches are at the model at once; the database work stays on the one connection.
func (r *reembedder) fillPass(ctx context.Context, t reembedTable, sleep time.Duration) (int, error) {
	n := len(t.keys)
	keyTypes, arrays, names, match := make([]string, n), make([]string, n), make([]string, n), make([]string, n)
	for i, k := range t.keys {
		col, err := r.column(ctx, t.name, k)
		if err != nil {
			return 0, err
		}
		if col == nil {
			return 0, fmt.Errorf("%s has no column %s", r.table(t.name), k)
		}
		keyTypes[i] = col.typ
		arrays[i] = fmt.Sprintf("$%d::text[]::%s[]", i+1, col.typ)
		names[i] = fmt.Sprintf("k%d", i)
		match[i] = fmt.Sprintf("x.%s = v.k%d", k, i)
	}
	// A row rewritten since it was read keeps a NULL and is embedded by a later pass.
	update := fmt.Sprintf("UPDATE %s x SET %s = v.e::vector FROM unnest(%s, $%d::text[], $%d::text[]) AS v(%s, version, e) "+
		"WHERE %s AND x.xmin::text = v.version", r.table(t.name), nextColumn, strings.Join(arrays, ", "), n+1, n+2,
		strings.Join(names, ", "), strings.Join(match, " AND "))

	// Only the model calls end with the first failure: a cancelled statement would close the connection.
	group, modelCtx := errgroup.WithContext(ctx)
	group.SetLimit(r.o.Concurrency)
	var mu sync.Mutex
	write := func(rows []reembedRow) error {
		if err := modelCtx.Err(); err != nil {
			return err
		}
		texts := make([]string, len(rows))
		for i, row := range rows {
			texts[i] = row.text
		}
		vectors, err := r.model.Embed(modelCtx, texts, embeddings.Document)
		if err != nil {
			return err
		}
		args := make([]any, n+2)
		for i := range n {
			col := make([]string, len(rows))
			for j, row := range rows {
				col[j] = row.keys[i]
			}
			args[i] = col
		}
		versions, values := make([]string, len(rows)), make([]string, len(rows))
		for i, row := range rows {
			versions[i], values[i] = row.version, vectorText(vectors[i])
		}
		args[n], args[n+1] = versions, values
		mu.Lock()
		_, err = r.c.Exec(ctx, update, args...)
		mu.Unlock()
		if err != nil || sleep <= 0 {
			return err
		}
		select {
		case <-modelCtx.Done():
			return modelCtx.Err()
		case <-time.After(sleep):
			return nil
		}
	}
	done := 0
	var after []string
	var readErr error
	for modelCtx.Err() == nil {
		mu.Lock()
		rows, err := r.todo(ctx, t, keyTypes, after)
		mu.Unlock()
		if err != nil {
			readErr = err
			break
		}
		if len(rows) == 0 {
			break
		}
		done += len(rows)
		after = rows[len(rows)-1].keys
		group.Go(func() error { return write(rows) })
	}
	if err := group.Wait(); err != nil {
		return done, err
	}
	if readErr != nil {
		return done, readErr
	}
	return done, ctx.Err()
}

func (r *reembedder) reconcileBankIndexes(ctx context.Context, column string) error {
	ids, err := bankIDs(ctx, r.c, r.schema)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := dbschema.ReconcileBankVectorIndexes(ctx, r.c, r.schema, id, column, r.o.MinRows, false); err != nil {
			return err
		}
	}
	return nil
}

func sqlState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// swap embeds the last rows and makes embedding_next the embedding column, with writers locked out
// and readers let through. The lock is retried rather than waited for: a long transaction ahead of
// it would park every later query behind it.
func (r *reembedder) swap(ctx context.Context) (int, error) {
	tables := make([]string, len(reembedTables))
	for i, t := range reembedTables {
		tables[i] = r.table(t.name)
	}
	for attempt := 1; attempt <= swapLockAttempts; attempt++ {
		done := 0
		err := r.c.Transaction(ctx, func(ctx context.Context) error {
			if err := r.exec(ctx, "SET LOCAL lock_timeout = '5s'"); err != nil {
				return err
			}
			if err := r.exec(ctx, "LOCK TABLE "+strings.Join(tables, ", ")+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
				return err
			}
			for _, t := range reembedTables {
				n, err := r.fillPass(ctx, t, 0)
				if err != nil {
					return err
				}
				done += n
			}
			for i, t := range reembedTables {
				if err := r.exec(ctx, "ALTER TABLE "+tables[i]+" DROP COLUMN embedding"); err != nil {
					return err
				}
				if err := r.exec(ctx, "ALTER TABLE "+tables[i]+" RENAME COLUMN "+nextColumn+" TO embedding"); err != nil {
					return err
				}
				if err := r.installFunction(ctx, t.name, guardBody(r.model.ModelID())); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			return done, nil
		}
		if s := sqlState(err); s != lockNotAvailable && s != deadlockDetected {
			return 0, err
		}
		slog.WarnContext(ctx, fmt.Sprintf("%s: swap lock not taken (attempt %d): %v", r.schema, attempt, err))
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(min(attempt, 10)) * time.Second):
		}
	}
	return 0, fmt.Errorf("%s: could not take the swap lock after %d attempts; re-run", r.schema, swapLockAttempts)
}

// settle rebuilds the indexes of banks created during the fill, which went with the old column.
func (r *reembedder) settle(ctx context.Context) error {
	if err := r.reconcileBankIndexes(ctx, "embedding"); err != nil {
		return err
	}
	return r.exec(ctx, "ANALYZE "+r.table("memory_units")+", "+r.table("mental_models"))
}

// ReembedSchema moves the schema's vectors to the model while servers keep running: it fills a
// second column in small batches, indexes it and swaps it in under a short write lock, leaving a
// trigger that refuses vectors of any other model until FinishReembed. A repeated call continues
// where an interrupted one stopped. conn must not be in a transaction.
func ReembedSchema(ctx context.Context, conn *pgx.Conn, schema string, model Embedder, o ReembedOptions) (*ReembedResult, error) {
	r := &reembedder{c: tx.New(conn, 0), schema: schema, model: model, o: o}
	next, err := r.column(ctx, "memory_units", nextColumn)
	if err != nil {
		return nil, err
	}
	_, guard, err := r.functions(ctx)
	if err != nil {
		return nil, err
	}
	if next == nil && guard > 0 {
		cur, err := r.column(ctx, "memory_units", "embedding")
		if err != nil {
			return nil, err
		}
		if cur != nil && cur.model != nil && *cur.model != model.ModelID() {
			return nil, fmt.Errorf("%s: already swapped to %s, but this run's model is %s. "+ //nolint:staticcheck // ST1005: Python's text
				"To move to this model, run `reembed --finish` first, then re-run.", schema, *cur.model, model.ModelID())
		}
		// The run that swapped may have been stopped before this.
		if err := r.settle(ctx); err != nil {
			return nil, err
		}
		return &ReembedResult{Schema: schema, Status: "already swapped"}, nil
	}
	if model.Dimension() > hnswMaxDimension {
		return nil, fmt.Errorf("pgvector HNSW indexes stop at %d dimensions; the new model has %d", hnswMaxDimension, model.Dimension())
	}
	for _, t := range reembedTables {
		if err := r.prepare(ctx, t); err != nil {
			return nil, err
		}
	}
	done := 0
	for _, t := range reembedTables {
		for {
			// Rows changed during a pass are due again; what is left at the end is the swap's.
			n, err := r.fillPass(ctx, t, o.Sleep)
			if err != nil {
				return nil, err
			}
			done += n
			slog.InfoContext(ctx, fmt.Sprintf("%s.%s: embedded %d rows", schema, t.name, n))
			if n < o.BatchSize {
				break
			}
		}
	}
	if err := r.createIndex(ctx, "idx_mental_models_embedding_hnsw", r.table("mental_models")+
		" USING hnsw ("+nextColumn+" vector_cosine_ops)"); err != nil {
		return nil, err
	}
	if err := r.reconcileBankIndexes(ctx, nextColumn); err != nil {
		return nil, err
	}
	n, err := r.swap(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.settle(ctx); err != nil {
		return nil, err
	}
	return &ReembedResult{Schema: schema, Status: "swapped", Rows: done + n}, nil
}

// FinishReembed removes the write guard, once every server runs the new model.
func FinishReembed(ctx context.Context, conn *pgx.Conn, schema string) (*ReembedResult, error) {
	r := &reembedder{c: tx.New(conn, 0), schema: schema}
	next, err := r.column(ctx, "memory_units", nextColumn)
	if err != nil {
		return nil, err
	}
	fill, _, err := r.functions(ctx)
	if err != nil {
		return nil, err
	}
	if next != nil || fill > 0 {
		return nil, fmt.Errorf("%s: the re-embed has not swapped yet; run reembed without --finish first", schema)
	}
	for _, t := range reembedTables {
		if err := r.exec(ctx, "DROP TRIGGER IF EXISTS "+reembedTrigger+" ON "+r.table(t.name)); err != nil {
			return nil, err
		}
		if err := r.exec(ctx, "DROP FUNCTION IF EXISTS "+r.function(t.name)+"()"); err != nil {
			return nil, err
		}
	}
	return &ReembedResult{Schema: schema, Status: "finished"}, nil
}
