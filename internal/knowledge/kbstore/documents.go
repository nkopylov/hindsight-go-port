package kbstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

const docColumns = "document_id, filename, content_type, media_type, size_bytes, storage_key, content_hash, status, error, " +
	"passage_count, tags, created_at, updated_at, source_document_id, content_tokens"

func docDest(d *kb.Document) []any {
	return []any{&d.ID, &d.Filename, &d.ContentType, &d.MediaType, &d.SizeBytes, &d.StorageKey, &d.ContentHash, &d.Status, &d.Error,
		&d.PassageCount, &d.Tags, &d.CreatedAt, &d.UpdatedAt, &d.SourceDocumentID, &d.ContentTokens}
}

func normalizeDoc(d *kb.Document) {
	for _, t := range []*time.Time{d.CreatedAt, d.UpdatedAt} {
		if t != nil {
			*t = t.UTC()
		}
	}
}

func scanDocument(row pgx.CollectableRow) (kb.Document, error) {
	var d kb.Document
	err := row.Scan(docDest(&d)...)
	normalizeDoc(&d)
	return d, err
}

func queryDocuments(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]kb.Document, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDocument)
}

// GetDocuments returns the documents found among ids.
func (s *Store) GetDocuments(ctx context.Context, bankID string, ids []string) (map[string]kb.Document, error) {
	out := map[string]kb.Document{}
	if len(ids) == 0 {
		return out, nil
	}
	return out, s.with(ctx, func(c *pool.Conn) error {
		docs, err := queryDocuments(ctx, c.Conn, "SELECT "+docColumns+" FROM "+s.table(ctx, "kb_documents")+
			" WHERE bank_id = $1 AND document_id = ANY($2::text[])", bankID, ids)
		for _, d := range docs {
			out[d.ID] = d
		}
		return err
	})
}

// PutDocuments inserts or replaces the documents' rows, their passages untouched.
func (s *Store) PutDocuments(ctx context.Context, bankID string, docs []kb.Document) (map[string]*string, error) {
	out := map[string]*string{}
	if len(docs) == 0 {
		return out, nil
	}
	type row struct {
		DocumentID       string       `json:"document_id"`
		Filename         *string      `json:"filename"`
		ContentType      string       `json:"content_type"`
		MediaType        kb.MediaType `json:"media_type"`
		SizeBytes        int64        `json:"size_bytes"`
		StorageKey       *string      `json:"storage_key"`
		ContentHash      string       `json:"content_hash"`
		Status           kb.Status    `json:"status"`
		Tags             []string     `json:"tags"`
		SourceDocumentID *string      `json:"source_document_id"`
		ContentTokens    int          `json:"content_tokens"`
	}
	input := make([]row, len(docs))
	for i, d := range docs {
		out[d.ID] = nil
		input[i] = row{d.ID, d.Filename, d.ContentType, d.MediaType, d.SizeBytes, d.StorageKey, d.ContentHash, d.Status,
			append([]string{}, d.Tags...), d.SourceDocumentID, d.ContentTokens}
	}
	// Every batch write locks rows in document_id order, so overlapping batches cannot deadlock.
	slices.SortStableFunc(input, func(a, b row) int { return cmp.Compare(a.DocumentID, b.DocumentID) })
	data, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	table := s.table(ctx, "kb_documents")
	return out, s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, `
            WITH input AS (
                SELECT * FROM jsonb_to_recordset($2::text::jsonb) AS x(document_id text, filename text,
                    content_type text, media_type text, size_bytes bigint, storage_key text,
                    content_hash text, status text, tags jsonb, source_document_id text,
                    content_tokens bigint)
            ),
            previous AS (
                SELECT d.document_id, d.storage_key FROM `+table+` d
                WHERE d.bank_id = $1 AND d.document_id IN (SELECT document_id FROM input)
            ),
            upsert AS (
                INSERT INTO `+table+` (bank_id, document_id, filename, content_type, media_type, size_bytes,
                    storage_key, content_hash, status, error, tags, source_document_id, content_tokens)
                SELECT $1, document_id, filename, content_type, media_type, size_bytes, storage_key,
                    content_hash, status, NULL, ARRAY(SELECT jsonb_array_elements_text(tags)),
                    source_document_id, content_tokens
                FROM input
                ON CONFLICT (bank_id, document_id) DO UPDATE SET
                    filename = EXCLUDED.filename,
                    content_type = EXCLUDED.content_type, media_type = EXCLUDED.media_type,
                    size_bytes = EXCLUDED.size_bytes, storage_key = EXCLUDED.storage_key,
                    content_hash = EXCLUDED.content_hash, status = EXCLUDED.status, error = NULL,
                    tags = EXCLUDED.tags, source_document_id = EXCLUDED.source_document_id,
                    content_tokens = EXCLUDED.content_tokens, updated_at = now()
            )
            SELECT document_id, storage_key FROM previous`, bankID, string(data))
		if err != nil {
			return err
		}
		return eachKey(rows, out)
	})
}

func eachKey(rows pgx.Rows, into map[string]*string) error {
	var id string
	var key *string
	_, err := pgx.ForEachRow(rows, []any{&id, &key}, func() error {
		into[id] = key
		return nil
	})
	return err
}

// ListDocuments is one page of the bank's documents, last changed first.
func (s *Store) ListDocuments(ctx context.Context, bankID string, f kb.DocumentFilter) (kb.DocumentPage, error) {
	args := []any{bankID}
	where := "bank_id = $1"
	if f.Query != nil && *f.Query != "" {
		args = append(args, "%"+like.Escape(*f.Query)+"%")
		where += fmt.Sprintf(" AND (document_id ILIKE $%[1]d ESCAPE '!' OR filename ILIKE $%[1]d ESCAPE '!')", len(args))
	}
	if f.Status != nil && *f.Status != "" {
		args = append(args, *f.Status)
		where += fmt.Sprintf(" AND status = $%d", len(args))
	}
	if f.MediaType != nil && *f.MediaType != "" {
		args = append(args, *f.MediaType)
		where += fmt.Sprintf(" AND media_type = $%d", len(args))
	}
	if len(f.Tags) > 0 {
		args = append(args, f.Tags)
		where += fmt.Sprintf(" AND tags && $%d::text[]", len(args))
	}
	from := " FROM " + s.table(ctx, "kb_documents") + " WHERE " + where
	var page kb.DocumentPage
	err := s.with(ctx, func(c *pool.Conn) error {
		if err := c.QueryRow(ctx, "SELECT COUNT(*)"+from, args...).Scan(&page.Total); err != nil {
			return err
		}
		var err error
		page.Documents, err = queryDocuments(ctx, c.Conn, "SELECT "+docColumns+from+
			fmt.Sprintf(" ORDER BY updated_at DESC, document_id LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2),
			append(args, f.Limit, f.Offset)...)
		return err
	})
	return page, err
}

// SetStatuses sets the documents' statuses and errors and returns the documents it reached; one
// set to failed also loses what it had staged.
func (s *Store) SetStatuses(ctx context.Context, bankID string, updates []kb.StatusUpdate) ([]string, error) {
	out := []string{}
	if len(updates) == 0 {
		return out, nil
	}
	n := len(updates)
	ids, statuses, errs, keys, drop := make([]string, n), make([]string, n), make([]*string, n), make([]*string, n), make([]bool, n)
	for i, u := range updates {
		ids[i], statuses[i], errs[i], keys[i], drop[i] = u.DocumentID, string(u.Status), u.Error, u.StorageKey, u.DropFile
	}
	table := s.table(ctx, "kb_documents")
	err := s.transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		rows, err := c.Query(ctx, `
            WITH locked AS (
                SELECT document_id FROM `+table+`
                WHERE bank_id = $1 AND document_id = ANY($2::text[]) ORDER BY document_id FOR UPDATE
            )
            UPDATE `+table+` d SET status = u.status, error = u.error, updated_at = now(),
                storage_key = CASE WHEN u.drop_file THEN NULL ELSE d.storage_key END
            FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::bool[])
                AS u(document_id, status, error, key, drop_file)
            WHERE d.bank_id = $1 AND d.document_id = u.document_id
                AND d.document_id IN (SELECT document_id FROM locked)
                AND (u.key IS NULL OR d.storage_key = u.key)
            RETURNING d.document_id, d.status`, bankID, ids, statuses, errs, keys, drop)
		if err != nil {
			return err
		}
		var id, status string
		var failed []string
		if _, err := pgx.ForEachRow(rows, []any{&id, &status}, func() error {
			out = append(out, id)
			if status == string(kb.Failed) {
				failed = append(failed, id)
			}
			return nil
		}); err != nil || len(failed) == 0 {
			return err
		}
		_, err = c.Exec(ctx, "DELETE FROM "+s.table(ctx, "kb_staged_passages")+
			" WHERE bank_id = $1 AND document_id = ANY($2::text[])", bankID, failed)
		return err
	})
	return out, err
}

// DerivedDocuments lists, per document, those an ingestion strategy split it into.
func (s *Store) DerivedDocuments(ctx context.Context, bankID string, ids []string) (map[string][]string, error) {
	out := make(map[string][]string, len(ids))
	for _, id := range ids {
		out[id] = []string{}
	}
	if len(ids) == 0 {
		return out, nil
	}
	return out, s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, "SELECT source_document_id, document_id FROM "+s.table(ctx, "kb_documents")+
			" WHERE bank_id = $1 AND source_document_id = ANY($2::text[]) ORDER BY document_id", bankID, ids)
		if err != nil {
			return err
		}
		var source, id string
		_, err = pgx.ForEachRow(rows, []any{&source, &id}, func() error {
			out[source] = append(out[source], id)
			return nil
		})
		return err
	})
}

// DeleteDocuments deletes the documents with their passages and returns what it deleted.
func (s *Store) DeleteDocuments(ctx context.Context, bankID string, ids []string) (docs []kb.Document, err error) {
	if len(ids) == 0 {
		return []kb.Document{}, nil
	}
	table := s.table(ctx, "kb_documents")
	err = s.with(ctx, func(c *pool.Conn) error {
		docs, err = queryDocuments(ctx, c.Conn, "DELETE FROM "+table+" WHERE bank_id = $1 AND document_id IN ("+
			"SELECT document_id FROM "+table+" WHERE bank_id = $1 AND document_id = ANY($2::text[]) "+
			"ORDER BY document_id FOR UPDATE) RETURNING "+docColumns, bankID, ids)
		return err
	})
	return docs, err
}

// DeleteSomeDocuments deletes up to limit documents, skipping any another transaction holds.
func (s *Store) DeleteSomeDocuments(ctx context.Context, bankID string, limit int) (n int, err error) {
	table := s.table(ctx, "kb_documents")
	err = s.with(ctx, func(c *pool.Conn) error {
		// MATERIALIZED and joined: as IN (SELECT ... LIMIT ... SKIP LOCKED) Postgres picks anew per row.
		return c.QueryRow(ctx, "WITH picked AS MATERIALIZED (SELECT document_id FROM "+table+" WHERE bank_id = $1 "+
			"ORDER BY document_id LIMIT $2 FOR UPDATE SKIP LOCKED), "+
			"gone AS (DELETE FROM "+table+" t USING picked p WHERE t.bank_id = $1 "+
			"AND t.document_id = p.document_id RETURNING 1) SELECT count(*) FROM gone", bankID, limit).Scan(&n)
	})
	return n, err
}

// ListTags is one page of the bank's distinct tags, most used first; * in pattern is a wildcard.
func (s *Store) ListTags(ctx context.Context, bankID string, pattern *string, limit, offset int) (kb.TagPage, error) {
	var match *string
	if pattern != nil && *pattern != "" {
		p := strings.ReplaceAll(like.Escape(*pattern), "*", "%")
		match = &p
	}
	from := " FROM (SELECT unnest(tags) AS tag FROM " + s.table(ctx, "kb_documents") +
		" WHERE bank_id = $1) t WHERE ($2::text IS NULL OR tag ILIKE $2 ESCAPE '!')"
	var page kb.TagPage
	err := s.with(ctx, func(c *pool.Conn) error {
		if err := c.QueryRow(ctx, "SELECT COUNT(DISTINCT tag)"+from, bankID, match).Scan(&page.Total); err != nil {
			return err
		}
		rows, err := c.Query(ctx, "SELECT tag, COUNT(*) AS documents"+from+
			" GROUP BY tag ORDER BY documents DESC, tag ASC LIMIT $3 OFFSET $4", bankID, match, limit, offset)
		if err != nil {
			return err
		}
		page.Tags, err = pgx.CollectRows(rows, pgx.RowToStructByPos[kb.TagCount])
		return err
	})
	return page, err
}

// BankStats counts the documents and passages of each bank.
func (s *Store) BankStats(ctx context.Context, bankIDs []string) (map[string]kb.BankStats, error) {
	out := make(map[string]kb.BankStats, len(bankIDs))
	for _, b := range bankIDs {
		out[b] = kb.BankStats{ByMediaType: map[string]int{}}
	}
	if len(bankIDs) == 0 {
		return out, nil
	}
	return out, s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, `SELECT bank_id, media_type, status, COUNT(*) AS documents,
                COALESCE(SUM(passage_count), 0) AS passages,
                COALESCE(SUM(content_tokens) FILTER (WHERE passage_count > 0), 0)::bigint AS content_tokens,
                MAX(updated_at) AS last_at
            FROM `+s.table(ctx, "kb_documents")+` WHERE bank_id = ANY($1::text[])
            GROUP BY bank_id, media_type, status`, bankIDs)
		if err != nil {
			return err
		}
		var bank, media, status string
		var docs, passages, tokens int
		var last time.Time
		_, err = pgx.ForEachRow(rows, []any{&bank, &media, &status, &docs, &passages, &tokens, &last}, func() error {
			b := out[bank]
			b.DocumentCount += docs
			b.PassageCount += passages
			b.ContentTokens += tokens
			b.ByMediaType[media] += docs
			if b.LastDocumentAt == nil || last.After(*b.LastDocumentAt) {
				at := last.UTC()
				b.LastDocumentAt = &at
			}
			switch kb.Status(status) {
			case kb.Ready:
				b.ReadyCount += docs
			case kb.Failed:
				b.FailedCount += docs
			default:
				b.PendingCount += docs
			}
			out[bank] = b
			return nil
		})
		return err
	})
}

// Timeseries counts the documents created since since and their passages, per hour or day.
func (s *Store) Timeseries(ctx context.Context, bankID string, since time.Time, trunc string, mediaType *string) ([]kb.TimeBucket, error) {
	if trunc != "hour" && trunc != "day" {
		return nil, errors.New("trunc must be 'hour' or 'day'")
	}
	var out []kb.TimeBucket
	err := s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, `SELECT date_trunc('`+trunc+`', created_at) AS t, COUNT(*) AS documents,
                COALESCE(SUM(passage_count), 0) AS passages
            FROM `+s.table(ctx, "kb_documents")+` WHERE bank_id = $1 AND created_at >= $2
              AND ($3::text IS NULL OR media_type = $3)
            GROUP BY t ORDER BY t`, bankID, since, mediaType)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (kb.TimeBucket, error) {
			var b kb.TimeBucket
			err := row.Scan(&b.Time, &b.Documents, &b.Passages)
			b.Time = b.Time.UTC()
			return b, err
		})
		return err
	})
	return out, err
}
