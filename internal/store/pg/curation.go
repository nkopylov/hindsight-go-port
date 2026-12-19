package pg

import (
	"context"
	"fmt"
	"github.com/nkopylov/hindsight-go-port/internal/db/like"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// DataError is the driver refusing a query argument it cannot encode; routes answer it as a 500.
type DataError struct{ Msg string }

func (e *DataError) Error() string { return e.Msg }

func dataError(argNum int, value any, cause string) *DataError {
	r := pyval.Repr(value)
	if pyfmt.Len(r) > 40 {
		r = pyfmt.Slice(r, 0, 40) + "..."
	}
	return &DataError{Msg: fmt.Sprintf("invalid input for query argument $%d: %s (%s)", argNum, r, cause)}
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// driverUUID encodes a uuid query argument given as text the way the driver does: 32 to 36 bytes,
// hex digits with dashes anywhere, exactly 16 bytes; the error is the driver's text.
func driverUUID(s string) (uuid.UUID, error) {
	var out uuid.UUID
	q := pyval.Repr(s)
	if len(s) > 36 || len(s) < 32 {
		return out, fmt.Errorf("invalid UUID %s: length must be between 32..36 characters, got %d", q, len(s))
	}
	j, acc, half := 0, byte(0), false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '-' {
			continue
		}
		part, ok := hexVal(ch)
		if !ok {
			if ch >= 0x20 && ch <= 0x7e {
				return out, fmt.Errorf("invalid UUID %s: unexpected character %s", q, pyval.Repr(string(rune(ch))))
			}
			return out, fmt.Errorf("invalid UUID {u!r}: unexpected character")
		}
		if half {
			out[j] = acc | part
			half = false
			j++
		} else {
			acc, half = part<<4, true
		}
		if j > 16 || (j == 16 && half) {
			return out, fmt.Errorf("invalid UUID %s: decodes to more than 16 bytes", q)
		}
	}
	if j != 16 {
		return out, fmt.Errorf("invalid UUID %s: decodes to less than 16 bytes", q)
	}
	return out, nil
}

func offsetArg(offset *big.Int, argNum int) (int64, error) {
	if offset != nil && offset.IsInt64() {
		return offset.Int64(), nil
	}
	return 0, dataError(argNum, offset, "value out of int64 range")
}

// MemoryListQuery filters and pages a bank's memories. Empty strings filter nothing; the caller has
// already validated State and EntityID; Groups are already resolved.
type MemoryListQuery struct {
	BankID             string
	FactType           string
	SearchQuery        string
	ConsolidationState string
	State              *string
	DocumentID         string
	EntityID           *string
	Tags               []string
	TagsMatch          tags.Match
	Groups             []tags.Group
	TimeField          *string
	Start, End         *time.Time
	Limit              int64
	Offset             *big.Int
}

// MemoryListItem is one row of the memory list, rendered for the list view.
type MemoryListItem struct {
	ID, Text, Context, Date, FactType string
	DocumentID                        *string
	MentionedAt, OccurredStart        *string
	OccurredEnd                       *string
	Entities                          string
	ChunkID                           *string
	ProofCount                        int64
	Tags                              []string
	Metadata                          any
	ConsolidatedAt                    *string
	ConsolidationFailedAt             *string
	State                             string
	InvalidationReason                *string
	InvalidatedAt, EditedAt           *string
	UpdatedAt                         *string
	SourceMemoryIDs                   []string
}

// MemoryList is a page of memories with the total matching count.
type MemoryList struct {
	Items        []MemoryListItem
	Total, Limit int64
	Offset       int64
}

func optString(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func truthyString(v any) *string {
	if s, ok := v.(string); ok && s != "" {
		return &s
	}
	return nil
}

func stringOrEmpty(v any) string {
	s, _ := v.(string)
	return s
}

func stringArray(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		switch e := x.(type) {
		case string:
			out = append(out, e)
		case uuid.UUID:
			out = append(out, e.String())
		}
	}
	return out
}

func jsonOrEmptyObject(v any) any {
	if v == nil {
		return pyjson.NewOrderedMap()
	}
	return ParseJSON(v)
}

// ListMemoryUnits is a page of the bank's memories, from the invalidated archive when State is
// "invalidated". An entity id the driver cannot encode fails as a DataError once the filters are
// built, and an offset beyond int64 after the count.
func (s *Store) ListMemoryUnits(ctx context.Context, c *tx.Conn, q MemoryListQuery) (*MemoryList, error) {
	archived := q.State != nil && *q.State == "invalidated"
	source := s.Table(ctx, "memory_units")
	if archived {
		source = s.Table(ctx, "invalidated_memory_units")
	}

	var conditions []string
	var params []any
	if q.BankID != "" {
		params = append(params, q.BankID)
		conditions = append(conditions, fmt.Sprintf("bank_id = $%d", len(params)))
	}
	if q.FactType != "" {
		params = append(params, q.FactType)
		conditions = append(conditions, fmt.Sprintf("fact_type = $%d", len(params)))
	}
	if q.DocumentID != "" {
		params = append(params, q.DocumentID)
		conditions = append(conditions, fmt.Sprintf("document_id = $%d", len(params)))
	}
	var entityArg error
	if q.EntityID != nil && *q.EntityID != "" {
		u, err := driverUUID(*q.EntityID)
		params = append(params, u)
		if err != nil {
			entityArg = dataError(len(params), *q.EntityID, err.Error())
		}
		conditions = append(conditions, fmt.Sprintf("id IN (SELECT unit_id FROM %s WHERE entity_id = $%d::uuid)",
			s.Table(ctx, "unit_entities"), len(params)))
	}
	if q.SearchQuery != "" {
		params = append(params, "%"+like.Escape(q.SearchQuery)+"%")
		conditions = append(conditions, fmt.Sprintf("(text ILIKE $%d ESCAPE '!' OR context ILIKE $%d ESCAPE '!')", len(params), len(params)))
	}
	if q.ConsolidationState != "" {
		switch pyfmt.Lower(q.ConsolidationState) {
		case "failed":
			conditions = append(conditions, "consolidation_failed_at IS NOT NULL AND fact_type IN ('experience', 'world')")
		case "pending":
			conditions = append(conditions, "consolidated_at IS NULL AND consolidation_failed_at IS NULL AND fact_type IN ('experience', 'world')")
		case "done":
			conditions = append(conditions, "consolidated_at IS NOT NULL AND fact_type IN ('experience', 'world')")
		default:
			return nil, &ValueError{Msg: fmt.Sprintf("Invalid consolidation_state '%s': expected 'failed', 'pending', or 'done'.", q.ConsolidationState)}
		}
	}
	if len(q.Tags) > 0 {
		built, err := tags.WhereClause(q.Tags, len(params)+1, "", q.TagsMatch)
		if err != nil {
			return nil, err
		}
		if built.SQL != "" {
			conditions = append(conditions, strings.TrimPrefix(built.SQL, "AND "))
			params = append(params, built.Params...)
		}
	} else if q.TagsMatch == tags.Exact {
		conditions = append(conditions, "(tags IS NULL OR tags = '{}')")
	}
	if len(q.Groups) > 0 {
		built, err := tags.GroupsWhereClause(q.Groups, len(params)+1, "")
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, strings.TrimPrefix(built.SQL, "AND "))
		params = append(params, built.Params...)
	}
	window, err := BuildTimeClause(q.TimeField, q.Start, q.End, MemoryTimeFields, "created_at", len(params)+1)
	if err != nil {
		return nil, err
	}
	conditions = append(conditions, window.Conditions...)
	for _, p := range window.Params {
		params = append(params, p)
	}
	where := ""
	if len(conditions) > 0 {
		where = "WHERE " + strings.Join(conditions, " AND ")
	}
	if entityArg != nil {
		return nil, entityArg
	}

	var total int64
	if err := c.QueryRow(ctx, fmt.Sprintf(`
        SELECT COUNT(*) as total
        FROM %s
        %s
    `, source, where), params...).Scan(&total); err != nil {
		return nil, err
	}
	offset, err := offsetArg(q.Offset, len(params)+2)
	if err != nil {
		return nil, err
	}
	curationCols := "NULL::text AS invalidation_reason, NULL::timestamptz AS invalidated_at"
	if archived {
		curationCols = "invalidation_reason, invalidated_at"
	}
	orderBy := window.OrderBy
	if orderBy == "" {
		orderBy = "mentioned_at DESC NULLS LAST, created_at DESC, id"
	}
	rows, err := c.Query(ctx, fmt.Sprintf(`
        SELECT id, text, event_date, context, fact_type, document_id,
               mentioned_at, occurred_start, occurred_end, chunk_id, proof_count,
               tags, metadata, consolidated_at, consolidation_failed_at, edited_at,
               updated_at, source_memory_ids, %s
        FROM %s
        %s
        ORDER BY %s
        LIMIT $%d OFFSET $%d
    `, curationCols, source, where, orderBy, len(params)+1, len(params)+2), append(params, q.Limit, offset)...)
	if err != nil {
		return nil, err
	}
	units, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}

	entityMap := map[uuid.UUID][]string{}
	if len(units) > 0 {
		ids := make([]uuid.UUID, len(units))
		for i, u := range units {
			ids[i] = u.Get("id").(uuid.UUID)
		}
		rows, err := c.Query(ctx, fmt.Sprintf(`
            SELECT ue.unit_id, e.canonical_name
            FROM %s ue
            JOIN %s e ON ue.entity_id = e.id
            WHERE ue.unit_id = ANY($1::uuid[])
            ORDER BY ue.unit_id, e.canonical_name
        `, s.Table(ctx, "unit_entities"), s.Table(ctx, "entities")), idTexts(ids))
		if err != nil {
			return nil, err
		}
		recs, err := CollectRecords(rows)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			id := r.Get("unit_id").(uuid.UUID)
			entityMap[id] = append(entityMap[id], r.Get("canonical_name").(string))
		}
	}

	state := "valid"
	if archived {
		state = "invalidated"
	}
	out := &MemoryList{Items: make([]MemoryListItem, len(units)), Total: total, Limit: q.Limit, Offset: offset}
	for i, r := range units {
		id := r.Get("id").(uuid.UUID)
		proof := int64(1)
		if n, ok := r.Get("proof_count").(int64); ok {
			proof = n
		}
		out.Items[i] = MemoryListItem{
			ID:                    id.String(),
			Text:                  r.Get("text").(string),
			Context:               stringOrEmpty(r.Get("context")),
			Date:                  IsoOrEmpty(r.Get("event_date")),
			FactType:              r.Get("fact_type").(string),
			DocumentID:            optString(r.Get("document_id")),
			MentionedAt:           isoStr(r.Get("mentioned_at")),
			OccurredStart:         isoStr(r.Get("occurred_start")),
			OccurredEnd:           isoStr(r.Get("occurred_end")),
			Entities:              strings.Join(entityMap[id], ", "),
			ChunkID:               truthyString(r.Get("chunk_id")),
			ProofCount:            proof,
			Tags:                  stringArray(r.Get("tags")),
			Metadata:              jsonOrEmptyObject(r.Get("metadata")),
			ConsolidatedAt:        isoStr(r.Get("consolidated_at")),
			ConsolidationFailedAt: isoStr(r.Get("consolidation_failed_at")),
			State:                 state,
			InvalidationReason:    optString(r.Get("invalidation_reason")),
			InvalidatedAt:         isoStr(r.Get("invalidated_at")),
			EditedAt:              isoStr(r.Get("edited_at")),
			UpdatedAt:             isoStr(r.Get("updated_at")),
			SourceMemoryIDs:       stringArray(r.Get("source_memory_ids")),
		}
	}
	return out, nil
}

// GetMemoryUnit is the detail view of one memory, live or archived, or nil when the bank has
// neither. unitID is canonical.
func (s *Store) GetMemoryUnit(ctx context.Context, c *tx.Conn, bankID, unitID string) (*pyjson.OrderedMap, error) {
	const cols = "id, text, context, event_date, occurred_start, occurred_end, " +
		"mentioned_at, fact_type, document_id, chunk_id, tags, metadata, source_memory_ids, " +
		"observation_scopes, edited_at, consolidated_at, consolidation_failed_at"
	rows, err := c.Query(ctx, "SELECT "+cols+", NULL::text AS invalidation_reason, NULL::timestamptz AS invalidated_at "+
		"FROM "+s.Table(ctx, "memory_units")+" WHERE id = $1 AND bank_id = $2", unitID, bankID)
	if err != nil {
		return nil, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	state := "valid"
	if len(recs) == 0 {
		rows, err := c.Query(ctx, "SELECT "+cols+", invalidation_reason, invalidated_at "+
			"FROM "+s.Table(ctx, "invalidated_memory_units")+" WHERE id = $1 AND bank_id = $2", unitID, bankID)
		if err != nil {
			return nil, err
		}
		if recs, err = CollectRecords(rows); err != nil {
			return nil, err
		}
		state = "invalidated"
	}
	if len(recs) == 0 {
		return nil, nil
	}
	row := recs[0]
	id := row.Get("id").(uuid.UUID)

	rows, err = c.Query(ctx, s.EntityRowsForUnitsSQL(ctx, 1)+" ORDER BY canonical_name", []string{id.String()})
	if err != nil {
		return nil, err
	}
	entRecs, err := CollectRecords(rows)
	if err != nil {
		return nil, err
	}
	entities := make([]any, len(entRecs))
	for i, r := range entRecs {
		entities[i] = r.Get("canonical_name")
	}

	tagList := []any{}
	if t, ok := row.Get("tags").([]any); ok && len(t) > 0 {
		tagList = t
	}
	var observationScopes any
	if v := row.Get("observation_scopes"); v != nil {
		observationScopes = ParseJSON(v)
	}
	out := pyjson.NewOrderedMap()
	out.Set("id", id.String())
	out.Set("text", row.Get("text"))
	out.Set("context", stringOrEmpty(row.Get("context")))
	out.Set("date", IsoOrEmpty(row.Get("event_date")))
	out.Set("type", row.Get("fact_type"))
	out.Set("mentioned_at", Iso(row.Get("mentioned_at")))
	out.Set("occurred_start", Iso(row.Get("occurred_start")))
	out.Set("occurred_end", Iso(row.Get("occurred_end")))
	out.Set("entities", entities)
	out.Set("document_id", ptrAny(truthyString(row.Get("document_id"))))
	out.Set("chunk_id", ptrAny(truthyString(row.Get("chunk_id"))))
	out.Set("tags", tagList)
	out.Set("metadata", jsonOrEmptyObject(row.Get("metadata")))
	out.Set("observation_scopes", observationScopes)
	out.Set("state", state)
	out.Set("invalidation_reason", row.Get("invalidation_reason"))
	out.Set("invalidated_at", Iso(row.Get("invalidated_at")))
	out.Set("edited_at", Iso(row.Get("edited_at")))
	out.Set("consolidated_at", Iso(row.Get("consolidated_at")))
	out.Set("consolidation_failed_at", Iso(row.Get("consolidation_failed_at")))

	if row.Get("fact_type") == "observation" {
		out.Set("history", []any{})
	}
	sources, _ := row.Get("source_memory_ids").([]any)
	if row.Get("fact_type") == "observation" && len(sources) > 0 {
		ids := make([]uuid.UUID, len(sources))
		strs := make([]any, len(sources))
		for i, sid := range sources {
			ids[i] = sid.(uuid.UUID)
			strs[i] = ids[i].String()
		}
		out.Set("source_memory_ids", strs)
		rows, err := c.Query(ctx, fmt.Sprintf(`
            SELECT id, text, fact_type, context, occurred_start, mentioned_at
            FROM %s
            WHERE id = ANY($1::uuid[])
            ORDER BY mentioned_at DESC NULLS LAST
            `, s.Table(ctx, "memory_units")), idTexts(ids))
		if err != nil {
			return nil, err
		}
		srcRecs, err := CollectRecords(rows)
		if err != nil {
			return nil, err
		}
		list := make([]any, len(srcRecs))
		for i, r := range srcRecs {
			m := pyjson.NewOrderedMap()
			m.Set("id", r.Get("id").(uuid.UUID).String())
			m.Set("text", r.Get("text"))
			m.Set("type", r.Get("fact_type"))
			m.Set("context", r.Get("context"))
			m.Set("occurred_start", Iso(r.Get("occurred_start")))
			m.Set("mentioned_at", Iso(r.Get("mentioned_at")))
			list[i] = m
		}
		out.Set("source_memories", list)
	}
	return out, nil
}

func ptrAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// idTexts is a uuid[] argument; the pool's exec mode cannot encode []uuid.UUID.
func idTexts(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}
