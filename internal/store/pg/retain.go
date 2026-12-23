package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
)

// DocumentBase is the stored body and content hash an append concatenates onto.
type DocumentBase struct {
	OriginalText        *string           `json:"original_text"`
	ContentHash         *string           `json:"content_hash"`
	AttachmentFilenames map[string]string `json:"attachment_filenames"`
	// AppliedAppendOperationIDs is always empty on Postgres: the marks live on the operations.
	AppliedAppendOperationIDs []string `json:"applied_append_operation_ids"`
}

// ExistingChunk is a stored chunk of a document: its id, position and content hash.
type ExistingChunk struct {
	ChunkID     string  `json:"chunk_id"`
	ChunkIndex  int     `json:"chunk_index"`
	ContentHash *string `json:"content_hash"`
}

// DocumentChunkState is a stored document's version, body (when asked for), chunks and tags.
type DocumentChunkState struct {
	ContentHash  *string         `json:"content_hash"`
	OriginalText *string         `json:"original_text"`
	Chunks       []ExistingChunk `json:"chunks"`
	Tags         []string        `json:"tags"`
}

// ChunkIDOwnedByAnotherBankError is a chunk upsert that hit a chunks row of a different bank.
type ChunkIDOwnedByAnotherBankError struct{ ChunkIDs []string }

func (e *ChunkIDOwnedByAnotherBankError) Error() string {
	l := make([]any, len(e.ChunkIDs))
	for i, id := range e.ChunkIDs {
		l[i] = id
	}
	r, _ := pyfmt.Repr(l)
	return "Chunk id(s) already owned by another bank, refusing to overwrite: " + r
}

func (e *ChunkIDOwnedByAnotherBankError) PyClass() string { return "ChunkIdOwnedByAnotherBank" }

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ReadDocumentBase is the document's body and hash; nil when there is no row.
func (s *Store) ReadDocumentBase(ctx context.Context, c *tx.Conn, bankID, documentID string) (*DocumentBase, error) {
	var b DocumentBase
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT original_text, content_hash FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2",
		documentID, bankID).Scan(&b.OriginalText, &b.ContentHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.AttachmentFilenames, b.AppliedAppendOperationIDs = map[string]string{}, []string{}
	return &b, nil
}

// DocumentUpdatedAt is the document row's updated_at; nil when there is no row.
func (s *Store) DocumentUpdatedAt(ctx context.Context, c *tx.Conn, bankID, documentID string) (*time.Time, error) {
	var t time.Time
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT updated_at FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2",
		documentID, bankID).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return utcPtr(&t), nil
}

// LoadExistingChunks are the document's chunks in chunk order; chunkIndices (non-nil) limits the
// read to those positions.
func (s *Store) LoadExistingChunks(ctx context.Context, c *tx.Conn, bankID, documentID string, chunkIndices []int) ([]ExistingChunk, error) {
	only := ""
	args := []any{documentID, bankID}
	if chunkIndices != nil {
		only = "AND chunk_index = ANY($3::integer[])"
		args = append(args, chunkIndices)
	}
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
        SELECT chunk_id, chunk_index, content_hash
        FROM `+s.Table(ctx, "chunks")+`
        WHERE document_id = $1 AND bank_id = $2 `+only+`
        ORDER BY chunk_index
        `, args...)
	if err != nil {
		return nil, err
	}
	out := []ExistingChunk{}
	for rows.Next() {
		var ch ExistingChunk
		if err := rows.Scan(&ch.ChunkID, &ch.ChunkIndex, &ch.ContentHash); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, ch)
	}
	rows.Close()
	return out, rows.Err()
}

// RecoveryChunkHashes are the hashes of the chunks a crashed retain of this exact content
// committed, in chunk order without repeats; none unless the row carries contentHash.
// chunkIndices (non-nil) limits the read to those positions.
func (s *Store) RecoveryChunkHashes(ctx context.Context, c *tx.Conn, bankID, documentID, contentHash string, chunkIndices []int) ([]string, error) {
	var stored *string
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT content_hash FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2",
		documentID, bankID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (stored == nil || *stored != contentHash) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	chunks, err := s.LoadExistingChunks(ctx, c, bankID, documentID, chunkIndices)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, ch := range chunks {
		if ch.ContentHash != nil && *ch.ContentHash != "" && !seen[*ch.ContentHash] {
			seen[*ch.ContentHash] = true
			out = append(out, *ch.ContentHash)
		}
	}
	return out, nil
}

// LockDocumentForWrite creates the row if missing and row-locks it; the pre-existing hash, or
// '__pending__' for a row it created.
func (s *Store) LockDocumentForWrite(ctx context.Context, c *tx.Conn, bankID, documentID string) (*string, error) {
	t := s.Table(ctx, "documents")
	var h *string
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "INSERT INTO "+t+" (id, bank_id, original_text, content_hash) "+
		"VALUES ($1, $2, '', '__pending__') "+
		"ON CONFLICT (id, bank_id) DO UPDATE SET content_hash = "+t+".content_hash "+
		"RETURNING content_hash", documentID, bankID).Scan(&h)
	return h, err
}

// LockPendingDocument inserts a '__pending__' row if none exists, then row-locks the row.
func (s *Store) LockPendingDocument(ctx context.Context, c *tx.Conn, bankID, documentID string) error {
	t := s.Table(ctx, "documents")
	if _, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "INSERT INTO "+t+" (id, bank_id, original_text, content_hash) "+
		"VALUES ($1, $2, '', '__pending__') "+
		"ON CONFLICT (id, bank_id) DO NOTHING", documentID, bankID); err != nil {
		return err
	}
	_, err := s.LockDocumentHash(ctx, c, bankID, documentID)
	return err
}

// LockDocumentHash row-locks the document and reads its hash; nil when there is no row.
func (s *Store) LockDocumentHash(ctx context.Context, c *tx.Conn, bankID, documentID string) (*string, error) {
	var h *string
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT content_hash FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2 FOR UPDATE",
		documentID, bankID).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return h, err
}

// LoadDocumentChunks is the document's hash, tags and (includeText) body, then its chunks: the
// delta retain's base. Hash, body and tags are nil when there is no row.
func (s *Store) LoadDocumentChunks(ctx context.Context, c *tx.Conn, bankID, documentID string, includeText bool) (*DocumentChunkState, error) {
	cols := "content_hash, tags"
	if includeText {
		cols += ", original_text"
	}
	var st DocumentChunkState
	var tags []string
	dest := []any{&st.ContentHash, &tags}
	if includeText {
		dest = append(dest, &st.OriginalText)
	}
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT "+cols+" "+
		"FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2", documentID, bankID).Scan(dest...)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, err
	default:
		st.Tags = append([]string{}, tags...)
	}
	if st.Chunks, err = s.LoadExistingChunks(ctx, c, bankID, documentID, nil); err != nil {
		return nil, err
	}
	return &st, nil
}

// CurrentDocumentHash is the document's content_hash, unlocked; nil when there is no row.
func (s *Store) CurrentDocumentHash(ctx context.Context, c *tx.Conn, bankID, documentID string) (*string, error) {
	var h *string
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT content_hash FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2",
		documentID, bankID).Scan(&h)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return h, err
}

// DocumentOriginalText is the document's original_text; nil when there is no row or no text.
func (s *Store) DocumentOriginalText(ctx context.Context, c *tx.Conn, bankID, documentID string) (*string, error) {
	var t *string
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT original_text FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2",
		documentID, bankID).Scan(&t)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// CountDocumentMemories is how many memory units the document owns.
func (s *Store) CountDocumentMemories(ctx context.Context, c *tx.Conn, bankID, documentID string) (int64, error) {
	var n *int64
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "SELECT COUNT(*) FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND document_id = $2",
		bankID, documentID).Scan(&n)
	if err != nil || n == nil {
		return 0, err
	}
	return *n, nil
}

// DocumentUnitIDs is every memory id the document owns, oldest first.
func (s *Store) DocumentUnitIDs(ctx context.Context, c *tx.Conn, bankID, documentID string) ([]string, error) {
	rows, err := c.Query(ctx, `
        SELECT id::text FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1 AND document_id = $2
        ORDER BY created_at
        `, bankID, documentID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if out == nil {
		out = []string{}
	}
	return out, err
}

// DeleteDocumentUnits deletes every memory unit of the document.
func (s *Store) DeleteDocumentUnits(ctx context.Context, c *tx.Conn, bankID, documentID string) error {
	if err := s.lockMemoriesForDelete(ctx, c, bankID, "document_id = $2", documentID); err != nil {
		return err
	}
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "DELETE FROM "+s.Table(ctx, "memory_units")+" WHERE document_id = $1 AND bank_id = $2", documentID, bankID)
	return err
}

// DeleteDocumentForReplace locks the document's units in id order, drops the outgoing units'
// links in lock order, deletes the units, then the row; the row's created_at (nil without a row).
func (s *Store) DeleteDocumentForReplace(ctx context.Context, c *tx.Conn, bankID, documentID string, outgoingUnitIDs []uuid.UUID) (*time.Time, error) {
	if err := s.lockMemoriesForDelete(ctx, c, bankID, "document_id = $2", documentID); err != nil {
		return nil, err
	}
	if err := s.DeleteUnitLinks(ctx, c, bankID, outgoingUnitIDs, nil); err != nil {
		return nil, err
	}
	if err := s.DeleteDocumentUnits(ctx, c, bankID, documentID); err != nil {
		return nil, err
	}
	var created *time.Time
	err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, "DELETE FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2 RETURNING created_at",
		documentID, bankID).Scan(&created)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return utcPtr(created), err
}

// UpsertDocumentRow inserts the document row or updates it in place. retainParamsJSON is the
// json.dumps text of the params (nil for none); preservedCreatedAt nil means now().
func (s *Store) UpsertDocumentRow(ctx context.Context, c *tx.Conn, bankID, documentID string, originalText *string, contentHash string,
	retainParamsJSON *string, documentTags []string, preservedCreatedAt *time.Time) error {
	if documentTags == nil {
		documentTags = []string{}
	}
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
        INSERT INTO `+s.Table(ctx, "documents")+` (id, bank_id, original_text, content_hash, retain_params, tags, created_at, updated_at)
        VALUES ($1, $2, $3, $4, $5, $6, COALESCE($7, NOW()), NOW())
        ON CONFLICT (id, bank_id) DO UPDATE
        SET original_text = EXCLUDED.original_text,
            content_hash = EXCLUDED.content_hash,
            retain_params = EXCLUDED.retain_params,
            tags = EXCLUDED.tags,
            updated_at = NOW()
        `, documentID, bankID, originalText, contentHash, retainParamsJSON, documentTags, preservedCreatedAt)
	return err
}

// SyncDocumentAttachments drops the document's attachment rows its text no longer references
// (referenced: the sorted distinct short ids) and renames the restated ones (pairs of short id
// and filename, in the caller's order).
func (s *Store) SyncDocumentAttachments(ctx context.Context, c *tx.Conn, bankID, documentID string, referenced []string, restated [][2]string) error {
	att := s.Table(ctx, "attachments")
	var err error
	if len(referenced) > 0 {
		_, err = c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "DELETE FROM "+att+" "+
			"WHERE bank_id = $1 AND document_id = $2 AND NOT (short_id = ANY($3::text[]))", bankID, documentID, referenced)
	} else {
		_, err = c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "DELETE FROM "+att+" WHERE bank_id = $1 AND document_id = $2", bankID, documentID)
	}
	if err != nil {
		return err
	}
	for _, r := range restated {
		if _, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, "UPDATE "+att+" SET filename = $4 "+
			"WHERE bank_id = $1 AND document_id = $2 AND short_id = $3", bankID, documentID, r[0], r[1]); err != nil {
			return err
		}
	}
	return nil
}

// MemoryIDsForChunks are the ids of the experience/world memories these chunks own.
func (s *Store) MemoryIDsForChunks(ctx context.Context, c *tx.Conn, bankID string, chunkIDs []string) ([]string, error) {
	rows, err := c.Query(ctx, `
        SELECT id
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1
          AND chunk_id = ANY($2::text[])
          AND fact_type IN ('experience', 'world')
        `, bankID, chunkIDs)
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

// DeleteChunks deletes the named chunks of the bank with their memories and links, locking the
// links and then the chunks in a total order.
func (s *Store) DeleteChunks(ctx context.Context, c *tx.Conn, bankID string, chunkIDs []string) error {
	mu, ml, ch := s.Table(ctx, "memory_units"), s.Table(ctx, "memory_links"), s.Table(ctx, "chunks")
	if err := s.lockMemoriesForDelete(ctx, c, bankID, "chunk_id = ANY($2::text[])", chunkIDs); err != nil {
		return err
	}
	if _, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
        WITH target_units AS MATERIALIZED (
            SELECT id
            FROM `+mu+`
            WHERE chunk_id = ANY($1::text[])
              AND bank_id = $2
        ),
        matched_links AS MATERIALIZED (
            SELECT ml.ctid AS link_ctid
            FROM `+ml+` ml
            JOIN target_units tu ON tu.id = ml.from_unit_id
            UNION
            SELECT ml.ctid AS link_ctid
            FROM `+ml+` ml
            JOIN target_units tu ON tu.id = ml.to_unit_id
        ),
        ordered_links AS MATERIALIZED (
            SELECT ml.ctid
            FROM `+ml+` ml
            JOIN matched_links ON ml.ctid = matched_links.link_ctid
            ORDER BY
                LEAST(ml.from_unit_id, ml.to_unit_id),
                GREATEST(ml.from_unit_id, ml.to_unit_id),
                ml.link_type,
                COALESCE(ml.entity_id, '00000000-0000-0000-0000-000000000000'::uuid),
                -- Breaks the tie between the two rows of a pair written both ways, which
                -- otherwise lock in either order (#6051). Same order as ops.delete_unit_links.
                ml.from_unit_id
            FOR UPDATE OF ml
        )
        DELETE FROM `+ml+` ml
        USING ordered_links ol
        WHERE ml.ctid = ol.ctid
        `, chunkIDs, bankID); err != nil {
		return err
	}
	_, err := c.Prepared(pgx.QueryExecModeExec).Exec(ctx, `
        WITH ordered_chunks AS MATERIALIZED (
            SELECT chunk_id
            FROM `+ch+`
            WHERE chunk_id = ANY($1::text[])
              AND bank_id = $2
            ORDER BY chunk_id
            FOR UPDATE
        )
        DELETE FROM `+ch+` c
        USING ordered_chunks oc
        WHERE c.chunk_id = oc.chunk_id
        `, chunkIDs, bankID)
	return err
}

// ChunkRows are the column arrays of a chunk upsert, one entry per chunk.
type ChunkRows struct {
	ChunkIDs, DocumentIDs, BankIDs, Texts []string
	Indices                               []int
	ContentHashes                         []string
}

// BulkUpsertChunks writes the chunk rows, overwriting a same-id row only when it belongs to the
// same bank; a row of another bank fails the write with ChunkIDOwnedByAnotherBankError.
func (s *Store) BulkUpsertChunks(ctx context.Context, c *tx.Conn, r ChunkRows) error {
	table := s.Table(ctx, "chunks")
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
            INSERT INTO `+table+` (chunk_id, document_id, bank_id, chunk_text, chunk_index, content_hash)
            SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::integer[], $6::text[])
            ON CONFLICT (chunk_id) DO UPDATE SET
                chunk_text = EXCLUDED.chunk_text,
                chunk_index = EXCLUDED.chunk_index,
                content_hash = EXCLUDED.content_hash
            WHERE `+table+`.bank_id = EXCLUDED.bank_id
            RETURNING chunk_id
            `, r.ChunkIDs, r.DocumentIDs, r.BankIDs, r.Texts, r.Indices, r.ContentHashes)
	if err != nil {
		return err
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(written) == len(r.ChunkIDs) {
		return nil
	}
	got := map[string]bool{}
	for _, id := range written {
		got[id] = true
	}
	var skipped []string
	seen := map[string]bool{}
	for _, id := range r.ChunkIDs {
		if !got[id] && !seen[id] {
			seen[id] = true
			skipped = append(skipped, id)
		}
	}
	slices.Sort(skipped)
	return &ChunkIDOwnedByAnotherBankError{ChunkIDs: skipped}
}

// UnitEmbeddings are (id, embedding as pgvector text, fact_type) of the bank's units in unitIDs,
// by id.
func (s *Store) UnitEmbeddings(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]Record, error) {
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
        SELECT id::text, embedding::text, fact_type
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1 AND id = ANY($2::uuid[])
        ORDER BY id
        `, bankID, unitIDs)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

// SearchVectorExpr is the SQL that builds search_vector for the text search backend over the
// given column expressions ("" leaves one out); "" when the backend keeps no vector.
func SearchVectorExpr(extension, nativeLanguage string, nativeInline bool, cols ...string) string {
	var parts []string
	for _, c := range cols {
		if c != "" {
			parts = append(parts, "COALESCE("+c+", '')")
		}
	}
	combined := strings.Join(parts, " || ' ' || ")
	switch {
	case extension == "vchord":
		return "tokenize(" + combined + ", 'llmlingua2')::bm25_catalog.bm25vector"
	case extension == "native" && nativeInline:
		return "to_tsvector('" + nativeLanguage + "'::regconfig, " + combined + ")"
	}
	return ""
}

// FactRows are the column arrays of a fact insert, one entry per fact; JSON columns hold
// json.dumps text, embeddings the pgvector literal.
type FactRows struct {
	Texts          []string
	Embeddings     []string
	EventDates     []*time.Time
	OccurredStarts []*time.Time
	OccurredEnds   []*time.Time
	MentionedAts   []*time.Time
	Contexts       []string
	FactTypes      []string
	MetadataJSONs  []string
	ChunkIDs       []*string
	DocumentIDs    []*string
	TagsJSONs      []string
	ScopesJSONs    []*string
	TextSignals    []*string
	AttachmentIDs  []string
}

// InsertFactsBatch inserts the facts in one statement and returns their ids in input order;
// searchVector is the SearchVectorExpr over the input columns, "" to leave search_vector out.
func (s *Store) InsertFactsBatch(ctx context.Context, c *tx.Conn, bankID string, f FactRows, searchVector string) ([]string, error) {
	svCol, svVal := "", ""
	if searchVector != "" {
		svCol = ", search_vector"
		svVal = ",\n                    " + searchVector
	}
	rows, err := c.Prepared(pgx.QueryExecModeExec).Query(ctx, `
            WITH input_data AS (
                SELECT * FROM unnest(
                    $2::text[], $3::vector[], $4::timestamptz[], $5::timestamptz[], $6::timestamptz[], $7::timestamptz[],
                    $8::text[], $9::text[], $10::jsonb[], $11::text[], $12::text[], $13::jsonb[], $14::jsonb[], $15::text[],
                    $16::jsonb[]
                ) AS t(text, embedding, event_date, occurred_start, occurred_end, mentioned_at,
                       context, fact_type, metadata, chunk_id, document_id, tags_json,
                       observation_scopes_json, text_signals, attachment_ids_json)
            )
            INSERT INTO `+s.Table(ctx, "memory_units")+` (bank_id, text, embedding, event_date, occurred_start, occurred_end, mentioned_at,
                                 context, fact_type, metadata, chunk_id, document_id, tags,
                                 observation_scopes, text_signals, attachment_ids`+svCol+`)
            SELECT
                $1,
                text, embedding, event_date, occurred_start, occurred_end, mentioned_at,
                context, fact_type, metadata, chunk_id, document_id,
                COALESCE(
                    (SELECT array_agg(elem) FROM jsonb_array_elements_text(tags_json) AS elem),
                    '{}'::varchar[]
                ),
                observation_scopes_json,
                text_signals,
                -- Same jsonb-array-to-text[] shape as `+"`tags`"+` just above: asyncpg
                -- does not bind a list-of-lists to text[][], so each row's ids
                -- travel as a JSON array and are unpacked here.
                COALESCE(
                    (SELECT array_agg(elem) FROM jsonb_array_elements_text(attachment_ids_json) AS elem),
                    '{}'::text[]
                )`+svVal+`
            FROM input_data
            RETURNING id
        `, bankID, f.Texts, f.Embeddings, f.EventDates, f.OccurredStarts, f.OccurredEnds, f.MentionedAts,
		f.Contexts, f.FactTypes, f.MetadataJSONs, f.ChunkIDs, f.DocumentIDs, f.TagsJSONs, f.ScopesJSONs, f.TextSignals,
		f.AttachmentIDs)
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

// ScanQuery is the subset of a memories scan retain uses: one bank, optional fact types and
// document, a page of Limit rows after the keyset PageToken.
type ScanQuery struct {
	BankID     string
	FactTypes  []string
	DocumentID *string
	Limit      int
	PageToken  string
}

// decodeScanToken reads a keyset token "<created_at iso>|<id>"; empty or malformed means start.
func decodeScanToken(token string) (time.Time, string, bool) {
	at, id, found := strings.Cut(token, "|")
	if !found {
		return time.Time{}, "", false
	}
	d, err := pyiso.FromISOFormat(at)
	u, uerr := uuid.Parse(id)
	if err != nil || uerr != nil {
		return time.Time{}, "", false
	}
	t := d.Time()
	if !d.Aware {
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	return t, u.String(), true
}

// ScanMemories is one page of the bank's stored memories in (created_at, id) order, and the
// next page's token ("" when the walk is exhausted).
func (s *Store) ScanMemories(ctx context.Context, c *tx.Conn, q ScanQuery) ([]Record, string, error) {
	if q.Limit <= 0 {
		return nil, "", nil
	}
	where := []string{"bank_id = $1"}
	params := []any{q.BankID}
	if len(q.FactTypes) > 0 {
		params = append(params, q.FactTypes)
		where = append(where, "fact_type = ANY($"+strconv.Itoa(len(params))+")")
	}
	if q.DocumentID != nil {
		params = append(params, *q.DocumentID)
		where = append(where, "document_id = $"+strconv.Itoa(len(params)))
	}
	if at, id, ok := decodeScanToken(q.PageToken); ok {
		params = append(params, at, id)
		a, u := strconv.Itoa(len(params)-1), strconv.Itoa(len(params))
		where = append(where, "(created_at > $"+a+" OR (created_at = $"+a+" AND id > $"+u+"))")
	}
	params = append(params, q.Limit, 0)
	rows, err := c.Query(ctx, `
        SELECT `+storedMemoryColumns+`
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE `+strings.Join(where, " AND ")+`
        ORDER BY created_at, id
        LIMIT $`+strconv.Itoa(len(params)-1)+` OFFSET $`+strconv.Itoa(len(params))+`
        `, params...)
	if err != nil {
		return nil, "", err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(recs) == q.Limit {
		last := recs[len(recs)-1]
		next = IsoOrEmpty(last.Get("created_at")) + "|" + fmt.Sprint(last.Get("id"))
	}
	return recs, next, nil
}
