package pg

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// EntityCandidate is an entity a resolution probe returned for QueryText.
type EntityCandidate struct {
	ID            string
	CanonicalName string
	LastSeen      *time.Time
	MentionCount  *int64
	QueryText     string
	// EntityKind is set by ProbeExactEntities only.
	EntityKind string
}

// MissingEntity is an existing entity whose lowercased name equals InputName's.
type MissingEntity struct {
	ID            string
	CanonicalName string
	NameLower     string
	InputName     string
}

// EntityMentionStat is one entity's deferred stat increment.
type EntityMentionStat struct {
	EntityID string
	Count    int
	MaxDate  *time.Time
}

// EntityCooccurrenceStat is one pair's deferred co-occurrence increment.
type EntityCooccurrenceStat struct {
	EntityID1, EntityID2 string
	Count                int
	LastCooccurred       time.Time
}

// HasPgTrgm reports whether the pg_trgm extension is installed.
func (s *Store) HasPgTrgm(ctx context.Context, c *tx.Conn) (bool, error) {
	var ok bool
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm')").Scan(&ok)
	return ok, err
}

func scanCandidates(rows pgx.Rows, err error, withKind bool) ([]EntityCandidate, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EntityCandidate
	for rows.Next() {
		var c EntityCandidate
		var id uuid.UUID
		var metadata any
		dest := []any{&id, &c.CanonicalName, &metadata, &c.LastSeen, &c.MentionCount}
		if withKind {
			dest = append(dest, &c.EntityKind)
		}
		if err := rows.Scan(append(dest, &c.QueryText)...); err != nil {
			return nil, err
		}
		c.ID = id.String()
		out = append(out, c)
	}
	return out, rows.Err()
}

// ProbeExactEntities is the exact case-insensitive lookup of texts, with each row's entity_kind.
func (s *Store) ProbeExactEntities(ctx context.Context, c *tx.Conn, bankID string, texts []string) ([]EntityCandidate, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
                        SELECT e.id, e.canonical_name, e.metadata, e.last_seen, e.mention_count,
                               e.entity_kind, q.query_text
                        FROM unnest($2::text[]) AS q(query_text)
                        JOIN `+s.Table(ctx, "entities")+` e ON (
                            e.bank_id = $1
                            AND LOWER(e.canonical_name) = LOWER(q.query_text)
                        )
                        `, bankID, texts)
	return scanCandidates(rows, err, true)
}

// ProbeTrigramEntities returns, per text, the at most limit non-label entities whose lowercased
// name is trigram-similar to it, most similar first and equal similarities in lowercased-name
// order (P2-DV-15).
func (s *Store) ProbeTrigramEntities(ctx context.Context, c *tx.Conn, bankID string, texts []string, limit int) ([]EntityCandidate, error) {
	rows, err := c.Query(ctx, `
                        SELECT c.id, c.canonical_name, c.metadata, c.last_seen, c.mention_count,
                               q.query_text
                        FROM unnest($2::text[]) AS q(query_text)
                        CROSS JOIN LATERAL (
                            SELECT e.id, e.canonical_name, e.metadata, e.last_seen, e.mention_count
                            FROM `+s.Table(ctx, "entities")+` e
                            WHERE e.bank_id = $1
                              AND e.entity_kind != 'label'
                              AND LOWER(e.canonical_name) % LOWER(q.query_text)
                            ORDER BY similarity(LOWER(e.canonical_name), LOWER(q.query_text)) DESC, LOWER(e.canonical_name), e.canonical_name
                            LIMIT $3
                        ) c
                        `, bankID, texts, limit)
	return scanCandidates(rows, err, false)
}

// EntityCooccurrencePairs are the co-occurrence rows touching any of ids.
func (s *Store) EntityCooccurrencePairs(ctx context.Context, c *tx.Conn, ids []string) ([][2]string, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
                    SELECT ec.entity_id_1, ec.entity_id_2
                    FROM `+s.Table(ctx, "entity_cooccurrences")+` ec
                    WHERE ec.entity_id_1 = ANY($1::uuid[])
                       OR ec.entity_id_2 = ANY($1::uuid[])
                    `, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var a, b uuid.UUID
		if err := rows.Scan(&a, &b); err != nil {
			return nil, err
		}
		out = append(out, [2]string{a.String(), b.String()})
	}
	return out, rows.Err()
}

// BulkInsertEntities inserts the names that do not exist yet (mention_count 0, first/last seen
// the date or now()) and maps LOWER(canonical_name) of each inserted row to its id.
func (s *Store) BulkInsertEntities(ctx context.Context, c *tx.Conn, bankID string, names []string, dates []*time.Time, kinds []string) (map[string]string, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
            INSERT INTO `+s.Table(ctx, "entities")+` (bank_id, canonical_name, first_seen, last_seen, mention_count, entity_kind)
            SELECT $1, name, COALESCE(event_date, now()), COALESCE(event_date, now()), 0, kind
            FROM unnest($2::text[], $3::timestamptz[], $4::text[]) AS t(name, event_date, kind)
            ORDER BY LOWER(name)
            ON CONFLICT (bank_id, LOWER(canonical_name))
            DO NOTHING
            RETURNING id, LOWER(canonical_name) AS name_lower
            `, bankID, names, dates, kinds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id uuid.UUID
		var lower string
		if err := rows.Scan(&id, &lower); err != nil {
			return nil, err
		}
		out[lower] = id.String()
	}
	return out, rows.Err()
}

// FetchMissingEntityIDs returns the bank's entities whose lowercased name equals that of one of
// names, each with the input name it matched.
func (s *Store) FetchMissingEntityIDs(ctx context.Context, c *tx.Conn, bankID string, names []string) ([]MissingEntity, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
            SELECT e.id, e.canonical_name, LOWER(e.canonical_name) AS name_lower, inputs.input_name
            FROM `+s.Table(ctx, "entities")+` e
            JOIN (
                SELECT LOWER(n) AS input_name_lower, n AS input_name
                FROM unnest($2::text[]) AS n
            ) AS inputs ON LOWER(e.canonical_name) = inputs.input_name_lower
            WHERE e.bank_id = $1
            `, bankID, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MissingEntity
	for rows.Next() {
		var m MissingEntity
		var id uuid.UUID
		if err := rows.Scan(&id, &m.CanonicalName, &m.NameLower, &m.InputName); err != nil {
			return nil, err
		}
		m.ID = id.String()
		out = append(out, m)
	}
	return out, rows.Err()
}

// BulkReassertEntities locks the entities that still exist (FOR KEY SHARE until commit) and
// re-creates the ones already deleted, with their resolved name and kind.
func (s *Store) BulkReassertEntities(ctx context.Context, c *tx.Conn, bankID string, ids, names, kinds []string) error {
	table := s.Table(ctx, "entities")
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
            WITH locked AS (
                SELECT id FROM `+table+`
                WHERE id = ANY($2::uuid[])
                ORDER BY id
                FOR KEY SHARE
            )
            INSERT INTO `+table+` (id, bank_id, canonical_name, entity_kind)
            SELECT t.entity_id, $1, t.canonical_name, t.entity_kind
            FROM unnest($2::uuid[], $3::text[], $4::text[]) AS t(entity_id, canonical_name, entity_kind)
            WHERE t.entity_id NOT IN (SELECT id FROM locked)
            ON CONFLICT DO NOTHING
            `, bankID, ids, names, kinds)
	return err
}

// BulkInsertUnitEntities inserts the (unit, entity) postings, existing ones ignored.
func (s *Store) BulkInsertUnitEntities(ctx context.Context, c *tx.Conn, unitIDs, entityIDs []string) error {
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
            INSERT INTO `+s.Table(ctx, "unit_entities")+` (unit_id, entity_id)
            SELECT u, e FROM unnest($1::uuid[], $2::uuid[]) AS t(u, e)
            ON CONFLICT DO NOTHING
            `, unitIDs, entityIDs)
	return err
}

// FlushEntityMentionStats adds the mention counts and advances last_seen, one statement per
// entity in the given order, sent as one pipeline.
func (s *Store) FlushEntityMentionStats(ctx context.Context, c *tx.Conn, stats []EntityMentionStat) error {
	query := `
                    UPDATE ` + s.Table(ctx, "entities") + ` SET
                        mention_count = mention_count + $2,
                        last_seen     = GREATEST(last_seen, $3)
                    WHERE id = $1::uuid
                    `
	b := &pgx.Batch{}
	for _, st := range stats {
		b.Queue(query, st.EntityID, st.Count, st.MaxDate)
	}
	return c.Raw().SendBatch(ctx, b).Close()
}

// FlushEntityCooccurrences upserts the pair counts and last co-occurrence times, one statement
// per pair in the given order, sent as one pipeline.
func (s *Store) FlushEntityCooccurrences(ctx context.Context, c *tx.Conn, pairs []EntityCooccurrenceStat) error {
	table := s.Table(ctx, "entity_cooccurrences")
	query := `
                    INSERT INTO ` + table + `
                        (entity_id_1, entity_id_2, cooccurrence_count, last_cooccurred)
                    VALUES ($1, $2, $3, $4)
                    ON CONFLICT (entity_id_1, entity_id_2)
                    DO UPDATE SET
                        cooccurrence_count = ` + table + `.cooccurrence_count + EXCLUDED.cooccurrence_count,
                        last_cooccurred    = GREATEST(` + table + `.last_cooccurred, EXCLUDED.last_cooccurred)
                    `
	b := &pgx.Batch{}
	for _, p := range pairs {
		id1, err := uuid.Parse(p.EntityID1)
		if err != nil {
			return err
		}
		id2, err := uuid.Parse(p.EntityID2)
		if err != nil {
			return err
		}
		b.Queue(query, id1, id2, p.Count, p.LastCooccurred)
	}
	return c.Raw().SendBatch(ctx, b).Close()
}

// LockEntitiesForUpdate locks the entities ids, ascending, FOR NO KEY UPDATE.
func (s *Store) LockEntitiesForUpdate(ctx context.Context, c *tx.Conn, ids []string) error {
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "SELECT id FROM "+s.Table(ctx, "entities")+" WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE", ids)
	return err
}
