package pg

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// MemoryAttachmentRefsSQL reads each memory's document id and attachment ids.
func (s *Store) MemoryAttachmentRefsSQL(ctx context.Context, bankID string, unitIDs []string) Statement {
	return Statement{SQL: "SELECT id::text AS id, document_id, attachment_ids FROM " + s.Table(ctx, "memory_units") + " " +
		"WHERE bank_id = $1 AND id = ANY($2::uuid[])", Args: []any{bankID, unitIDs}}
}

// BankHasAttachmentsSQL probes whether the bank has retained any attachment.
func (s *Store) BankHasAttachmentsSQL(ctx context.Context, bankID string) Statement {
	return Statement{SQL: "SELECT 1 WHERE EXISTS (SELECT 1 FROM " + s.Table(ctx, "attachments") + " WHERE bank_id = $1)",
		Args: []any{bankID}}
}

// RecallAttachmentRefs reads the attachment ids of unitIDs and, when observationIDs is not
// empty, probes the bank for attachments. It reports whether any memory names an attachment or
// the probe found one.
func (s *Store) RecallAttachmentRefs(ctx context.Context, c *tx.Conn, bankID string, unitIDs, observationIDs []string) (bool, error) {
	found := false
	if len(unitIDs) > 0 {
		recs, err := fetchRecall(ctx, c, s.MemoryAttachmentRefsSQL(ctx, bankID, unitIDs))
		if err != nil {
			return false, err
		}
		for _, r := range recs {
			if l, ok := r.Get("attachment_ids").([]any); ok && len(l) > 0 {
				found = true
			}
		}
	}
	if len(observationIDs) > 0 {
		recs, err := fetchRecall(ctx, c, s.BankHasAttachmentsSQL(ctx, bankID))
		if err != nil {
			return false, err
		}
		if len(recs) > 0 {
			found = true
		}
	}
	return found, nil
}
