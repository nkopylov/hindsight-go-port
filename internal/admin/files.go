package admin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
)

// fileRefs are the columns that hold the keys of a bank's stored files. Hindsight deletes an
// uploaded original once it is converted (HINDSIGHT_API_FILE_DELETE_AFTER_RETAIN) and keeps its key
// on the document, so only there are missing bytes normal.
var fileRefs = []struct {
	table, column string
	mayBeGone     bool
}{
	{"attachments", "storage_key", false},
	{"documents", "file_storage_key", true},
	{"kb_documents", "storage_key", false},
	{"kb_passages", "media_key", false},
	{"kb_staged_passages", "media_key", false},
}

// chunkBase is the key of the file a file_storage row belongs to: a large file is a manifest row
// under its key and rows "<key>#chunk=NNNNNN".
const chunkBase = `regexp_replace(storage_key, '#chunk=[0-9]+$', '')`

// FilesElsewhereError refuses a command that would have to change files the database does not hold.
type FilesElsewhereError struct {
	Files int
	First string
}

func (e *FilesElsewhereError) Error() string {
	return fmt.Sprintf("%d stored file(s) are not in this database (the first: %s). If they are in S3, set "+
		"HINDSIGHT_API_FILE_STORAGE_TYPE=s3 and its settings; if they are in GCS or Azure, run this command with Hindsight's "+
		"own hindsight-admin. Nothing was changed. If their bytes are lost, "+
		"set HINDSIGHT_API_FILE_STORAGE_TYPE=native to go on without them", e.Files, e.First)
}

type fileRef struct {
	key       string
	mayBeGone bool
	stored    bool
}

// bankFileRefs are the keys under prefix that the bank's rows name, one per row.
func bankFileRefs(ctx context.Context, c *tx.Conn, schema, bankID, prefix string) ([]fileRef, error) {
	parts := make([]string, len(fileRefs))
	for i, r := range fileRefs {
		parts[i] = fmt.Sprintf("SELECT %s AS key, %t AS may_be_gone FROM ", r.column, r.mayBeGone) + storeTable(schema, r.table) +
			" WHERE bank_id = $1 AND starts_with(" + r.column + ", $2)"
	}
	return queryFileRefs(ctx, c, schema, strings.Join(parts, " UNION ALL "), bankID, prefix)
}

func queryFileRefs(ctx context.Context, c *tx.Conn, schema, keys string, args ...any) ([]fileRef, error) {
	rows, err := c.Query(ctx, "SELECT r.key, r.may_be_gone, EXISTS (SELECT 1 FROM "+storeTable(schema, "file_storage")+
		" f WHERE f.storage_key = r.key) FROM ("+keys+") r ORDER BY r.key", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fileRef
	for rows.Next() {
		var r fileRef
		if err := rows.Scan(&r.key, &r.mayBeGone, &r.stored); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func refuseMissing(refs []fileRef) error {
	missing := slices.DeleteFunc(refs, func(r fileRef) bool { return r.stored || r.mayBeGone })
	if len(missing) == 0 {
		return nil
	}
	return &FilesElsewhereError{Files: len(missing), First: missing[0].key}
}

// moveBankFiles re-keys the files the bank's rows name from one prefix to the other, points the
// rows at them and deletes what is left under the old prefix (export and import archives). A row
// whose file has no bytes keeps its key and is returned in lost. bankID is the id the rows have now.
// Files in bucket, if it is not nil, are only copied: the caller deletes the old ones after the commit.
func moveBankFiles(ctx context.Context, c *tx.Conn, bucket *filestore.S3, schema, bankID, oldPrefix, newPrefix string) (moved int64, lost []string, err error) {
	refs, err := bankFileRefs(ctx, c, schema, bankID, oldPrefix)
	if err != nil {
		return 0, nil, err
	}
	var from, to []string
	for i, r := range refs {
		target := newPrefix + strings.TrimPrefix(r.key, oldPrefix)
		if bucket != nil {
			if i > 0 && refs[i-1].key == r.key {
				continue
			}
			var missing *filestore.NotFoundError
			err := bucket.Copy(ctx, r.key, target)
			if r.stored = err == nil; err != nil && !errors.As(err, &missing) {
				return 0, nil, err
			}
		}
		if !r.stored {
			lost = append(lost, r.key)
			continue
		}
		from = append(from, r.key)
		to = append(to, target)
	}
	files := storeTable(schema, "file_storage")
	if len(from) > 0 && bucket == nil {
		// Leftovers of an earlier bank of the new id would collide.
		if _, err := c.Exec(ctx, "DELETE FROM "+files+" WHERE starts_with(storage_key, $1) AND (storage_key = ANY($2::text[]) OR "+
			chunkBase+" = ANY($2::text[]))", newPrefix, to); err != nil {
			return 0, nil, err
		}
		if _, err := c.Exec(ctx, "UPDATE "+files+" SET storage_key = $1::text || substr(storage_key, length($2::text) + 1) "+
			"WHERE starts_with(storage_key, $2::text) AND (storage_key = ANY($3::text[]) OR "+chunkBase+" = ANY($3::text[]))",
			newPrefix, oldPrefix, from); err != nil {
			return 0, nil, err
		}
	}
	if len(from) > 0 {
		for _, r := range fileRefs {
			n, err := c.RowsAffected(ctx, "UPDATE "+storeTable(schema, r.table)+" SET "+r.column+" = $1::text || substr("+r.column+
				", length($2::text) + 1) WHERE bank_id = $3 AND "+r.column+" = ANY($4::text[])", newPrefix, oldPrefix, bankID, from)
			if err != nil {
				return 0, nil, err
			}
			moved += n
		}
	}
	if bucket != nil {
		return moved, lost, nil
	}
	_, err = c.Exec(ctx, "DELETE FROM "+files+" WHERE starts_with(storage_key, $1)", oldPrefix)
	return moved, lost, err
}

// refuseAttachmentsElsewhere fails when attachments of the bank ("" is every bank) have no bytes
// in the database.
func refuseAttachmentsElsewhere(ctx context.Context, c *tx.Conn, schema, bankID string) error {
	refs, err := queryFileRefs(ctx, c, schema, "SELECT storage_key AS key, false AS may_be_gone FROM "+storeTable(schema, "attachments")+
		" WHERE $1 = '' OR bank_id = $1", bankID)
	if err != nil {
		return err
	}
	return refuseMissing(refs)
}
