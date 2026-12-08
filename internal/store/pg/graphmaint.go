package pg

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// RelinkVictim is a queued unit still alive for relinking: its event_date (nil when unset) and
// its embedding in pgvector text form (nil when unset).
type RelinkVictim struct {
	ID        string
	EventDate *time.Time
	FactType  string
	Embedding *string
}

// ClaimGraphMaintenanceBatch stamps up to limit of the bank's oldest claimable relink queue rows
// (never claimed, or claimed before staleBefore) with claimedAt, locking them in unit order, and
// returns their unit ids.
func (s *Store) ClaimGraphMaintenanceBatch(ctx context.Context, c *tx.Conn, bankID string, limit int, claimedAt, staleBefore time.Time) ([]string, error) {
	table := s.Table(ctx, "graph_maintenance_queue")
	rows, err := c.Query(ctx, `
            WITH chosen AS MATERIALIZED (
                SELECT bank_id, unit_id FROM `+table+`
                WHERE bank_id = $1 AND (claimed_at IS NULL OR claimed_at < $4)
                ORDER BY enqueued_at
                LIMIT $2
            ),
            locked AS (
                SELECT q.bank_id, q.unit_id
                FROM `+table+` q
                JOIN chosen c ON c.bank_id = q.bank_id AND c.unit_id = q.unit_id
                WHERE q.claimed_at IS NULL OR q.claimed_at < $4
                ORDER BY q.unit_id
                FOR UPDATE OF q SKIP LOCKED
            )
            UPDATE `+table+` q SET claimed_at = $3
            FROM locked l
            WHERE q.bank_id = l.bank_id AND q.unit_id = l.unit_id
            RETURNING q.unit_id
            `, bankID, limit, claimedAt, staleBefore)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out, nil
}

// FinishGraphMaintenanceBatch deletes the claimed relink queue rows that still carry claimedAt
// (a row re-queued since the claim keeps its place).
func (s *Store) FinishGraphMaintenanceBatch(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string, claimedAt time.Time) error {
	sorted := slices.Clone(unitIDs)
	slices.Sort(sorted)
	_, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "graph_maintenance_queue")+
		" WHERE bank_id = $1 AND unit_id = ANY($2::uuid[]) AND claimed_at = $3", bankID, sorted, claimedAt)
	return err
}

// RelinkVictims are the experience and world units among unitIDs that still exist in the bank.
func (s *Store) RelinkVictims(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]RelinkVictim, error) {
	rows, err := c.Query(ctx, `
        SELECT id::text AS id, event_date, fact_type, embedding::text AS embedding
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE id = ANY($1::uuid[])
          AND bank_id = $2
          AND fact_type IN ('experience', 'world')
        `, unitIDs, bankID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RelinkVictim, error) {
		var v RelinkVictim
		err := r.Scan(&v.ID, &v.EventDate, &v.FactType, &v.Embedding)
		return v, err
	})
}

// OutgoingLinkCounts are the units' outgoing temporal and semantic link counts, keyed by
// [unit id, link type].
func (s *Store) OutgoingLinkCounts(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[[2]string]int, error) {
	rows, err := c.Query(ctx, `
        SELECT from_unit_id, link_type, COUNT(*) AS cnt
        FROM `+s.Table(ctx, "memory_links")+`
        WHERE from_unit_id = ANY($1::uuid[])
          AND bank_id = $2
          AND link_type IN ('temporal', 'semantic')
        GROUP BY from_unit_id, link_type
        `, unitIDs, bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[[2]string]int{}
	for rows.Next() {
		var id uuid.UUID
		var linkType string
		var n int64
		if err := rows.Scan(&id, &linkType, &n); err != nil {
			return nil, err
		}
		counts[[2]string{id.String(), linkType}] = int(n)
	}
	return counts, rows.Err()
}

// ClaimEntityMaintenanceBatch deletes up to limit of the bank's oldest entity prune queue rows,
// locking them in entity order, and returns their entity ids.
func (s *Store) ClaimEntityMaintenanceBatch(ctx context.Context, c *tx.Conn, bankID string, limit int) ([]uuid.UUID, error) {
	table := s.Table(ctx, "entity_maintenance_queue")
	rows, err := c.Query(ctx, `
            WITH chosen AS MATERIALIZED (
                SELECT bank_id, entity_id FROM `+table+`
                WHERE bank_id = $1
                ORDER BY enqueued_at
                LIMIT $2
            ),
            locked AS (
                SELECT q.bank_id, q.entity_id
                FROM `+table+` q
                JOIN chosen c ON c.bank_id = q.bank_id AND c.entity_id = q.entity_id
                ORDER BY q.entity_id
                FOR UPDATE OF q
            )
            DELETE FROM `+table+` q
            USING locked l
            WHERE q.bank_id = l.bank_id AND q.entity_id = l.entity_id
            RETURNING q.entity_id
            `, bankID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// PruneOrphanEntities deletes the candidates of the bank no unit posts any more (their
// cooccurrences cascade), locking them in id order; it returns the number deleted.
func (s *Store) PruneOrphanEntities(ctx context.Context, c *tx.Conn, bankID string, entityIDs []uuid.UUID) (int, error) {
	entities := s.Table(ctx, "entities")
	tag, err := c.Exec(ctx, `
            WITH victims AS (
                SELECT e.id
                FROM `+entities+` e
                WHERE e.bank_id = $1
                  AND e.id = ANY($2::uuid[])
                  AND NOT EXISTS (
                      SELECT 1 FROM `+s.Table(ctx, "unit_entities")+` ue WHERE ue.entity_id = e.id
                  )
                ORDER BY e.id
                FOR UPDATE
            )
            DELETE FROM `+entities+` e
            USING victims v
            WHERE e.id = v.id
            `, bankID, uuidTexts(entityIDs))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// PruneStaleCooccurrences deletes the cooccurrences incident to the candidates that no unit
// witnesses any more, locking them in (entity_id_1, entity_id_2) order; it returns the number
// deleted.
func (s *Store) PruneStaleCooccurrences(ctx context.Context, c *tx.Conn, entityIDs []uuid.UUID) (int, error) {
	ec, ue := s.Table(ctx, "entity_cooccurrences"), s.Table(ctx, "unit_entities")
	tag, err := c.Exec(ctx, `
            WITH incident AS MATERIALIZED (
                SELECT c.entity_id_1, c.entity_id_2
                FROM `+ec+` c
                WHERE c.entity_id_1 = ANY($1::uuid[])
                UNION
                SELECT c.entity_id_1, c.entity_id_2
                FROM `+ec+` c
                WHERE c.entity_id_2 = ANY($1::uuid[])
            ),
            live AS MATERIALIZED (
                SELECT LEAST(s.entity_id, u.entity_id) AS e1,
                       GREATEST(s.entity_id, u.entity_id) AS e2
                FROM `+ue+` s
                JOIN `+ue+` u ON u.unit_id = s.unit_id
                                 AND u.entity_id <> s.entity_id
                WHERE s.entity_id = ANY($1::uuid[])
            ),
            victims AS (
                SELECT c.entity_id_1, c.entity_id_2
                FROM incident i
                JOIN `+ec+` c
                  ON c.entity_id_1 = i.entity_id_1 AND c.entity_id_2 = i.entity_id_2
                WHERE NOT EXISTS (
                    SELECT 1 FROM live l
                    WHERE l.e1 = c.entity_id_1 AND l.e2 = c.entity_id_2
                )
                ORDER BY c.entity_id_1, c.entity_id_2
                FOR UPDATE OF c
            )
            DELETE FROM `+ec+` c
            USING victims v
            WHERE c.entity_id_1 = v.entity_id_1
              AND c.entity_id_2 = v.entity_id_2
            `, uuidTexts(entityIDs))
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
