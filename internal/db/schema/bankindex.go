package schema

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

const (
	indexLockBudget   = 300 * time.Second
	indexBackoffStart = 100 * time.Millisecond
	indexBackoffMax   = 2 * time.Second
	hnswUsing         = "USING hnsw (embedding vector_cosine_ops)"
)

// bankIndexFactTypes are the fact types with a per-bank index, in creation order, and the
// 4-character suffix of each index name.
var bankIndexFactTypes = []struct{ factType, suffix string }{
	{"world", "worl"},
	{"experience", "expr"},
	{"observation", "obsv"},
}

// PerBankIndexesEager reports whether a bank gets its HNSW indexes when it is created
// (HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS = 0); otherwise none are built (DV-09).
func PerBankIndexesEager(minRows int) bool { return minRows == 0 }

// BankIndexName is the per-bank index of a fact-type suffix: the first 16 hex digits of the
// bank's internal_id.
func BankIndexName(suffix, internalID string) string {
	uid := strings.ReplaceAll(internalID, "-", "")
	if len(uid) > 16 {
		uid = uid[:16]
	}
	return "idx_mu_emb_" + suffix + "_" + uid
}

var (
	indexDDLMu    sync.Mutex
	indexDDLLocks = map[string]*sync.Mutex{}
)

// indexDDLLock serialises this process's per-bank index DDL on one table: concurrent index DDL on
// one relation deadlocks by design.
func indexDDLLock(table string) *sync.Mutex {
	indexDDLMu.Lock()
	defer indexDDLMu.Unlock()
	m, ok := indexDDLLocks[table]
	if !ok {
		m = &sync.Mutex{}
		indexDDLLocks[table] = m
	}
	return m
}

// CreateBankVectorIndexes builds the three partial HNSW indexes of a new bank inside c's open
// transaction; the caller retries the whole transaction on a deadlock.
func CreateBankVectorIndexes(ctx context.Context, c *tx.Conn, schema, bankID, internalID string) error {
	table := fq.Quote(schema) + ".memory_units"
	escaped := strings.ReplaceAll(bankID, "'", "''")
	mu := indexDDLLock(table)
	mu.Lock()
	defer mu.Unlock()
	for _, ft := range bankIndexFactTypes {
		ddl := "CREATE INDEX IF NOT EXISTS " + BankIndexName(ft.suffix, internalID) + " " +
			"ON " + table + " " + hnswUsing + " " +
			"WHERE fact_type = '" + ft.factType + "' AND bank_id = '" + escaped + "'"
		if err := createIndexWithoutQueueing(ctx, c, ddl); err != nil {
			return err
		}
	}
	return nil
}

// Execer runs one statement outside a transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// DropBankVectorIndexes drops a deleted bank's indexes CONCURRENTLY, so c must not be in a
// transaction; the caller retries on a deadlock.
func DropBankVectorIndexes(ctx context.Context, c Execer, schema, internalID string) error {
	mu := indexDDLLock(fq.Quote(schema) + ".memory_units")
	mu.Lock()
	defer mu.Unlock()
	for _, ft := range bankIndexFactTypes {
		if _, err := c.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+fq.Quote(schema)+"."+BankIndexName(ft.suffix, internalID)); err != nil {
			return err
		}
	}
	return nil
}

// createIndexWithoutQueueing runs a CREATE INDEX on a shared table in a savepoint that waits for
// its lock at most twice deadlock_timeout, backing off between attempts so writers get through.
func createIndexWithoutQueueing(ctx context.Context, c *tx.Conn, ddl string) error {
	start := clock.MonoNow()
	delay := indexBackoffStart
	for {
		err := c.Transaction(ctx, func(ctx context.Context) error {
			var previous string
			if err := c.QueryRow(ctx, "SELECT current_setting('lock_timeout')").Scan(&previous); err != nil {
				return err
			}
			if _, err := c.Exec(ctx, "SELECT set_config('lock_timeout', (setting::int * 2)::text, true)"+
				" FROM pg_settings WHERE name = 'deadlock_timeout'"); err != nil {
				return err
			}
			if _, err := c.Exec(ctx, ddl); err != nil {
				return err
			}
			_, err := c.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", previous)
			return err
		})
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "55P03" || clock.Since(start) >= indexLockBudget {
			return err
		}
		if err := sleep(ctx, delay); err != nil {
			return err
		}
		delay = min(delay*2, indexBackoffMax)
	}
}
