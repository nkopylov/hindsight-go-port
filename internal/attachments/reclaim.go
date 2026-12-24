package attachments

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

const (
	// ReclaimGrace is how old an unreferenced attachment must be: a retain run inline has finished by then.
	ReclaimGrace         = 24 * time.Hour
	inFlightRetainMargin = time.Hour // attachments are stored before their retain is queued
)

// chunkBase is the key of the file a file_storage row belongs to.
const chunkBase = `regexp_replace(storage_key, '#chunk=[0-9]+$', '')`

func queryStrings(ctx context.Context, c *tx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := c.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Reclaim deletes the bank's attachments stored from after until before that their
// document's text does not reference, with their files, and counts them (dryRun: only counts). The files are in
// bucket, or in the database if it is nil.
func Reclaim(ctx context.Context, c *tx.Conn, bucket *filestore.Bucket, schema, bankID string, after, before time.Time, dryRun bool) (int64, error) {
	attachments := pg.TableExplicit("attachments", schema)
	var inFlight *time.Time
	if err := c.QueryRow(ctx, "SELECT MIN(created_at) FROM "+pg.TableExplicit("async_operations", schema)+" "+
		"WHERE bank_id = $1 AND status IN ('pending', 'processing') "+
		"AND operation_type IN ('retain', 'batch_retain', 'file_convert_retain')", bankID).Scan(&inFlight); err != nil {
		return 0, err
	}
	if inFlight != nil {
		if t := inFlight.Add(-inFlightRetainMargin); t.Before(before) {
			before = t
		}
	}
	docs, err := queryStrings(ctx, c, "SELECT DISTINCT document_id FROM "+attachments+" WHERE bank_id = $1 AND created_at >= $2 AND created_at < $3", bankID, after, before)
	if err != nil {
		return 0, err
	}
	const unreferenced = " WHERE bank_id = $1 AND document_id = $2 AND created_at >= $3 AND created_at < $4 AND NOT (short_id = ANY($5::text[]))"
	var removed int64
	for _, doc := range docs {
		var exists bool
		var text *string
		if err := c.QueryRow(ctx, "SELECT count(*) > 0, max(original_text) FROM "+pg.TableExplicit("documents", schema)+
			" WHERE bank_id = $1 AND id = $2", bankID, doc).Scan(&exists, &text); err != nil {
			return removed, err
		}
		if exists && text == nil {
			continue // what the document shows cannot be told
		}
		shown := []string{}
		if text != nil {
			shown = append(shown, PlaceholderIDs(*text)...)
		}
		if dryRun {
			var n int64
			if err := c.QueryRow(ctx, "SELECT count(*) FROM "+attachments+unreferenced, bankID, doc, after, before, shown).Scan(&n); err != nil {
				return removed, err
			}
			removed += n
			continue
		}
		var n int
		var unnamed []string
		err := c.Transaction(ctx, func(ctx context.Context) error {
			keys, err := queryStrings(ctx, c, "DELETE FROM "+attachments+unreferenced+" RETURNING storage_key", bankID, doc, after, before, shown)
			if err != nil || len(keys) == 0 {
				return err
			}
			n = len(keys)
			if bucket != nil {
				unnamed, err = pg.New(fq.Names{Configured: schema}).UnnamedStorageKeys(ctx, c, bankID, keys)
				return err
			}
			_, err = c.Exec(ctx, "DELETE FROM "+pg.TableExplicit("file_storage", schema)+
				" WHERE (storage_key = ANY($2::text[]) OR "+chunkBase+" = ANY($2::text[]))"+
				" AND NOT EXISTS (SELECT 1 FROM "+attachments+" a WHERE a.bank_id = $1 AND a.storage_key IN (file_storage.storage_key, "+
				"regexp_replace(file_storage.storage_key, '#chunk=[0-9]+$', '')))", bankID, keys)
			return err
		})
		if err != nil {
			return removed, err
		}
		removed += int64(n)
		for _, key := range unnamed {
			if err := bucket.Delete(ctx, key); err != nil {
				slog.WarnContext(ctx, "Could not delete stored file "+key+"; row is gone", "error", err)
			}
		}
	}
	return removed, nil
}
