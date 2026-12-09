package pg

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// relabelChunk bounds the id list of one relabel statement.
const relabelChunk = 1000

// UnitLabels are a memory's stored tags, metadata and observation scopes; Metadata and Scopes
// are decoded JSON (nil for NULL).
type UnitLabels struct {
	ID       uuid.UUID
	FactType string
	Tags     []string
	Metadata any
	Scopes   any
}

// DocumentUnitLabels are the labels of every memory the document owns, in the order the
// database returns them.
func (s *Store) DocumentUnitLabels(ctx context.Context, c *tx.Conn, bankID, documentID string) ([]UnitLabels, error) {
	rows, err := c.Query(ctx, `
        SELECT id, fact_type, tags, metadata, observation_scopes
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1 AND document_id = $2
        `, bankID, documentID)
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	out := make([]UnitLabels, len(recs))
	for i, rec := range recs {
		u := UnitLabels{ID: rec.Get("id").(uuid.UUID), FactType: fmt.Sprint(rec.Get("fact_type"))}
		if l, ok := rec.Get("tags").([]any); ok {
			u.Tags = make([]string, len(l))
			for k, t := range l {
				u.Tags[k] = fmt.Sprint(t)
			}
		}
		if u.Metadata, err = decodeJSONColumn(rec.Get("metadata")); err != nil {
			return nil, err
		}
		if u.Scopes, err = decodeJSONColumn(rec.Get("observation_scopes")); err != nil {
			return nil, err
		}
		out[i] = u
	}
	return out, nil
}

func decodeJSONColumn(raw any) (any, error) {
	text, ok := raw.(string)
	if !ok {
		return nil, nil
	}
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return text, nil
	}
	return v, nil
}

// RelabelUnits writes tags, metadata and observation scopes onto the document's units in ids,
// relabelChunk ids per statement; it returns the number of rows updated.
func (s *Store) RelabelUnits(ctx context.Context, c *tx.Conn, bankID, documentID string, tags []string,
	metadataJSON string, scopesJSON *string, ids []uuid.UUID) (int, error) {
	n := 0
	for start := 0; start < len(ids); start += relabelChunk {
		tag, err := c.Exec(ctx, `
                UPDATE `+s.Table(ctx, "memory_units")+`
                SET tags = $3, metadata = $4, observation_scopes = $5, updated_at = NOW()
                WHERE bank_id = $1 AND document_id = $2 AND id = ANY($6::uuid[])
                `, bankID, documentID, tags, metadataJSON, scopesJSON, uuidTexts(ids[start:min(start+relabelChunk, len(ids))]))
		if err != nil {
			return 0, err
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

// RelabelUnread writes the document labels onto the document's units that are not in read (a
// unit inserted after the labels were read); it returns the number of rows updated.
func (s *Store) RelabelUnread(ctx context.Context, c *tx.Conn, bankID, documentID string, tags []string,
	metadataJSON string, scopesJSON *string, read []uuid.UUID) (int, error) {
	args := []any{bankID, documentID, tags, metadataJSON, scopesJSON}
	var clauses []string
	for start := 0; start < len(read); start += relabelChunk {
		clauses = append(clauses, "AND id != ALL($"+strconv.Itoa(6+len(clauses))+"::uuid[])")
		args = append(args, uuidTexts(read[start:min(start+relabelChunk, len(read))]))
	}
	tag, err := c.Exec(ctx, `
        UPDATE `+s.Table(ctx, "memory_units")+`
        SET tags = $3, metadata = $4, observation_scopes = $5, updated_at = NOW()
        WHERE bank_id = $1 AND document_id = $2 `+strings.Join(clauses, " ")+`
        `, args...)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// MarkConsolidated stamps consolidated_at (consolidation_failed_at when failed) on the units
// with when; a nil when clears it on world and experience units only.
func (s *Store) MarkConsolidated(ctx context.Context, c *tx.Conn, bankID string, ids []uuid.UUID, when *time.Time, failed bool) error {
	if len(ids) == 0 {
		return nil
	}
	column := "consolidated_at"
	if failed {
		column = "consolidation_failed_at"
	}
	guard := ""
	if when == nil {
		guard = " AND fact_type IN ('experience', 'world')"
	}
	_, err := c.Exec(ctx, `
        UPDATE `+s.Table(ctx, "memory_units")+`
        SET `+column+` = $1
        WHERE bank_id = $2 AND id = ANY($3::uuid[])`+guard+`
        `, when, bankID, uuidTexts(ids))
	return err
}
