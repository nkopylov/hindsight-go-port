package pg

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// enqueueLookupChunk bounds the unit ids of one entity-posting release.
const enqueueLookupChunk = 500

// EnqueueGraphMaintenanceAtCommit queues unitIDs for relinking as the last statement before the
// transaction commits (at once without a transaction), merged with the transaction's other
// queueing for the bank so the queue's row locks are taken in one sorted pass.
func (s *Store) EnqueueGraphMaintenanceAtCommit(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID) error {
	table := s.Table(ctx, "graph_maintenance_queue")
	return tx.BeforeCommit(ctx, c, "graph_maintenance:"+table+":"+bankID, unitIDs, compareUUID,
		func(ctx context.Context, c *tx.Conn, ids []uuid.UUID) error {
			return enqueueGraphMaintenance(ctx, c, table, bankID, ids)
		})
}

func enqueueGraphMaintenance(ctx context.Context, c *tx.Conn, table, bankID string, unitIDs []uuid.UUID) error {
	if len(unitIDs) == 0 {
		return nil
	}
	_, err := c.Exec(ctx, `
            INSERT INTO `+table+` (bank_id, unit_id)
            SELECT $1, v FROM unnest($2::uuid[]) AS t(v)
            ON CONFLICT (bank_id, unit_id)
                DO UPDATE SET claimed_at = NULL
            `, bankID, uuidTexts(sortedUUIDSet(unitIDs)))
	return err
}

// EnqueueRelinkVictims queues, at commit, the surviving units whose outgoing temporal or
// semantic links point at affectedUnitIDs (and with includeAffected the affected units too). It
// must run before the links go. It returns the number of distinct units queued.
func (s *Store) EnqueueRelinkVictims(ctx context.Context, c *tx.Conn, bankID string, affectedUnitIDs []uuid.UUID, includeAffected bool) (int, error) {
	if len(affectedUnitIDs) == 0 {
		return 0, nil
	}
	affected := make(map[uuid.UUID]bool, len(affectedUnitIDs))
	for _, id := range affectedUnitIDs {
		affected[id] = true
	}
	rows, err := c.Query(ctx, `
        SELECT DISTINCT from_unit_id
        FROM `+s.Table(ctx, "memory_links")+`
        WHERE to_unit_id = ANY($1::uuid[])
          AND bank_id = $2
          AND link_type IN ('temporal', 'semantic')
        `, uuidTexts(affectedUnitIDs), bankID)
	if err != nil {
		return 0, err
	}
	froms, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}
	victims := map[uuid.UUID]bool{}
	for _, id := range froms {
		if !affected[id] {
			victims[id] = true
		}
	}
	if includeAffected {
		for _, id := range affectedUnitIDs {
			victims[id] = true
		}
	}
	if len(victims) == 0 {
		return 0, nil
	}
	ids := make([]uuid.UUID, 0, len(victims))
	for id := range victims {
		ids = append(ids, id)
	}
	if err := s.EnqueueGraphMaintenanceAtCommit(ctx, c, bankID, ids); err != nil {
		return 0, err
	}
	slog.DebugContext(ctx, fmt.Sprintf("[GRAPH_MAINT] Enqueued %d relink victims in bank=%s (%d units affected)",
		len(victims), bankID, len(affectedUnitIDs)))
	return len(victims), nil
}

// EnqueueEntityPruneCandidates queues the entities affectedUnitIDs post as prune candidates and
// gives back the mention_count those postings contributed, in chunks of sorted unit ids. It must
// run before the units or their postings go. It returns the number of entities queued.
func (s *Store) EnqueueEntityPruneCandidates(ctx context.Context, c *tx.Conn, bankID string, affectedUnitIDs []uuid.UUID) (int, error) {
	if len(affectedUnitIDs) == 0 {
		return 0, nil
	}
	units := append([]uuid.UUID(nil), affectedUnitIDs...)
	slices.SortStableFunc(units, compareUUID)
	enqueued := 0
	for start := 0; start < len(units); start += enqueueLookupChunk {
		n, err := s.ReleaseEntityPostings(ctx, c, bankID, units[start:min(start+enqueueLookupChunk, len(units))])
		if err != nil {
			return 0, err
		}
		enqueued += n
	}
	return enqueued, nil
}

// ReleaseEntityPostings locks the units, then queues the entities their postings name and
// decrements each entity's mention_count by its postings among them. Four statements, locking
// memory rows, then queue rows, then entity rows, each in ascending id order.
func (s *Store) ReleaseEntityPostings(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID) (int, error) {
	queue, entities := s.Table(ctx, "entity_maintenance_queue"), s.Table(ctx, "entities")
	if _, err := c.Exec(ctx, "SELECT id FROM "+s.Table(ctx, "memory_units")+" WHERE id = ANY($1::uuid[]) ORDER BY id FOR NO KEY UPDATE",
		uuidTexts(unitIDs)); err != nil {
		return 0, err
	}
	rows, err := c.Query(ctx, `
            SELECT entity_id, COUNT(*) AS n
            FROM `+s.Table(ctx, "unit_entities")+`
            WHERE unit_id = ANY($1::uuid[])
            GROUP BY entity_id
            ORDER BY entity_id
            `, uuidTexts(unitIDs))
	if err != nil {
		return 0, err
	}
	var entityIDs []uuid.UUID
	var counts []int64
	for rows.Next() {
		var id uuid.UUID
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return 0, err
		}
		entityIDs, counts = append(entityIDs, id), append(counts, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(entityIDs) == 0 {
		return 0, nil
	}
	if _, err := c.Exec(ctx, `
            INSERT INTO `+queue+` (bank_id, entity_id)
            SELECT $1, v FROM unnest($2::uuid[]) AS t(v)
            ON CONFLICT (bank_id, entity_id)
                DO UPDATE SET enqueued_at = `+queue+`.enqueued_at
            `, bankID, uuidTexts(entityIDs)); err != nil {
		return 0, err
	}
	tag, err := c.Exec(ctx, `
            UPDATE `+entities+` e
            SET mention_count = GREATEST(e.mention_count - v.n, 0)
            FROM (
                SELECT l.id, d.n
                FROM `+entities+` l
                JOIN unnest($2::uuid[], $3::bigint[]) AS d(id, n) ON d.id = l.id
                WHERE l.bank_id = $1
                ORDER BY l.id
                FOR UPDATE OF l
            ) v
            WHERE e.id = v.id
            `, bankID, uuidTexts(entityIDs), counts)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// DeleteUnitLinks deletes every link from or to unitIDs, except those of keepLinkTypes, locking
// the links first in the order every link writer uses.
func (s *Store) DeleteUnitLinks(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID, keepLinkTypes []string) error {
	if len(unitIDs) == 0 {
		return nil
	}
	table := s.Table(ctx, "memory_links")
	keep := ""
	args := []any{uuidTexts(unitIDs), bankID}
	if len(keepLinkTypes) > 0 {
		keep = "WHERE NOT (ml.link_type = ANY($3::text[]))"
		args = append(args, keepLinkTypes)
	}
	_, err := c.Exec(ctx, `
            WITH matched_links AS MATERIALIZED (
                SELECT ctid AS link_ctid FROM `+table+` WHERE from_unit_id = ANY($1::uuid[]) AND bank_id = $2
                UNION
                SELECT ctid AS link_ctid FROM `+table+` WHERE to_unit_id = ANY($1::uuid[]) AND bank_id = $2
            ),
            ordered_links AS MATERIALIZED (
                SELECT ml.ctid
                FROM `+table+` ml
                JOIN matched_links ON ml.ctid = matched_links.link_ctid
                `+keep+`
                ORDER BY
                    LEAST(ml.from_unit_id, ml.to_unit_id),
                    GREATEST(ml.from_unit_id, ml.to_unit_id),
                    ml.link_type,
                    COALESCE(ml.entity_id, '00000000-0000-0000-0000-000000000000'::uuid),
                    -- Without this the key ties for a pair written both ways (x->y and
                    -- y->x), so two writers could lock the pair's rows in opposite
                    -- orders and deadlock (#6051). Must stay in step with retain.py.
                    ml.from_unit_id
                FOR UPDATE OF ml
            )
            DELETE FROM `+table+` ml
            USING ordered_links ol
            WHERE ml.ctid = ol.ctid
            `, args...)
	return err
}
