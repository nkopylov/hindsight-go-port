package schema

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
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

// PlanBankVectorIndexes plans a bank's coverage under a lazy threshold of minRows: the catalog
// health of its three indexes, then capped counts of the partitions the write direction leaves
// open (unindexed ones after growth, indexed ones after shrinking). A missing bank plans nothing.
func PlanBankVectorIndexes(ctx context.Context, c *tx.Conn, names fq.Names, bankID string, minRows int, grew bool) (*BankIndexPlan, error) {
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
	var toCount []string
	countName := map[string]string{}
	for i, ft := range bankIndexFactTypes {
		healthy, present := health[indexNames[i]]
		if grew && present && healthy {
			plan.AlreadyPresent++
			continue
		}
		if !grew && !present {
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
