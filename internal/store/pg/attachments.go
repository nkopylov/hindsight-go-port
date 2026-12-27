package pg

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// Attachment is one row of a document's attachments.
type Attachment struct {
	Hash       string
	ShortID    string
	MediaType  string
	ByteSize   int64
	StorageKey string
	Kind       string
	Filename   *string
}

// AttachmentRef is attachments a memory or chunk names, by short id, and the document they belong to.
type AttachmentRef struct {
	DocumentID *string
	IDs        []string
}

const attachmentColumns = "attachment_hash, short_id, media_type, byte_size, storage_key, kind, filename"

func scanAttachment(row pgx.CollectableRow) (a Attachment, err error) {
	err = row.Scan(&a.Hash, &a.ShortID, &a.MediaType, &a.ByteSize, &a.StorageKey, &a.Kind, &a.Filename)
	return a, err
}

// StoredAttachmentHashes are those of hashes the document already carries.
func (s *Store) StoredAttachmentHashes(ctx context.Context, c *tx.Conn, bankID, documentID string, hashes []string) (map[string]bool, error) {
	rows, err := c.Query(ctx, "SELECT attachment_hash FROM "+s.Table(ctx, "attachments")+
		" WHERE bank_id = $1 AND document_id = $2 AND attachment_hash = ANY($3::text[])", bankID, documentID, hashes)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, h := range found {
		out[h] = true
	}
	return out, nil
}

// InsertAttachment records an attachment of the document; one it already carries stays as it is.
func (s *Store) InsertAttachment(ctx context.Context, c *tx.Conn, bankID, documentID string, a Attachment) error {
	_, err := c.Exec(ctx, "INSERT INTO "+s.Table(ctx, "attachments")+
		" (bank_id, document_id, attachment_hash, short_id, media_type, byte_size, storage_key, kind, filename)"+
		" VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)"+
		" ON CONFLICT (bank_id, document_id, attachment_hash) DO NOTHING",
		bankID, documentID, a.Hash, a.ShortID, a.MediaType, a.ByteSize, a.StorageKey, a.Kind, a.Filename)
	return err
}

// DeleteAttachments deletes a document's attachments with those short ids and returns where their bytes are stored.
func (s *Store) DeleteAttachments(ctx context.Context, c *tx.Conn, bankID, documentID string, ids []string) ([]string, error) {
	rows, err := c.Query(ctx, "DELETE FROM "+s.Names.Table(ctx, "attachments")+
		" WHERE bank_id = $1 AND document_id = $2 AND short_id = ANY($3::text[]) RETURNING storage_key", bankID, documentID, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// BankAttachments resolves short ids within the bank. Several documents may carry the same one: the
// given document's own is taken first, else the oldest.
func (s *Store) BankAttachments(ctx context.Context, c *tx.Conn, bankID string, ids []string, documentID *string) (map[string]Attachment, error) {
	rows, err := c.Query(ctx, "SELECT "+attachmentColumns+" FROM "+s.Table(ctx, "attachments")+
		" WHERE bank_id = $1 AND short_id = ANY($2::text[])"+
		" ORDER BY CASE WHEN document_id = $3 THEN 0 ELSE 1 END, created_at, attachment_hash", bankID, ids, documentID)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, scanAttachment)
	if err != nil {
		return nil, err
	}
	out := map[string]Attachment{}
	for _, a := range all {
		if _, ok := out[a.ShortID]; !ok {
			out[a.ShortID] = a
		}
	}
	return out, nil
}

// AttachmentDocuments is the tags of each of the bank's documents that carry the attachment.
func (s *Store) AttachmentDocuments(ctx context.Context, c *tx.Conn, bankID, id string) ([][]string, error) {
	rows, err := c.Query(ctx, "SELECT d.tags FROM "+s.Table(ctx, "attachments")+" a JOIN "+s.Table(ctx, "documents")+
		" d ON d.bank_id = a.bank_id AND d.id = a.document_id WHERE a.bank_id = $1 AND a.short_id = $2", bankID, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[[]string])
}

// DocumentAttachments are the attachments of each document, oldest first.
func (s *Store) DocumentAttachments(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) (map[string][]Attachment, error) {
	rows, err := c.Query(ctx, "SELECT document_id, "+attachmentColumns+" FROM "+s.Table(ctx, "attachments")+
		" WHERE bank_id = $1 AND document_id = ANY($2::text[]) ORDER BY document_id, created_at", bankID, documentIDs)
	if err != nil {
		return nil, err
	}
	out := map[string][]Attachment{}
	var doc string
	var a Attachment
	_, err = pgx.ForEachRow(rows, []any{&doc, &a.Hash, &a.ShortID, &a.MediaType, &a.ByteSize, &a.StorageKey, &a.Kind, &a.Filename}, func() error {
		out[doc] = append(out[doc], a)
		return nil
	})
	return out, err
}

// MemoryAttachmentRefs are the attachments the memories were extracted from; a memory with none is left out.
func (s *Store) MemoryAttachmentRefs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]AttachmentRef, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, "SELECT id::text AS id, document_id, attachment_ids FROM "+s.Table(ctx, "memory_units")+
		" WHERE bank_id = $1 AND id = ANY($2::uuid[])", bankID, unitIDs)
	if err != nil {
		return nil, err
	}
	out := map[string]AttachmentRef{}
	var id string
	var ref AttachmentRef
	_, err = pgx.ForEachRow(rows, []any{&id, &ref.DocumentID, &ref.IDs}, func() error {
		if len(ref.IDs) > 0 {
			out[id] = ref
		}
		return nil
	})
	return out, err
}

// ObservationAttachmentRefs are the attachments behind each observation: those of its source memories.
func (s *Store) ObservationAttachmentRefs(ctx context.Context, c *tx.Conn, bankID string, observationIDs []string) (map[string][]AttachmentRef, error) {
	var one int
	err := c.QueryRow(ctx, "SELECT 1 WHERE EXISTS (SELECT 1 FROM "+s.Table(ctx, "attachments")+" WHERE bank_id = $1)", bankID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, "SELECT id::text, source_memory_ids::text[] FROM "+s.Table(ctx, "memory_units")+
		" WHERE bank_id = $1 AND id = ANY($2::uuid[]) AND source_memory_ids IS NOT NULL", bankID, observationIDs)
	if err != nil {
		return nil, err
	}
	sources := map[string][]string{}
	var all []string
	var id string
	var from []string
	if _, err = pgx.ForEachRow(rows, []any{&id, &from}, func() error {
		sources[id] = from
		all = append(all, from...)
		return nil
	}); err != nil || len(all) == 0 {
		return nil, err
	}
	bySource, err := s.MemoryAttachmentRefs(ctx, c, bankID, all)
	if err != nil {
		return nil, err
	}
	out := map[string][]AttachmentRef{}
	for id, from := range sources {
		for _, m := range from {
			if ref, ok := bySource[m]; ok {
				out[id] = append(out[id], ref)
			}
		}
	}
	return out, nil
}

// UnnamedStorageKeys are those of keys no attachment of the bank is stored under, each once.
func (s *Store) UnnamedStorageKeys(ctx context.Context, c *tx.Conn, bankID string, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := c.Query(ctx, "SELECT DISTINCT storage_key FROM "+s.Table(ctx, "attachments")+
		" WHERE bank_id = $1 AND storage_key = ANY($2::text[])", bankID, keys)
	if err != nil {
		return nil, err
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		if !containsString(named, k) && !containsString(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}
