package schema

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

const vectorIndexDropRatio = 0.5

var supportedIndexAM = []string{"btree", "gin", "gist", "hnsw", "ivfflat", "diskann", "vchordrq"}

// BankIndexPlan is what a bank's per-bank vector-index coverage should become.
type BankIndexPlan struct {
	BankID         string
	ToBuild        []string
	ToDrop         []string
	AlreadyPresent int
}

// IsEmpty reports whether the plan builds and drops nothing.
func (p *BankIndexPlan) IsEmpty() bool { return len(p.ToBuild) == 0 && len(p.ToDrop) == 0 }

// CoverageTrigger says how the bank's row count moved: which partitions a plan must count.
type CoverageTrigger int

const (
	CoverageFull CoverageTrigger = iota // unknown: count every partition
	CoverageGrew
	CoverageShrank
)

// PlanBankVectorIndexes plans a bank's coverage. With eager indexes (minRows 0) the bank is owed
// all three and nothing is dropped. Under a lazy threshold it takes the catalog health of the
// three, then capped counts of the partitions the trigger leaves open (unindexed ones after
// growth, indexed ones after shrinking). A missing bank plans nothing.
func PlanBankVectorIndexes(ctx context.Context, c *tx.Conn, names fq.Names, bankID string, minRows int, trigger CoverageTrigger) (*BankIndexPlan, error) {
	plan := &BankIndexPlan{BankID: bankID}
	schemaName := names.Schema(ctx)
	qschema := fq.Quote(schemaName)
	var internalID *string
	err := c.QueryRow(ctx, "SELECT internal_id FROM "+qschema+".banks WHERE bank_id = $1", bankID).Scan(&internalID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && internalID == nil) {
		return plan, nil
	}
	if err != nil {
		return nil, err
	}
	indexNames := make([]string, len(bankIndexFactTypes))
	for i, ft := range bankIndexFactTypes {
		indexNames[i] = BankIndexName(ft.suffix, *internalID)
	}
	health, err := indexHealth(ctx, c, schemaName, indexNames, bankID)
	if err != nil {
		return nil, err
	}
	if PerBankIndexesEager(minRows) {
		for i, ft := range bankIndexFactTypes {
			if health[indexNames[i]] {
				plan.AlreadyPresent++
			} else {
				plan.ToBuild = append(plan.ToBuild, ft.factType)
			}
		}
		return plan, nil
	}
	var toCount []string
	countName := map[string]string{}
	for i, ft := range bankIndexFactTypes {
		healthy, present := health[indexNames[i]]
		if trigger == CoverageGrew && present && healthy {
			plan.AlreadyPresent++
			continue
		}
		if trigger == CoverageShrank && !present {
			continue
		}
		toCount = append(toCount, ft.factType)
		countName[ft.factType] = indexNames[i]
	}
	if len(toCount) == 0 {
		return plan, nil
	}
	buildBound := max(minRows, 1)
	keepBound := max(int(float64(minRows)*vectorIndexDropRatio), 1)
	counts, err := cappedMemoryCounts(ctx, c, qschema, bankID, toCount, buildBound)
	if err != nil {
		return nil, err
	}
	for _, ft := range toCount {
		name := countName[ft]
		healthy, present := health[name]
		n := counts[ft]
		switch {
		case n >= int64(buildBound):
			if present && healthy {
				plan.AlreadyPresent++
			} else {
				plan.ToBuild = append(plan.ToBuild, ft)
			}
		case present && n < int64(keepBound):
			plan.ToDrop = append(plan.ToDrop, name)
		}
	}
	return plan, nil
}

func indexHealth(ctx context.Context, c *tx.Conn, schemaName string, indexNames []string, bankID string) (map[string]bool, error) {
	rows, err := c.Query(ctx, `
        SELECT c.relname AS index_name,
               (i.indisvalid AND i.indisready
                AND t.relname = 'memory_units'
                AND am.amname = ANY($3::text[])
                AND pg_get_indexdef(i.indexrelid) LIKE $4
                AND strpos(pg_get_indexdef(i.indexrelid), '(bank_id = ' || quote_literal($5::text) || '::text)') > 0
               ) AS healthy
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        JOIN pg_index i ON i.indexrelid = c.oid
        JOIN pg_class t ON t.oid = i.indrelid
        JOIN pg_am am ON am.oid = c.relam
        WHERE n.nspname = $1 AND c.relname = ANY($2::text[])
        `, schemaName, indexNames, supportedIndexAM, "% WHERE ((fact_type = %", bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		var healthy *bool
		if err := rows.Scan(&name, &healthy); err != nil {
			return nil, err
		}
		out[name] = healthy != nil && *healthy
	}
	return out, rows.Err()
}

func cappedMemoryCounts(ctx context.Context, c *tx.Conn, qschema, bankID string, factTypes []string, limit int) (map[string]int64, error) {
	rows, err := c.Query(ctx, `
        SELECT t.fact_type,
               (
                   SELECT count(*) FROM (
                       SELECT 1 FROM `+qschema+`.memory_units
                       WHERE bank_id = $1 AND fact_type = t.fact_type
                       LIMIT $2
                   ) capped
               ) AS row_count
        FROM unnest($3::text[]) AS t(fact_type)
        `, bankID, int64(limit), factTypes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var ft string
		var n int64
		if err := rows.Scan(&ft, &n); err != nil {
			return nil, err
		}
		out[ft] = n
	}
	return out, rows.Err()
}

// BankIndexResult is what ApplyBankIndexPlan did; ToCreate and WouldDrop count under a dry run.
type BankIndexResult struct {
	BankID         string
	Created        int
	Dropped        int
	AlreadyPresent int
	ToCreate       int
	WouldDrop      int
	Failed         int
	FailedIndexes  []string
}

// ApplyBankIndexPlan drops and builds what the plan calls for, CONCURRENTLY, so c must not be in a
// transaction. The indexes go on column. A failed statement is counted and the rest go on.
func ApplyBankIndexPlan(ctx context.Context, c *tx.Conn, schema, column string, plan *BankIndexPlan, dryRun bool) (*BankIndexResult, error) {
	res := &BankIndexResult{BankID: plan.BankID, AlreadyPresent: plan.AlreadyPresent}
	if dryRun {
		res.ToCreate, res.WouldDrop = len(plan.ToBuild), len(plan.ToDrop)
		return res, nil
	}
	qschema := fq.Quote(schema)
	for _, name := range plan.ToDrop {
		if err := dropIndexConcurrently(ctx, c, qschema+"."+fq.Quote(name)); err != nil {
			res.Failed++
			res.FailedIndexes = append(res.FailedIndexes, qschema+"."+fq.Quote(name))
			slog.WarnContext(ctx, fmt.Sprintf("Failed to drop stale vector index %s.%s: %v", qschema, fq.Quote(name), err))
		} else {
			res.Dropped++
		}
	}
	if len(plan.ToBuild) == 0 {
		return res, ctx.Err()
	}
	// The server quotes the literal, so standard_conforming_strings does not matter.
	var literal string
	if err := c.QueryRow(ctx, "SELECT quote_literal($1::text)", plan.BankID).Scan(&literal); err != nil {
		return res, err
	}
	var internalID *string
	err := c.QueryRow(ctx, "SELECT internal_id FROM "+qschema+".banks WHERE bank_id = $1", plan.BankID).Scan(&internalID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && internalID == nil) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	for _, ft := range bankIndexFactTypes {
		if !slices.Contains(plan.ToBuild, ft.factType) {
			continue
		}
		name := fq.Quote(BankIndexName(ft.suffix, *internalID))
		qualified := qschema + "." + name
		err := pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
			// IF NOT EXISTS keeps an invalid or foreign index of that name, so drop it first.
			if _, err := c.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+qualified); err != nil {
				return err
			}
			_, err := c.Exec(ctx, "CREATE INDEX CONCURRENTLY IF NOT EXISTS "+name+" "+
				"ON "+qschema+".memory_units USING hnsw ("+column+" vector_cosine_ops) "+
				"WHERE fact_type = '"+ft.factType+"' AND bank_id = "+literal)
			return err
		})
		if err == nil {
			res.Created++
			slog.InfoContext(ctx, fmt.Sprintf("Built vector index %s (bank=%s, fact_type=%s)", qualified, plan.BankID, ft.factType))
			continue
		}
		res.Failed++
		res.FailedIndexes = append(res.FailedIndexes, qualified)
		slog.WarnContext(ctx, fmt.Sprintf("Failed to build vector index %s (bank=%s, fact_type=%s): %v — dropping the invalid leftover so a re-run can retry.",
			qualified, plan.BankID, ft.factType, err))
		if _, err := c.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+qualified); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Cleanup DROP INDEX for %s also failed: %v", qualified, err))
		}
	}
	return res, ctx.Err()
}

func dropIndexConcurrently(ctx context.Context, c *tx.Conn, qualified string) error {
	return pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
		_, err := c.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+qualified)
		return err
	})
}

// ReconcileBankVectorIndexes plans and applies one bank's coverage, whatever moved it.
func ReconcileBankVectorIndexes(ctx context.Context, c *tx.Conn, schema, bankID, column string, minRows int, dryRun bool) (*BankIndexResult, error) {
	plan, err := PlanBankVectorIndexes(ctx, c, fq.Names{Configured: schema}, bankID, minRows, CoverageFull)
	if err != nil {
		return nil, err
	}
	return ApplyBankIndexPlan(ctx, c, schema, column, plan, dryRun)
}

// DropOrphanedBankIndexes drops the per-bank indexes whose bank no longer exists and returns their
// names (dryRun: only the names).
func DropOrphanedBankIndexes(ctx context.Context, c *tx.Conn, schema string, dryRun bool) ([]string, error) {
	qschema := fq.Quote(schema)
	// Indexes before banks: a bank created in between is then live, not an orphan.
	names, err := queryStrings(ctx, c, `
        SELECT c.relname AS index_name
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        JOIN pg_index i ON i.indexrelid = c.oid
        JOIN pg_class t ON t.oid = i.indrelid
        WHERE n.nspname = $1
          AND t.relname = 'memory_units'
          AND c.relname LIKE 'idx\_mu\_emb\_%'
        `, schema)
	if err != nil {
		return nil, err
	}
	ids, err := queryStrings(ctx, c, "SELECT internal_id::text FROM "+qschema+".banks")
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for _, id := range ids {
		live[BankIndexName("", id)] = true
	}
	var out []string
	for _, name := range names {
		if live[BankIndexName("", name[strings.LastIndexByte(name, '_')+1:])] {
			continue
		}
		if !dryRun {
			qualified := qschema + "." + fq.Quote(name)
			if err := dropIndexConcurrently(ctx, c, qualified); err != nil {
				slog.WarnContext(ctx, fmt.Sprintf("Failed to drop orphaned vector index %s: %v", qualified, err))
				continue
			}
			slog.InfoContext(ctx, fmt.Sprintf("Dropped orphaned vector index %s (no matching bank)", qualified))
		}
		out = append(out, name)
	}
	return out, ctx.Err()
}

func queryStrings(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
