package pg

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// StatsSummaryBudget is STATS_SUMMARY_QUERY_TIMEOUT_S: the time all summary answers share.
var StatsSummaryBudget = 10 * time.Second

// NameCount is a name and how often it appears in the window.
type NameCount struct {
	Name  string
	Count int64
}

// SummaryMemory is one memory a stats summary quotes; ProofCount is set for observations.
type SummaryMemory struct {
	Text       string
	Time       time.Time
	ProofCount *int64
}

// StatsSummaryAggregates are the summary's optional answers; nil when out of budget.
type StatsSummaryAggregates struct {
	Documents            *int64
	Harnesses, Entities  []NameCount
	HasHarnesses, HasEnt bool
	StrongestObservation *SummaryMemory
	FirstMemory          *SummaryMemory
}

// StatsSummary is counts.py stats_summary: [start, end) summed up, cheapest answer first, all of
// them within StatsSummaryBudget.
func (s *Store) StatsSummary(ctx context.Context, c *tx.Conn, bankID string, start, end time.Time, entityLimit int, groups []tags.Group) (*StatsSummaryAggregates, error) {
	g, err := tags.GroupsWhereClause(groups, 4, "")
	if err != nil {
		return nil, err
	}
	params := append([]any{bankID, start, end}, g.Params...)
	const ts = "COALESCE(mentioned_at, created_at)"
	window := `(
        SELECT id, text, fact_type, proof_count, ` + ts + ` AS ts
        FROM ` + s.Table(ctx, "memory_units") + `
        WHERE bank_id = $1 AND ` + ts + ` >= $2 AND ` + ts + ` < $3 ` + g.SQL + `
    ) mu`
	docs := `(
        SELECT tags FROM ` + s.Table(ctx, "documents") + `
        WHERE bank_id = $1 AND created_at >= $2 AND created_at < $3 ` + g.SQL + `
    ) d`
	bctx, cancel := context.WithTimeout(ctx, StatsSummaryBudget)
	defer cancel()
	spent := false
	// bounded runs q unless the budget is spent; a query cut by the budget is no answer.
	bounded := func(q func(context.Context) error) (bool, error) {
		if spent || bctx.Err() != nil {
			spent = true
			return false, nil
		}
		if err := q(bctx); err != nil {
			if bctx.Err() != nil && ctx.Err() == nil {
				spent = true
				slog.WarnContext(ctx, "[stats_summary] out of its "+StatsSummaryBudget.String()+" budget for bank "+bankID)
				return false, nil
			}
			return false, err
		}
		return true, nil
	}
	out := &StatsSummaryAggregates{}
	first := &SummaryMemory{}
	ok, err := bounded(func(ctx context.Context) error {
		err := c.QueryRow(ctx, "SELECT mu.text AS text, mu.ts AS ts FROM "+window+" ORDER BY mu.ts LIMIT 1", params...).Scan(&first.Text, &first.Time)
		if errors.Is(err, pgx.ErrNoRows) {
			first = nil
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if ok && first != nil {
		first.Time = first.Time.UTC()
		out.FirstMemory = first
	}
	var n int64
	if ok, err = bounded(func(ctx context.Context) error {
		return c.QueryRow(ctx, "SELECT COUNT(*) FROM "+docs, params...).Scan(&n)
	}); err != nil {
		return nil, err
	} else if ok {
		out.Documents = &n
	}
	if out.HasHarnesses, err = bounded(func(ctx context.Context) error {
		rows, err := c.Query(ctx, "SELECT jt.tag AS tag, COUNT(*) AS n FROM "+docs+", unnest(d.tags) AS jt(tag) WHERE jt.tag LIKE 'harness:%' "+
			"GROUP BY jt.tag ORDER BY n DESC, jt.tag", params...)
		if err != nil {
			return err
		}
		out.Harnesses, err = nameCounts(rows)
		for i := range out.Harnesses {
			out.Harnesses[i].Name = strings.TrimPrefix(out.Harnesses[i].Name, "harness:")
		}
		return err
	}); err != nil {
		return nil, err
	}
	strongest := &SummaryMemory{}
	var proof *int64
	if ok, err = bounded(func(ctx context.Context) error {
		err := c.QueryRow(ctx, "SELECT mu.text AS text, mu.proof_count AS proof_count, mu.ts AS ts FROM "+window+
			" WHERE mu.fact_type = 'observation' ORDER BY mu.proof_count DESC NULLS LAST, mu.ts LIMIT 1", params...).
			Scan(&strongest.Text, &proof, &strongest.Time)
		if errors.Is(err, pgx.ErrNoRows) {
			strongest = nil
			return nil
		}
		return err
	}); err != nil {
		return nil, err
	}
	if ok && strongest != nil {
		pc := int64(1)
		if proof != nil && *proof != 0 {
			pc = *proof
		}
		strongest.ProofCount, strongest.Time = &pc, strongest.Time.UTC()
		out.StrongestObservation = strongest
	}
	if out.HasEnt, err = bounded(func(ctx context.Context) error {
		rows, err := c.Query(ctx, `
            SELECT e.canonical_name AS name, COUNT(*) AS n
            FROM `+window+`
            JOIN `+s.Table(ctx, "unit_entities")+` ue ON ue.unit_id = mu.id
            JOIN `+s.Table(ctx, "entities")+` e ON e.id = ue.entity_id
            GROUP BY e.canonical_name
            ORDER BY n DESC, e.canonical_name
            LIMIT $`+strconv.Itoa(g.Next), append(params, entityLimit)...)
		if err != nil {
			return err
		}
		out.Entities, err = nameCounts(rows)
		return err
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func nameCounts(rows pgx.Rows) ([]NameCount, error) {
	defer rows.Close()
	out := []NameCount{}
	for rows.Next() {
		var nc NameCount
		if err := rows.Scan(&nc.Name, &nc.Count); err != nil {
			return nil, err
		}
		out = append(out, nc)
	}
	return out, rows.Err()
}
