package pg

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// RecallExecMode runs every recall statement as an unnamed statement whose parameter types the
// server infers (Parse without types, Describe, Bind), so each execution is planned with the bound
// bank_id and can use the bank's partial HNSW indexes.
const RecallExecMode = pgx.QueryExecModeDescribeExec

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
