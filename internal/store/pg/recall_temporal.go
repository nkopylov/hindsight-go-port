package pg

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	// TemporalPoolSize is how many ANN candidates each fact type's temporal pool fetches.
	TemporalPoolSize = 60
	// TemporalPerSourceLimit caps the links spreading follows from one source unit.
	TemporalPerSourceLimit = 10
)

const temporalPoolCols = "id, text, context, event_date, occurred_start, occurred_end, mentioned_at, " +
	"fact_type, proof_count, document_id, chunk_id, tags, metadata"

// TemporalQuery is the temporal arm of one recall: the window [Start, End] and the similarity
// floor its entry points and spread neighbours must clear.
type TemporalQuery struct {
	QueryEmbedding string
	BankID         string
	FactTypes      []string
	Start          time.Time
	End            time.Time
	Threshold      float64
	RecallFilter
}

// asUTC reads a naive time as UTC.
func asUTC(t time.Time) time.Time {
	if t.Location() != pyfmt.Naive {
		return t
	}
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// Window is the query's window with naive bounds read as UTC.
func (q TemporalQuery) Window() (time.Time, time.Time) { return asUTC(q.Start), asUTC(q.End) }

// TemporalPoolSQL builds the UNION ALL of one similarity-ranked, window-filtered arm per fact
// type, each capped at TemporalPoolSize.
func (s *Store) TemporalPoolSQL(ctx context.Context, q TemporalQuery) (Statement, error) {
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(6, "")
	if err != nil {
		return Statement{}, err
	}
	table := s.Table(ctx, "memory_units")
	arms := make([]string, 0, len(q.FactTypes))
	for _, ft := range q.FactTypes {
		arms = append(arms, `(
        SELECT `+temporalPoolCols+`, 1 - (embedding <=> $1::vector) AS similarity
        FROM `+table+`
        WHERE bank_id = $2
          AND fact_type = '`+ft+`'
          AND embedding IS NOT NULL
          AND (
              (occurred_start IS NOT NULL AND occurred_end IS NOT NULL
               AND occurred_start <= $4 AND occurred_end >= $3)
              OR
              (mentioned_at IS NOT NULL AND mentioned_at BETWEEN $3 AND $4)
              OR
              (occurred_start IS NOT NULL AND occurred_start BETWEEN $3 AND $4)
              OR
              (occurred_end IS NOT NULL AND occurred_end BETWEEN $3 AND $4)
          )
          AND (1 - (embedding <=> $1::vector)) >= $5
          `+tagsClause+`
          `+groupsClause+`
          `+window+`
        ORDER BY embedding <=> $1::vector
        LIMIT `+strconv.Itoa(TemporalPoolSize)+`
        )`)
	}
	start, end := q.Window()
	args := append([]any{q.QueryEmbedding, q.BankID, start, end, q.Threshold}, filterArgs...)
	return Statement{SQL: strings.Join(arms, "\nUNION ALL\n"), Args: args}, nil
}

// TemporalNeighborsSQL builds one spreading step: the strongest temporal and causal links out of
// batchIDs, at most TemporalPerSourceLimit per source, to units of factType that pass the
// similarity floor and the filter. Equal weights are ordered by target content (RP-3h).
func (s *Store) TemporalNeighborsSQL(ctx context.Context, q TemporalQuery, factType string, batchIDs []string) (Statement, error) {
	tagsClause, groupsClause, window, filterArgs, err := q.filterSQL(7, "mu.")
	if err != nil {
		return Statement{}, err
	}
	links, units := s.Table(ctx, "memory_links"), s.Table(ctx, "memory_units")
	sql := `
                SELECT src.from_unit_id, mu.id, mu.text, mu.context, mu.event_date, mu.occurred_start, mu.occurred_end, mu.mentioned_at, mu.fact_type, mu.document_id, mu.chunk_id, mu.tags, mu.metadata, mu.proof_count,
                       l.weight, l.link_type,
                       1 - (mu.embedding <=> $1::vector) AS similarity
                FROM unnest($2::uuid[]) AS src(from_unit_id)
                CROSS JOIN LATERAL (
                    SELECT ml.to_unit_id, ml.weight, ml.link_type
                    FROM ` + links + ` ml
                    JOIN ` + units + ` mt ON mt.id = ml.to_unit_id
                    WHERE ml.from_unit_id = src.from_unit_id
                      AND ml.link_type IN ('temporal', 'causes', 'caused_by', 'enables', 'prevents')
                      AND ml.weight >= 0.1
                    ORDER BY ml.weight DESC, mt.text COLLATE "C", mt.fact_type, mt.occurred_start NULLS FIRST,
                             mt.mentioned_at NULLS FIRST, ml.link_type, ml.to_unit_id
                    LIMIT $5
                ) l
                JOIN ` + units + ` mu ON mu.id = l.to_unit_id
                WHERE mu.bank_id = $6
                  AND mu.fact_type = $3
                  AND mu.embedding IS NOT NULL
                  AND (1 - (mu.embedding <=> $1::vector)) >= $4
                  ` + tagsClause + `
                  ` + groupsClause + `
                  ` + window + `
                `
	args := append([]any{q.QueryEmbedding, batchIDs, factType, q.Threshold, TemporalPerSourceLimit, q.BankID}, filterArgs...)
	return Statement{SQL: sql, Args: args}, nil
}
