// Package kbstore keeps the documents and passages of knowledge banks in Postgres
// (hindsight_api/knowledge/store.py, PostgresKnowledgeStore): kb_documents, kb_passages and
// kb_passage_vectors with one pgvector HNSW index per bank. Both servers write the same rows and
// the same index names and definitions.
package kbstore

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

const (
	vectorIndexMax  = 2000
	halfvecIndexMax = 4000

	// Sentence vectors, written by older versions, only rescore: they stay out of the index.
	candidateRoles = "role NOT IN ('sentence')"
)

// vectorTables are the tables with a vector index per bank, the start of its name and the index
// a backend with one index per table would have.
var vectorTables = []struct{ name, bankPrefix, tableIndex string }{
	{"kb_passages", "idx_kbp_emb_", "idx_kb_passages_embedding"},
	{"kb_passage_vectors", "idx_kbv_emb_", "idx_kb_passage_vectors_embedding"},
}

// Store is kb.Store on Postgres, for pgvector and the native text search.
type Store struct {
	pool        *pool.Pool
	names       fq.Names
	slowAcquire time.Duration

	mu        sync.Mutex
	ready     map[string]int
	dimension int
}

var _ kb.Store = (*Store)(nil)

// New returns the store on p; slowAcquire is the wait for a connection that is worth a warning.
func New(p *pool.Pool, names fq.Names, slowAcquire time.Duration) *Store {
	return &Store{pool: p, names: names, slowAcquire: slowAcquire, ready: map[string]int{}}
}

func (s *Store) table(ctx context.Context, name string) string { return s.names.Table(ctx, name) }

func (s *Store) with(ctx context.Context, fn func(c *pool.Conn) error) error {
	c, err := s.pool.AcquireWithRetry(ctx, s.slowAcquire)
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c)
}

func (s *Store) transaction(ctx context.Context, fn func(ctx context.Context, c *tx.Conn) error) error {
	return s.with(ctx, func(c *pool.Conn) error {
		return c.Transaction(ctx, func(ctx context.Context) error { return fn(ctx, c.Conn) })
	})
}

func (s *Store) dim() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dimension
}

// EnsureReady pins the vector columns of ctx's schema to dimension and gives every knowledge bank
// its indexes, once per process and schema.
func (s *Store) EnsureReady(ctx context.Context, dimension int) error {
	name := s.names.Schema(ctx)
	s.mu.Lock()
	ready := s.ready[name] == dimension && dimension != 0
	if !ready {
		s.dimension = dimension
	}
	s.mu.Unlock()
	if ready {
		return nil
	}
	err := s.with(ctx, func(c *pool.Conn) error {
		for _, t := range vectorTables {
			err := c.Transaction(ctx, func(ctx context.Context) error {
				return s.pinDimension(ctx, c.Conn, name, t.name, t.bankPrefix, t.tableIndex, dimension)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.ready[name] = dimension
	s.mu.Unlock()
	return nil
}

func (s *Store) pinDimension(ctx context.Context, c *tx.Conn, schemaName, name, bankPrefix, tableIndex string, dimension int) error {
	table := s.table(ctx, name)
	// The table lock serializes a concurrent first use of either server, per schema.
	if _, err := c.Exec(ctx, "LOCK TABLE "+table+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	current, err := storedDimension(ctx, c, schemaName, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s is missing in schema %s; migrations have not run", name, schemaName)
	}
	if err != nil {
		return err
	}
	if current != dimension {
		var rows int64
		if err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+table).Scan(&rows); err != nil {
			return err
		}
		if rows > 0 {
			return fmt.Errorf("Knowledge banks hold %d passages embedded at %d dimensions, but the "+ //nolint:staticcheck // Hindsight's own text
				"configured knowledge embedder makes %d. Use a model with %d "+
				"dimensions (HINDSIGHT_API_KB_EMBEDDINGS_DIMENSIONS) or delete the knowledge "+
				"banks and write them again.", rows, current, dimension, current)
		}
		stale, err := queryStrings(ctx, c, "SELECT indexname FROM pg_indexes WHERE schemaname = $1 AND tablename = $2 AND indexname LIKE $3",
			schemaName, name, bankPrefix+"%")
		if err != nil {
			return err
		}
		for _, index := range stale {
			if _, err := c.Exec(ctx, "DROP INDEX IF EXISTS "+s.table(ctx, index)); err != nil {
				return err
			}
		}
		if _, err := c.Exec(ctx, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN embedding TYPE vector(%d)", table, dimension)); err != nil {
			return err
		}
	}
	return s.reconcileIndexes(ctx, c, schemaName, name, bankPrefix, tableIndex, dimension)
}

// reconcileIndexes drops vector indexes of another type and builds the one each knowledge bank is
// missing.
func (s *Store) reconcileIndexes(ctx context.Context, c *tx.Conn, schemaName, name, bankPrefix, tableIndex string, dimension int) error {
	rows, err := c.Query(ctx, "SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = $1 AND tablename = $2 "+
		"AND (indexname LIKE $3 OR indexname = $4)", schemaName, name, bankPrefix+"%", tableIndex)
	if err != nil {
		return err
	}
	type index struct{ Name, Def string }
	indexes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[index])
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, i := range indexes {
		if strings.Contains(i.Def, " USING hnsw ") && i.Name != tableIndex {
			kept[i.Name] = true
			continue
		}
		slog.Info("Dropping knowledge vector index " + i.Name + ": not a pgvector index")
		if _, err := c.Exec(ctx, "DROP INDEX IF EXISTS "+s.table(ctx, i.Name)); err != nil {
			return err
		}
	}
	if indexUsing(dimension) == "" {
		return nil
	}
	banks, err := queryStrings(ctx, c, "SELECT bank_id FROM "+s.table(ctx, "banks")+" WHERE kind = 'knowledge'")
	if err != nil {
		return err
	}
	for _, bankID := range banks {
		if !kept[bankIndex(bankPrefix, bankID)] {
			if err := s.createBankIndex(ctx, c, name, bankPrefix, bankID, dimension); err != nil {
				return err
			}
		}
	}
	return nil
}

// BuildVectorIndexes gives every knowledge bank of the schema its missing vector indexes now, which the first use of
// knowledge banks would otherwise do under a table lock. A table that never held a vector has nothing to build.
func BuildVectorIndexes(ctx context.Context, conn *pgx.Conn, schemaName string) error {
	s, c := &Store{names: fq.Names{Configured: schemaName}}, tx.New(conn, 0)
	for _, t := range vectorTables {
		dimension, err := storedDimension(ctx, c, schemaName, t.name)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && dimension < 1 {
			continue
		}
		if err != nil {
			return err
		}
		if err := c.Transaction(ctx, func(ctx context.Context) error {
			return s.reconcileIndexes(ctx, c, schemaName, t.name, t.bankPrefix, t.tableIndex, dimension)
		}); err != nil {
			return err
		}
	}
	return nil
}

// storedDimension is the size of the table's vector column, -1 before the first vector.
func storedDimension(ctx context.Context, c *tx.Conn, schemaName, name string) (dimension int, err error) {
	err = c.QueryRow(ctx, `SELECT a.atttypmod FROM pg_attribute a
        JOIN pg_class c ON a.attrelid = c.oid JOIN pg_namespace n ON c.relnamespace = n.oid
        WHERE n.nspname = $1 AND c.relname = $2 AND a.attname = 'embedding'`, schemaName, name).Scan(&dimension)
	return dimension, err
}

// bankIndex hashes the bank id, which may be longer than a name or hold any character.
func bankIndex(prefix, bankID string) string {
	sum := md5.Sum([]byte(bankID))
	return prefix + hex.EncodeToString(sum[:])[:16]
}

func indexUsing(dimension int) string {
	switch {
	case dimension <= vectorIndexMax:
		return "hnsw (embedding vector_cosine_ops)"
	case dimension <= halfvecIndexMax:
		return fmt.Sprintf("hnsw ((embedding::halfvec(%d)) halfvec_cosine_ops)", dimension)
	}
	slog.Warn(fmt.Sprintf("Knowledge passages at %d dims cannot be indexed; search scans", dimension))
	return ""
}

func (s *Store) createBankIndex(ctx context.Context, c *tx.Conn, name, bankPrefix, bankID string, dimension int) error {
	using := indexUsing(dimension)
	if using == "" {
		return nil
	}
	predicate := "bank_id = '" + strings.ReplaceAll(bankID, "'", "''") + "'"
	if name == "kb_passage_vectors" {
		predicate += " AND " + candidateRoles
	}
	return schema.CreateIndexWithoutQueueing(ctx, c, "CREATE INDEX IF NOT EXISTS "+bankIndex(bankPrefix, bankID)+
		" ON "+s.table(ctx, name)+" USING "+using+" WHERE "+predicate)
}

// BankCreated builds the bank's vector indexes.
func (s *Store) BankCreated(ctx context.Context, bankID string) error {
	dimension := s.dim()
	return s.with(ctx, func(c *pool.Conn) error {
		for _, t := range vectorTables {
			if err := s.createBankIndex(ctx, c.Conn, t.name, t.bankPrefix, bankID, dimension); err != nil {
				return err
			}
		}
		return nil
	})
}

// BankDeleted drops the bank's vector indexes without locking the shared tables.
func (s *Store) BankDeleted(ctx context.Context, bankID string) error {
	return s.with(ctx, func(c *pool.Conn) error {
		for _, t := range vectorTables {
			if _, err := c.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+s.table(ctx, bankIndex(t.bankPrefix, bankID))); err != nil {
				return err
			}
		}
		return nil
	})
}

// distance is the cosine distance of alias.embedding to placeholder, written as the index has it.
func distance(dimension int, placeholder, alias string) string {
	if vectorIndexMax < dimension && dimension <= halfvecIndexMax {
		return fmt.Sprintf("(%s.embedding::halfvec(%d) <=> %s::halfvec(%d))", alias, dimension, placeholder, dimension)
	}
	return fmt.Sprintf("(%s.embedding <=> %s::vector)", alias, placeholder)
}

func queryStrings(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
