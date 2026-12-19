package queue

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Row is one claimed async_operations row; TaskPayload is the jsonb text.
type Row struct {
	OperationID      uuid.UUID
	OperationType    string
	TaskPayload      string
	RetryCount       int
	SerializationKey *string
	BankID           string
	CreatedAt        time.Time
	tier             int
}

// Reservation is one operation type's reserved pool; the claim visits them in order.
type Reservation struct {
	Type  string
	Limit int
}

// Allow restricts a claim to rows of the listed operation types whose task payload has none of
// the listed top-level keys; a nil *Allow claims every row.
type Allow struct {
	OperationTypes     []string
	WithoutPayloadKeys []string
}

func (a *Allow) admits(opType string) bool {
	return a == nil || slices.Contains(a.OperationTypes, opType)
}

func (a *Allow) sql() string {
	if a == nil {
		return ""
	}
	if len(a.OperationTypes) == 0 {
		return " AND false"
	}
	types := make([]string, len(a.OperationTypes))
	for i, t := range a.OperationTypes {
		types[i] = literal(t)
	}
	s := " AND o.operation_type IN (" + strings.Join(types, ", ") + ")"
	for _, k := range a.WithoutPayloadKeys {
		s += " AND NOT (o.task_payload ? " + literal(k) + ")"
	}
	return s
}

func literal(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Claimed is one claim's rows, rotation row first, and where the bank rotation got to: the bank
// it served, or "" when the round is over.
type Claimed struct {
	Rows           []Row
	NextBankCursor string
}

const claimColumns = `SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count, o.serialization_key, o.bank_id, o.created_at`

func scanRows(ctx context.Context, c querier, withTier bool, sql string, args ...any) ([]Row, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		var retry *int
		dest := []any{&r.OperationID, &r.OperationType, &r.TaskPayload, &retry, &r.SerializationKey, &r.BankID, &r.CreatedAt}
		if withTier {
			dest = append(dest, &r.tier)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if retry != nil {
			r.RetryCount = *retry
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func placeholder(i int) string { return "$" + strconv.Itoa(i) }

// ClaimTasks claims, in the caller's transaction, up to each reserved pool's limit of its type and
// then up to sharedLimit from the shared pool (one row for the bank after bankCursor, the rest
// oldest first, then consolidations), and marks them processing for workerID; allow narrows every
// part of the claim.
func ClaimTasks(ctx context.Context, c *tx.Conn, table, workerID string, reserved []Reservation, sharedLimit int,
	bankCursor string, priority config.BankPriority, allow *Allow) (Claimed, error) {
	return claimTasks(ctx, c, table, workerID, reserved, sharedLimit, bankCursor, priority, allow)
}

func claimTasks(ctx context.Context, c querier, table, workerID string, reserved []Reservation, sharedLimit int,
	bankCursor string, priority config.BankPriority, allow *Allow) (Claimed, error) {
	var all []Row
	var claimedIDs []uuid.UUID
	collect := func(rows []Row) int {
		for _, r := range rows {
			claimedIDs = append(claimedIDs, r.OperationID)
			all = append(all, r)
		}
		return len(rows)
	}
	next := bankCursor
	for _, r := range reserved {
		if r.Limit <= 0 || !allow.admits(r.Type) {
			continue
		}
		var rows []Row
		var err error
		if r.Type == "consolidation" {
			rows, err = claimConsolidation(ctx, c, table, &claimedIDs, r.Limit, priority)
		} else {
			rows, err = claimReserved(ctx, c, table, r.Limit, r.Type, allow)
		}
		if err != nil {
			return Claimed{}, err
		}
		collect(rows)
	}
	remaining := sharedLimit
	if remaining > 0 {
		rows, err := claimShared(ctx, c, table, claimedIDs, remaining, bankCursor, allow)
		if err != nil {
			return Claimed{}, err
		}
		next = ""
		for _, r := range rows {
			if r.tier == 0 {
				next = r.BankID
				break
			}
		}
		remaining -= collect(rows)
		if remaining > 0 && allow.admits("consolidation") {
			rows, err := claimConsolidation(ctx, c, table, &claimedIDs, remaining, priority)
			if err != nil {
				return Claimed{}, err
			}
			collect(rows)
		}
	}
	if len(all) == 0 {
		return Claimed{NextBankCursor: next}, nil
	}
	ids := make([]uuid.UUID, len(all))
	for i, r := range all {
		ids[i] = r.OperationID
	}
	if err := markOperationsProcessing(ctx, c, table, workerID, ids); err != nil {
		return Claimed{}, err
	}
	return Claimed{Rows: all, NextBankCursor: next}, nil
}

// MarkOperationsProcessing claims the rows for workerID.
func MarkOperationsProcessing(ctx context.Context, c *tx.Conn, table, workerID string, ids []uuid.UUID) error {
	return markOperationsProcessing(ctx, c, table, workerID, ids)
}

func markOperationsProcessing(ctx context.Context, c querier, table, workerID string, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := c.Exec(ctx, `
            UPDATE `+table+`
            SET status = 'processing', worker_id = $1, claimed_at = now(), updated_at = now()
            WHERE operation_id = ANY($2)
            `, workerID, uuidStrings(ids))
	return err
}

func uuidStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

func claimShared(ctx context.Context, c querier, table string, claimedIDs []uuid.UUID, limit int, bankCursor string, allow *Allow) ([]Row, error) {
	params := []any{bankCursor}
	exclusion := ""
	idx := 2
	if len(claimedIDs) > 0 {
		exclusion = " AND o.operation_id != ALL(" + placeholder(idx) + "::uuid[])"
		params = append(params, uuidStrings(claimedIDs))
		idx++
	}
	params = append(params, limit)
	claimable := `o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type != 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND ` + BankSerializationSQL(table, "o", "") + `
              AND ` + KeySerializationSQL(table, "o") + exclusion + allow.sql()
	lim := placeholder(idx)
	return scanRows(ctx, c, true, `
            WITH rot AS (
                SELECT o.operation_id, 0 AS tier, o.created_at
                FROM `+table+` o
                WHERE `+claimable+`
                  AND o.bank_id > $1
                ORDER BY o.bank_id
                LIMIT 1
            ), fifo AS (
                SELECT o.operation_id, 1 AS tier, o.created_at
                FROM `+table+` o
                WHERE `+claimable+`
                  AND NOT EXISTS (SELECT 1 FROM rot WHERE rot.operation_id = o.operation_id)
                ORDER BY o.created_at
                LIMIT `+lim+`
            ), cand AS (
                SELECT * FROM rot UNION ALL SELECT * FROM fifo
            )
            SELECT o.operation_id, o.operation_type, o.task_payload, o.retry_count,
                   o.serialization_key, o.bank_id, o.created_at, c.tier
            FROM cand c
            JOIN `+table+` o ON o.operation_id = c.operation_id
            WHERE `+claimable+`
            ORDER BY c.tier, c.created_at
            LIMIT `+lim+`
            FOR UPDATE OF o SKIP LOCKED
            `, params...)
}

func claimReserved(ctx context.Context, c querier, table string, limit int, opType string, allow *Allow) ([]Row, error) {
	return scanRows(ctx, c, false, `
            `+claimColumns+`
            FROM `+table+` o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = $1
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND `+BankSerializationSQL(table, "o", "")+`
              AND `+KeySerializationSQL(table, "o")+allow.sql()+`
            ORDER BY o.created_at
            LIMIT $2
            FOR UPDATE SKIP LOCKED
            `, opType, limit)
}

// claimConsolidation claims consolidations oldest first, or with a priority map in tiers: the
// banks of the specific patterns of a priority, then at the catch-all ("*", default 1) priority
// the banks matching none of them, highest priority first. Claimed ids are appended to claimedIDs.
func claimConsolidation(ctx context.Context, c querier, table string, claimedIDs *[]uuid.UUID, limit int, priority config.BankPriority) ([]Row, error) {
	if limit <= 0 {
		return nil, nil
	}
	if len(priority) == 0 {
		return claimConsolidationPlain(ctx, c, table, *claimedIDs, limit)
	}
	specific := map[int][]string{}
	var allSpecific []string
	catchAll := 1
	for _, e := range priority {
		if e.Pattern == "*" {
			catchAll = e.Priority
			continue
		}
		sqlPat := strings.ReplaceAll(e.Pattern, "*", "%")
		specific[e.Priority] = append(specific[e.Priority], sqlPat)
		allSpecific = append(allSpecific, sqlPat)
	}
	levels := []int{catchAll}
	for pri := range specific {
		if pri != catchAll {
			levels = append(levels, pri)
		}
	}
	slices.Sort(levels)
	slices.Reverse(levels)
	remaining := limit
	var out []Row
	take := func(rows []Row) {
		for _, r := range rows {
			*claimedIDs = append(*claimedIDs, r.OperationID)
			out = append(out, r)
		}
		remaining -= len(rows)
	}
	for _, pri := range levels {
		if remaining <= 0 {
			break
		}
		if pats, ok := specific[pri]; ok {
			rows, err := claimConsolidationLike(ctx, c, table, *claimedIDs, remaining, pats)
			if err != nil {
				return nil, err
			}
			take(rows)
		}
		if pri == catchAll && remaining > 0 {
			rows, err := claimConsolidationNotLike(ctx, c, table, *claimedIDs, remaining, allSpecific)
			if err != nil {
				return nil, err
			}
			take(rows)
		}
	}
	return out, nil
}

func claimConsolidationPlain(ctx context.Context, c querier, table string, claimedIDs []uuid.UUID, limit int) ([]Row, error) {
	if len(claimedIDs) > 0 {
		return scanRows(ctx, c, false, `
                `+claimColumns+`
                FROM `+table+` o
                WHERE o.status = 'pending'
                  AND o.task_payload IS NOT NULL
                  AND o.operation_type = 'consolidation'
                  AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
                  AND o.operation_id != ALL($1::uuid[])
                  AND `+BankSerializationSQL(table, "o", "consolidation")+`
                ORDER BY o.created_at
                LIMIT $2
                FOR UPDATE SKIP LOCKED
                `, uuidStrings(claimedIDs), limit)
	}
	return scanRows(ctx, c, false, `
            `+claimColumns+`
            FROM `+table+` o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND `+BankSerializationSQL(table, "o", "consolidation")+`
            ORDER BY o.created_at
            LIMIT $1
            FOR UPDATE SKIP LOCKED
            `, limit)
}

func claimConsolidationLike(ctx context.Context, c querier, table string, claimedIDs []uuid.UUID, limit int, patterns []string) ([]Row, error) {
	params := []any{patterns}
	conditions := []string{"bank_id LIKE ANY($1::text[])"}
	idx := 2
	if len(claimedIDs) > 0 {
		conditions = append(conditions, "o.operation_id != ALL("+placeholder(idx)+"::uuid[])")
		params = append(params, uuidStrings(claimedIDs))
		idx++
	}
	params = append(params, limit)
	return scanRows(ctx, c, false, `
            `+claimColumns+`
            FROM `+table+` o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND `+BankSerializationSQL(table, "o", "consolidation")+`
              AND `+strings.Join(conditions, " AND ")+`
            ORDER BY o.created_at
            LIMIT `+placeholder(idx)+`
            FOR UPDATE SKIP LOCKED
            `, params...)
}

func claimConsolidationNotLike(ctx context.Context, c querier, table string, claimedIDs []uuid.UUID, limit int, exclude []string) ([]Row, error) {
	var params []any
	var conditions []string
	idx := 1
	if len(exclude) > 0 {
		conditions = append(conditions, "bank_id NOT LIKE ALL("+placeholder(idx)+"::text[])")
		params = append(params, exclude)
		idx++
	}
	if len(claimedIDs) > 0 {
		conditions = append(conditions, "o.operation_id != ALL("+placeholder(idx)+"::uuid[])")
		params = append(params, uuidStrings(claimedIDs))
		idx++
	}
	params = append(params, limit)
	extra := ""
	if len(conditions) > 0 {
		extra = " AND " + strings.Join(conditions, " AND ")
	}
	return scanRows(ctx, c, false, `
            `+claimColumns+`
            FROM `+table+` o
            WHERE o.status = 'pending'
              AND o.task_payload IS NOT NULL
              AND o.operation_type = 'consolidation'
              AND (o.next_retry_at IS NULL OR o.next_retry_at <= NOW())
              AND `+BankSerializationSQL(table, "o", "consolidation")+extra+`
            ORDER BY o.created_at
            LIMIT `+placeholder(idx)+`
            FOR UPDATE SKIP LOCKED
            `, params...)
}

// FetchFoldableRetainPeers locks up to limit pending retains queued behind a claimed retain of the
// same bank and serialization key, oldest first, and keeps those before the first one still waiting
// out a retry.
func FetchFoldableRetainPeers(ctx context.Context, c *tx.Conn, table, bankID, key string, limit int) ([]Row, error) {
	return fetchFoldableRetainPeers(ctx, c, table, bankID, key, limit)
}

func fetchFoldableRetainPeers(ctx context.Context, c querier, table, bankID, key string, limit int) ([]Row, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := c.Query(ctx, `
            SELECT operation_id, task_payload, retry_count,
                   CASE WHEN next_retry_at IS NULL OR next_retry_at <= NOW() THEN 1 ELSE 0 END AS ready
            FROM `+table+`
            WHERE status = 'pending'
              AND task_payload IS NOT NULL
              AND operation_type = 'retain'
              AND bank_id = $1
              AND serialization_key = $2
            ORDER BY created_at, operation_id
            LIMIT $3
            FOR UPDATE SKIP LOCKED
            `, bankID, key, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	done := false
	for rows.Next() {
		var r Row
		var retry *int
		var ready int
		if err := rows.Scan(&r.OperationID, &r.TaskPayload, &retry, &ready); err != nil {
			return nil, err
		}
		if retry != nil {
			r.RetryCount = *retry
		}
		if ready == 0 {
			done = true
		}
		if !done {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}
