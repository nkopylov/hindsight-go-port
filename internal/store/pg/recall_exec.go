package pg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// RecallExecMode runs every recall statement as an unnamed statement whose parameter types the
// server infers, so each execution is planned with the bound bank_id and can use the bank's partial
// HNSW indexes. The inferred types are kept per connection: a repeated statement is one round trip.
const RecallExecMode = pgx.QueryExecModeCacheDescribe

// queryRecall runs one recall statement in RecallExecMode.
func queryRecall(ctx context.Context, c *tx.Conn, st Statement) (pgx.Rows, error) {
	return c.Query(ctx, st.SQL, append([]any{RecallExecMode}, st.Args...)...)
}

// fetchRecall runs one recall statement and returns its rows as asyncpg would.
func fetchRecall(ctx context.Context, c *tx.Conn, st Statement) ([]Record, error) {
	rows, err := queryRecall(ctx, c, st)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

// fetchPrepared is fetchRecall for a statement that is planned well without its values: rows found by id or by the text index.
func fetchPrepared(ctx context.Context, c *tx.Conn, st Statement) ([]Record, error) {
	rows, err := c.Prepared(RecallExecMode).Query(ctx, st.SQL, st.Args...)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}
