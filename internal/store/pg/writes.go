package pg

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
)

// SourcedObservation is an observation and the ids of the facts it was consolidated from.
type SourcedObservation struct {
	ID      string
	Sources []string
}

// ObservationsForSources are the bank's observations consolidated from any of unitIDs.
func (s *Store) ObservationsForSources(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID) ([]SourcedObservation, error) {
	if len(unitIDs) == 0 {
		return nil, nil
	}
	rows, err := c.Query(ctx, `
            SELECT id, source_memory_ids
            FROM `+s.Table(ctx, "memory_units")+`
            WHERE bank_id = $1
              AND fact_type = 'observation'
              AND source_memory_ids && $2::uuid[]
            `, bankID, uuidTexts(unitIDs))
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	out := make([]SourcedObservation, len(recs))
	for i, r := range recs {
		out[i].ID = r.Get("id").(uuid.UUID).String()
		srcs, _ := r.Get("source_memory_ids").([]any)
		out[i].Sources = make([]string, len(srcs))
		for j, src := range srcs {
			if id, ok := src.(uuid.UUID); ok {
				out[i].Sources[j] = id.String()
			} else {
				out[i].Sources[j] = "None"
			}
		}
	}
	return out, nil
}

// DeleteStaleObservationsForMemories deletes the observations consolidated from factIDs before
// the facts go, and requeues their surviving sources for consolidation; it must run inside the
// transaction that deletes the facts. It returns the number of observations deleted.
func (s *Store) DeleteStaleObservationsForMemories(ctx context.Context, c *tx.Conn, bankID string, factIDs []uuid.UUID, changes *history.ObservationChanges) (int, error) {
	if len(factIDs) == 0 {
		return 0, nil
	}
	return s.DeleteStaleObservations(ctx, c, bankID, factIDs, nil, changes)
}

// DeleteStaleObservations is the sweep: it locks the facts, alsoLock, the observations citing the
// facts and their surviving co-sources in one id order, deletes the observations and their
// history, and clears consolidated_at on the surviving world/experience sources. The removed
// observations are noted on changes (nil: not tracked).
func (s *Store) DeleteStaleObservations(ctx context.Context, c *tx.Conn, bankID string, factIDs, alsoLock []uuid.UUID, changes *history.ObservationChanges) (int, error) {
	if len(factIDs) == 0 && len(alsoLock) == 0 {
		return 0, nil
	}
	deleted := make(map[string]bool, len(factIDs))
	swept := make([]string, len(factIDs))
	for i, f := range factIDs {
		deleted[f.String()] = true
		swept[i] = f.String()
	}

	// Read again under the lock until nothing new turns up: a consolidation may commit an
	// observation citing the facts between the read and the lock.
	var affected []SourcedObservation
	var obsIDs, remaining []uuid.UUID
	locked := map[uuid.UUID]bool{}
	for {
		var err error
		if affected, err = s.ObservationsForSources(ctx, c, bankID, factIDs); err != nil {
			return 0, err
		}
		obsIDs = make([]uuid.UUID, len(affected))
		seen := map[string]bool{}
		remaining = nil
		for i, o := range affected {
			if obsIDs[i], err = uuid.Parse(o.ID); err != nil {
				return 0, err
			}
			for _, src := range o.Sources {
				if deleted[src] || seen[src] {
					continue
				}
				id, err := uuid.Parse(src)
				if err != nil {
					return 0, err
				}
				remaining = append(remaining, id)
				seen[src] = true
			}
		}

		toLock := slices.DeleteFunc(sortedUUIDSet(factIDs, alsoLock, obsIDs, remaining), func(id uuid.UUID) bool { return locked[id] })
		if len(toLock) == 0 {
			break
		}
		for start := 0; start < len(toLock); start += 1000 {
			rows, err := c.Query(ctx, "SELECT id FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND id = ANY($2::uuid[]) "+
				"ORDER BY id FOR NO KEY UPDATE", bankID, uuidTexts(toLock[start:min(start+1000, len(toLock))]))
			if err != nil {
				return 0, err
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return 0, err
			}
		}
		for _, id := range toLock {
			locked[id] = true
		}
	}
	for _, o := range affected {
		changes.NoteRemoved(o.ID, o.Sources)
	}
	changes.NoteSwept(swept...)
	if len(obsIDs) == 0 {
		return 0, nil
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "memory_units")+" WHERE id = ANY($1::uuid[])", uuidTexts(obsIDs)); err != nil {
		return 0, err
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "observation_history")+" WHERE bank_id = $1 AND observation_id = ANY($2::uuid[])",
		bankID, uuidTexts(obsIDs)); err != nil {
		return 0, err
	}
	if len(remaining) > 0 {
		if _, err := c.Exec(ctx, `
            UPDATE `+s.Table(ctx, "memory_units")+`
            SET consolidated_at = NULL
            WHERE id = ANY($1::uuid[])
              AND fact_type IN ('experience', 'world')
            `, uuidTexts(remaining)); err != nil {
			return 0, err
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[OBSERVATIONS] Deleted %d observations, reset %d source memories for re-consolidation in bank %s",
		len(obsIDs), len(remaining), bankID))
	return len(obsIDs), nil
}

func compareUUID(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }

// sortedUUIDSet is the union of the lists, sorted as UUIDs compare.
func sortedUUIDSet(lists ...[]uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, l := range lists {
		out = append(out, l...)
	}
	slices.SortStableFunc(out, compareUUID)
	return slices.Compact(out)
}

// uuidTexts is ids in canonical text form, the form a uuid[] parameter is bound in.
func uuidTexts(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}
