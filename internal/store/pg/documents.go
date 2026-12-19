package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// DocumentSearchCap bounds what a q search counts and serves.
const DocumentSearchCap = 1000

// observationsViaSourceMatchSQL matches observation rows whose sources satisfy
// sourceColumn = $sourcePlaceholder (and bank_id = $bankPlaceholder when it is non-zero).
func (s *Store) observationsViaSourceMatchSQL(ctx context.Context, sourceColumn string, sourcePlaceholder, bankPlaceholder int) (string, error) {
	if sourceColumn != "document_id" && sourceColumn != "chunk_id" {
		return "", &ValueError{Msg: fmt.Sprintf("Unsupported source_column: '%s'", sourceColumn)}
	}
	bankClause := ""
	if bankPlaceholder != 0 {
		bankClause = fmt.Sprintf(" AND bank_id = $%d", bankPlaceholder)
	}
	return fmt.Sprintf("source_memory_ids && (SELECT array_agg(id) FROM %s WHERE %s = $%d%s)",
		s.Table(ctx, "memory_units"), sourceColumn, sourcePlaceholder, bankClause), nil
}

// GetDocumentWithCounts is the documents row with its per-fact-type memory counts, or nil.
func (s *Store) GetDocumentWithCounts(ctx context.Context, c *tx.Conn, bankID, documentID string) (*Record, error) {
	obsMatch, err := s.observationsViaSourceMatchSQL(ctx, "document_id", 1, 2)
	if err != nil {
		return nil, err
	}
	mu := s.Table(ctx, "memory_units")
	observationCountSQL := "(SELECT COUNT(*) FROM " + mu + " " +
		"WHERE bank_id = $2 AND fact_type = 'observation' AND " + obsMatch + ")"
	rows, err := c.Query(ctx, `
        SELECT d.id, d.bank_id, d.original_text, d.content_hash,
               d.created_at, d.updated_at, d.tags, d.retain_params,
               COALESCE(stats.unit_count, 0) as unit_count,
               COALESCE(stats.world_count, 0) as world_count,
               COALESCE(stats.experience_count, 0) as experience_count,
               COALESCE(`+observationCountSQL+`, 0) as observation_count
        FROM `+s.Table(ctx, "documents")+` d
        LEFT JOIN (
            SELECT mu.document_id, mu.bank_id,
                   COUNT(mu.id) as unit_count,
                   COUNT(CASE WHEN mu.fact_type = 'world' THEN 1 END) as world_count,
                   COUNT(CASE WHEN mu.fact_type = 'experience' THEN 1 END) as experience_count
            FROM `+mu+` mu
            WHERE mu.document_id = $1 AND mu.bank_id = $2
            GROUP BY mu.document_id, mu.bank_id
        ) stats ON stats.document_id = d.id AND stats.bank_id = d.bank_id
        WHERE d.id = $1 AND d.bank_id = $2
        `, documentID, bankID)
	if err != nil {
		return nil, err
	}
	return singleDocRecord(rows)
}

// DocumentsPageQuery filters and pages a bank's documents.
type DocumentsPageQuery struct {
	BankID      string
	SearchQuery *string
	Tags        []string
	TagsMatch   tags.Match
	Groups      []tags.Group
	TimeField   *string
	Start, End  *time.Time
	Limit       int64
	// Offset is the requested offset; Huge marks one beyond int64, which the page query refuses
	// only after the count has run.
	Offset int64
	Huge   bool
	Cursor *DocumentCursor
}

// DocumentsPage is one page of documents rows with the match flags, the memory count of each
// listed document, the total and whether the total stopped at the search cap.
type DocumentsPage struct {
	Rows            []Record
	Counts          map[string]int64
	Total           int64
	TotalIsEstimate bool
	NextCursor      *string
}

// ListDocumentsPage is a page of the bank's documents rows, ordered by updated_at unless the
// time window names another axis.
func (s *Store) ListDocumentsPage(ctx context.Context, c *tx.Conn, q DocumentsPageQuery) (*DocumentsPage, error) {
	var conditions []string
	var params []any
	paramCount := 1
	conditions = append(conditions, fmt.Sprintf("bank_id = $%d", paramCount))
	params = append(params, q.BankID)

	matchColumns := "0 AS id_matched, 0 AS text_matched"
	search := q.SearchQuery != nil && *q.SearchQuery != ""
	if search {
		paramCount++
		like := fmt.Sprintf("ILIKE $%d ESCAPE '!'", paramCount)
		conditions = append(conditions, fmt.Sprintf("(id %s OR original_text %s)", like, like))
		literal := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(*q.SearchQuery)
		params = append(params, "%"+literal+"%")
		matchColumns = fmt.Sprintf("CASE WHEN id %s THEN 1 ELSE 0 END AS id_matched, "+
			"CASE WHEN original_text %s THEN 1 ELSE 0 END AS text_matched", like, like)
	}

	built, err := tags.WhereClause(q.Tags, paramCount+1, "", q.TagsMatch)
	if err != nil {
		return nil, err
	}
	params = append(params, built.Params...)
	paramCount = built.Next - 1
	if len(q.Groups) > 0 {
		groups, err := tags.GroupsWhereClause(q.Groups, paramCount+1, "")
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, strings.TrimPrefix(groups.SQL, "AND "))
		params = append(params, groups.Params...)
		paramCount = groups.Next - 1
	}

	window, err := BuildTimeClause(q.TimeField, q.Start, q.End, DocumentTimeFields, "updated_at", paramCount+1)
	if err != nil {
		return nil, err
	}
	conditions = append(conditions, window.Conditions...)
	for _, p := range window.Params {
		params = append(params, p)
	}
	paramCount = window.Next - 1

	whereClause := "WHERE " + strings.Join(conditions, " AND ")
	if built.SQL != "" {
		whereClause += " " + built.SQL
	}

	docs := s.Table(ctx, "documents")
	page := &DocumentsPage{}
	pageLimit := q.Limit
	served := q.Offset
	if q.Cursor != nil {
		served = q.Cursor.Served
		page.Total, page.TotalIsEstimate = q.Cursor.Total, q.Cursor.TotalIsEstimate
		if search {
			pageLimit = max(0, min(q.Limit, DocumentSearchCap-served))
		}
	} else if search {
		var total int64
		if err := c.QueryRow(ctx, fmt.Sprintf(`
                SELECT COUNT(*) as total
                FROM (SELECT 1 FROM %s %s LIMIT %d) matched
            `, docs, whereClause, DocumentSearchCap+1), params...).Scan(&total); err != nil {
			return nil, err
		}
		page.TotalIsEstimate = total > DocumentSearchCap
		page.Total = min(total, DocumentSearchCap)
		if q.Huge || q.Offset > DocumentSearchCap {
			pageLimit = 0
		} else {
			pageLimit = max(0, min(q.Limit, DocumentSearchCap-q.Offset))
		}
	} else if err := c.QueryRow(ctx, fmt.Sprintf(`
                SELECT COUNT(*) as total
                FROM %s
                %s
            `, docs, whereClause), params...).Scan(&page.Total); err != nil {
		return nil, err
	}

	if q.Huge {
		return nil, fmt.Errorf("invalid input for query argument $%d: value out of int64 range", paramCount+2)
	}
	orderBy := window.OrderBy
	if orderBy == "" {
		orderBy = "updated_at DESC, created_at DESC, id"
	}
	keyColumns := []string{"updated_at", "created_at"}
	if window.OrderBy != "" {
		keyColumns = []string{"updated_at"}
		if q.TimeField != nil {
			keyColumns[0] = *q.TimeField
		}
	}
	pageWhere := whereClause
	offset := q.Offset
	if q.Cursor != nil {
		offset = 0
		after := q.Cursor.After
		if len(after) != len(keyColumns)+1 {
			return nil, &ValueError{Msg: "Invalid cursor: it belongs to a listing with a different time_field"}
		}
		first := paramCount + 1
		for _, v := range after[:len(after)-1] {
			d, err := pyiso.FromISOFormat(v)
			if err != nil {
				return nil, &ValueError{Msg: invalidCursor}
			}
			t := d.Time()
			if !d.Aware {
				t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
			}
			params = append(params, t)
		}
		params = append(params, after[len(after)-1])
		paramCount += len(after)
		seek := fmt.Sprintf("id > $%d", paramCount)
		for i := len(keyColumns) - 1; i >= 0; i-- {
			col, p := keyColumns[i], fmt.Sprintf("$%d", first+i)
			seek = fmt.Sprintf("%s < %s OR (%s = %s AND (%s))", col, p, col, p, seek)
		}
		pageWhere = fmt.Sprintf("%s AND (%s)", whereClause, seek)
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
            SELECT
                id,
                bank_id,
                content_hash,
                created_at,
                updated_at,
                LENGTH(original_text) as text_length,
                retain_params,
                tags,
                %s
            FROM %s
            %s
            ORDER BY %s
            LIMIT $%d OFFSET $%d
        `, matchColumns, docs, pageWhere, orderBy, paramCount+1, paramCount+2), append(params, pageLimit, offset)...)
	if err != nil {
		return nil, err
	}
	if page.Rows, err = CollectRecords(rows); err != nil {
		return nil, err
	}
	if q.Limit > 0 && int64(len(page.Rows)) == q.Limit {
		last := page.Rows[len(page.Rows)-1]
		after := make([]string, 0, len(keyColumns)+1)
		for _, col := range keyColumns {
			after = append(after, IsoOrEmpty(last.Get(col)))
		}
		next := DocumentCursor{Served: served + int64(len(page.Rows)), Total: page.Total,
			TotalIsEstimate: page.TotalIsEstimate, After: append(after, last.Get("id").(string))}.Encode()
		page.NextCursor = &next
	}
	ids := make([]string, len(page.Rows))
	for i, r := range page.Rows {
		ids[i] = r.Get("id").(string)
	}
	page.Counts = map[string]int64{}
	if len(ids) > 0 {
		if page.Counts, err = s.DocumentMemoryCounts(ctx, c, q.BankID, ids); err != nil {
			return nil, err
		}
	}
	return page, nil
}

// DocumentMemoryCounts is the live memory count per document id, for the ids given.
func (s *Store) DocumentMemoryCounts(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) (map[string]int64, error) {
	out := map[string]int64{}
	if len(documentIDs) == 0 {
		return out, nil
	}
	rows, err := c.Query(ctx, `
        SELECT document_id, COUNT(*) AS unit_count
        FROM `+s.Table(ctx, "memory_units")+`
        WHERE bank_id = $1 AND document_id = ANY($2::text[])
        GROUP BY document_id
        `, bankID, documentIDs)
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if id, ok := r.Get("document_id").(string); ok {
			out[id] = r.Get("unit_count").(int64)
		}
	}
	return out, nil
}

// GetChunkRow is one chunks row by id, or nil.
func (s *Store) GetChunkRow(ctx context.Context, c *tx.Conn, chunkID string) (*Record, error) {
	rows, err := c.Query(ctx, `
        SELECT
            chunk_id,
            document_id,
            bank_id,
            chunk_index,
            chunk_text,
            created_at
        FROM `+s.Table(ctx, "chunks")+`
        WHERE chunk_id = $1
    `, chunkID)
	if err != nil {
		return nil, err
	}
	return singleDocRecord(rows)
}

// ChunksPage is a page of a document's chunks rows by index.
type ChunksPage struct {
	Rows  []Record
	Total int64
}

// ListDocumentChunks is a page of the document's chunks by index, or nil when the bank has no
// such document.
func (s *Store) ListDocumentChunks(ctx context.Context, c *tx.Conn, bankID, documentID string, limit, offset int64, hugeOffset bool) (*ChunksPage, error) {
	var found string
	err := c.QueryRow(ctx, "SELECT id FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2", documentID, bankID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	chunks := s.Table(ctx, "chunks")
	page := &ChunksPage{}
	if err := c.QueryRow(ctx, `
            SELECT COUNT(*) as total
            FROM `+chunks+`
            WHERE document_id = $1 AND bank_id = $2
            `, documentID, bankID).Scan(&page.Total); err != nil {
		return nil, err
	}
	if hugeOffset {
		return nil, fmt.Errorf("invalid input for query argument $4: value out of int64 range")
	}
	rows, err := c.Query(ctx, `
            SELECT chunk_id, document_id, bank_id, chunk_index, chunk_text, created_at
            FROM `+chunks+`
            WHERE document_id = $1 AND bank_id = $2
            ORDER BY chunk_index ASC
            LIMIT $3 OFFSET $4
            `, documentID, bankID, limit, offset)
	if err != nil {
		return nil, err
	}
	page.Rows, err = CollectRecords(rows)
	return page, err
}

func singleDocRecord(rows pgx.Rows) (*Record, error) {
	recs, err := CollectRecords(rows)
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	return &recs[0], nil
}
