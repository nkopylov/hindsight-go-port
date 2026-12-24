package pg

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// LinkRows are the column arrays of one link insert, one entry per link, in lock order.
type LinkRows struct {
	From, To, Types []string
	Weights         []float64
	EntityIDs       []*string
}

// BulkInsertLinks inserts the links chunkSize at a time; each statement first takes a FOR KEY
// SHARE lock on the units it references (sorted), and drops links whose endpoints are gone.
func (s *Store) BulkInsertLinks(ctx context.Context, c *tx.Conn, r LinkRows, bankID, nilEntityUUID string, chunkSize int) error {
	table, mu := s.Table(ctx, "memory_links"), s.Table(ctx, "memory_units")
	if len(r.From) > chunkSize {
		// A later chunk can need an id below one an earlier chunk holds: take every endpoint first.
		all := slices.Concat(r.From, r.To)
		slices.Sort(all)
		if _, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "SELECT id FROM "+mu+" WHERE id = ANY($1::uuid[]) ORDER BY id FOR KEY SHARE", slices.Compact(all)); err != nil {
			return err
		}
	}
	for start := 0; start < len(r.From); start += chunkSize {
		end := min(start+chunkSize, len(r.From))
		seen := map[string]bool{}
		var referenced []string
		for _, ids := range [][]string{r.From[start:end], r.To[start:end]} {
			for _, id := range ids {
				if !seen[id] {
					seen[id] = true
					referenced = append(referenced, id)
				}
			}
		}
		slices.Sort(referenced)
		if _, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
                WITH locked AS (
                    SELECT id FROM `+mu+`
                    WHERE id = ANY($7::uuid[])
                    ORDER BY id
                    FOR KEY SHARE
                )
                INSERT INTO `+table+`
                    (from_unit_id, to_unit_id, link_type, weight, entity_id, bank_id)
                SELECT f, t, tp, w, e, $6
                FROM unnest($1::uuid[], $2::uuid[], $3::text[], $4::float8[], $5::uuid[])
                    AS u(f, t, tp, w, e)
                WHERE f IN (SELECT id FROM locked) AND t IN (SELECT id FROM locked)
                ON CONFLICT (from_unit_id, to_unit_id, link_type,
                             COALESCE(entity_id, '`+nilEntityUUID+`'::uuid))
                DO NOTHING
                `, r.From[start:end], r.To[start:end], r.Types[start:end], r.Weights[start:end], r.EntityIDs[start:end],
			bankID, referenced); err != nil {
			return err
		}
	}
	return nil
}

// FetchUnitDates are (id, event_date, fact_type) of the units among unitIDs (only canonical
// lowercase UUID text matches), in temporal tie-key order (RP-3a).
func (s *Store) FetchUnitDates(ctx context.Context, c *tx.Conn, unitIDs []string) ([]Record, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
            SELECT id, event_date, fact_type
            FROM `+s.Table(ctx, "memory_units")+`
            WHERE id = ANY(
                ARRAY(
                    SELECT input.unit_id::uuid
                    FROM unnest($1::text[]) AS input(unit_id)
                    WHERE input.unit_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                )
            )
            ORDER BY event_date, text COLLATE "C", chunk_id COLLATE "C"
            `, unitIDs)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

// FetchTemporalNeighbors are, per source unit, its halfLimit nearest same-fact-type units in
// event_date (searched halfLimit each way), as (from_id, id, event_date, time_diff_hours) rows
// in (from_id, rank) order; batchSize sources per statement. Ties break on the RP-3a key.
func (s *Store) FetchTemporalNeighbors(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string, eventDates []time.Time,
	factTypes []string, halfLimit, batchSize int) ([]Record, error) {
	mu := s.Table(ctx, "memory_units")
	out := []Record{}
	for start := 0; start < len(unitIDs); start += batchSize {
		end := min(start+batchSize, len(unitIDs))
		rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
                SELECT from_id, id, event_date, time_diff_hours FROM (
                    SELECT src.unit_id::text AS from_id, combined.*,
                           ROW_NUMBER() OVER (
                               PARTITION BY src.unit_id
                               ORDER BY combined.time_diff_hours, combined.event_date,
                                        combined.tie_text, combined.tie_chunk
                           ) AS rn
                    FROM unnest($1::uuid[], $2::timestamptz[], $3::text[])
                         AS src(unit_id, event_date, fact_type)
                    CROSS JOIN LATERAL (
                        (SELECT mu.id, mu.event_date,
                                ABS(EXTRACT(EPOCH FROM mu.event_date - src.event_date)) / 3600.0 AS time_diff_hours,
                                mu.text COLLATE "C" AS tie_text, mu.chunk_id COLLATE "C" AS tie_chunk
                         FROM `+mu+` mu
                         WHERE mu.bank_id = $4
                           AND mu.fact_type = src.fact_type
                           AND mu.event_date <= src.event_date
                           AND mu.id != src.unit_id
                         ORDER BY mu.event_date DESC, mu.text COLLATE "C", mu.chunk_id COLLATE "C"
                         LIMIT $5)
                        UNION ALL
                        (SELECT mu.id, mu.event_date,
                                ABS(EXTRACT(EPOCH FROM mu.event_date - src.event_date)) / 3600.0 AS time_diff_hours,
                                mu.text COLLATE "C" AS tie_text, mu.chunk_id COLLATE "C" AS tie_chunk
                         FROM `+mu+` mu
                         WHERE mu.bank_id = $4
                           AND mu.fact_type = src.fact_type
                           AND mu.event_date > src.event_date
                           AND mu.id != src.unit_id
                         ORDER BY mu.event_date ASC, mu.text COLLATE "C", mu.chunk_id COLLATE "C"
                         LIMIT $5)
                    ) combined
                ) ranked
                WHERE rn <= $5
                ORDER BY from_id, rn
                `, unitIDs[start:end], eventDates[start:end], factTypes[start:end], bankID, halfLimit)
		if err != nil {
			return nil, err
		}
		recs, err := CollectRecords(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, recs...)
	}
	return out, nil
}

// ANNSeed is one probe of the semantic ANN search: a unit id (or placeholder), its pgvector
// literal and its fact type.
type ANNSeed struct{ UnitID, Embedding, FactType string }

// ANNRows runs the semantic ANN probe in a transaction of its own (a savepoint inside one): the
// tuning GUCs SET LOCAL, the seeds COPY'd into an ON COMMIT DROP temp table, then one LATERAL
// nearest-neighbour query per fact type in factTypeOrder. Rows are (from_id, to_id, similarity).
func (s *Store) ANNRows(ctx context.Context, c *tx.Conn, bankID string, seeds []ANNSeed, factTypeOrder []string, topK int,
	tuning [][2]string) ([]Record, error) {
	rows := []Record{}
	err := c.Transaction(ctx, func(ctx context.Context) error {
		for _, g := range tuning {
			if _, err := c.Exec(ctx, "SET LOCAL "+g[0]+" = "+g[1]); err != nil {
				return err
			}
		}
		if _, err := c.Exec(ctx, "CREATE TEMP TABLE _ann_seeds (unit_id text, emb_text text, fact_type text) ON COMMIT DROP"); err != nil {
			return err
		}
		if _, err := c.Raw().PgConn().CopyFrom(ctx, bytes.NewReader(copyBinaryText(seeds)),
			`COPY "_ann_seeds"("unit_id", "emb_text", "fact_type") FROM STDIN (FORMAT binary) `); err != nil {
			return err
		}
		for _, ft := range factTypeOrder {
			r, err := c.Query(ctx, `
                WITH seeds AS MATERIALIZED (
                    SELECT unit_id, emb_text::vector AS emb
                    FROM _ann_seeds
                    WHERE fact_type = $2
                )
                SELECT s.unit_id       AS from_id,
                       n.id::text      AS to_id,
                       1 - n.distance  AS similarity
                FROM seeds s
                CROSS JOIN LATERAL (
                    SELECT mu.id,
                           mu.embedding <=> s.emb AS distance
                    FROM `+s.Table(ctx, "memory_units")+` mu
                    WHERE mu.bank_id = $1
                      AND mu.fact_type = $2
                      AND mu.embedding IS NOT NULL
                    ORDER BY distance
                    LIMIT $3
                ) n
                `, bankID, ft, topK)
			if err != nil {
				return err
			}
			recs, err := CollectRecords(r)
			if err != nil {
				return err
			}
			rows = append(rows, recs...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// copyBinaryText is the binary COPY stream of the seeds' three text columns.
func copyBinaryText(seeds []ANNSeed) []byte {
	var b bytes.Buffer
	b.WriteString("PGCOPY\n\xff\r\n\x00")
	b.Write(make([]byte, 8))
	for _, sd := range seeds {
		_ = binary.Write(&b, binary.BigEndian, int16(3))
		for _, v := range []string{sd.UnitID, sd.Embedding, sd.FactType} {
			_ = binary.Write(&b, binary.BigEndian, int32(len(v)))
			b.WriteString(v)
		}
	}
	_ = binary.Write(&b, binary.BigEndian, int16(-1))
	return b.Bytes()
}
