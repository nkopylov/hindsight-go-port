package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// StoredMemory is a memory read by address: one memory_units row.
type StoredMemory struct {
	UnitID            string
	Text              string
	FactType          string
	Context           *string
	DocumentID        *string
	ChunkID           *string
	Tags              []string
	Metadata          any
	ProofCount        int64
	EventDate         *time.Time
	OccurredStart     *time.Time
	OccurredEnd       *time.Time
	MentionedAt       *time.Time
	CreatedAt         *time.Time
	UpdatedAt         *time.Time
	ObservationScopes any
	SourceMemoryIDs   []string
	ConsolidatedAt    *time.Time
}

func timePtr(v any) *time.Time {
	if t, ok := v.(time.Time); ok {
		return &t
	}
	return nil
}

func storedFromRecord(r Record) StoredMemory {
	m := StoredMemory{
		UnitID:            uuidText(r.Get("id")),
		Text:              stringOrEmpty(r.Get("text")),
		FactType:          stringOrEmpty(r.Get("fact_type")),
		Context:           optString(r.Get("context")),
		DocumentID:        optString(r.Get("document_id")),
		ChunkID:           truthyString(r.Get("chunk_id")),
		Tags:              stringArray(r.Get("tags")),
		Metadata:          ParseJSON(r.Get("metadata")),
		ProofCount:        1,
		EventDate:         timePtr(r.Get("event_date")),
		OccurredStart:     timePtr(r.Get("occurred_start")),
		OccurredEnd:       timePtr(r.Get("occurred_end")),
		MentionedAt:       timePtr(r.Get("mentioned_at")),
		CreatedAt:         timePtr(r.Get("created_at")),
		UpdatedAt:         timePtr(r.Get("updated_at")),
		ObservationScopes: ParseJSON(r.Get("observation_scopes")),
		SourceMemoryIDs:   stringArray(r.Get("source_memory_ids")),
		ConsolidatedAt:    timePtr(r.Get("consolidated_at")),
	}
	if n, ok := r.Get("proof_count").(int64); ok && n != 0 {
		m.ProofCount = n
	}
	return m
}

// TemporalBounds are the dates an observation write widens the row by; nil is unknown.
type TemporalBounds struct {
	EventDate, OccurredStart, OccurredEnd, MentionedAt *time.Time
}

// TextSearch is the configured text search backend an observation write rebuilds
// search_vector for.
type TextSearch struct {
	Extension, NativeLanguage string
}

func (t TextSearch) observationExpr(param string) string {
	return SearchVectorExpr(t.Extension, t.NativeLanguage, true, param)
}

func (t TextSearch) updateClause(param string) string {
	if e := t.observationExpr(param); e != "" {
		return ",\n            search_vector = " + e
	}
	return ""
}

// validUUIDs keeps the ids that parse, in order; a malformed id reads as absent.
func validUUIDs(ids []string) []string {
	out := []string{}
	for _, s := range ids {
		if id, err := uuid.Parse(s); err == nil {
			out = append(out, id.String())
		}
	}
	return out
}

func orEmpty(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

func (s *Store) query(ctx context.Context, c *tx.Conn, st Statement) ([]Record, error) {
	rows, err := c.Query(ctx, st.SQL, st.Args...)
	if err != nil {
		return nil, err
	}
	return CollectRecords(rows)
}

func (s *Store) exec(ctx context.Context, c *tx.Conn, st Statement) error {
	_, err := c.Exec(ctx, st.SQL, st.Args...)
	return err
}

// GetMemories reads the bank's memories in unitIDs; missing or malformed ids are absent.
func (s *Store) GetMemories(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]StoredMemory, error) {
	st, ok := s.GetMemoriesSQL(ctx, bankID, validUUIDs(unitIDs))
	if !ok {
		return []StoredMemory{}, nil
	}
	recs, err := s.query(ctx, c, st)
	if err != nil {
		return nil, err
	}
	out := make([]StoredMemory, len(recs))
	for i, r := range recs {
		out[i] = storedFromRecord(r)
	}
	return out, nil
}

func (s *Store) findUnconsolidatedSQL(ctx context.Context, bankID string, factTypes []string, limit int, scopeTags []string) Statement {
	where := []string{"bank_id = $1", "consolidated_at IS NULL", "consolidation_failed_at IS NULL"}
	args := []any{bankID}
	if len(factTypes) > 0 {
		args = append(args, factTypes)
		where = append(where, "fact_type = ANY($"+strconv.Itoa(len(args))+")")
	}
	if len(scopeTags) > 0 {
		args = append(args, scopeTags)
		where = append(where, "tags @> $"+strconv.Itoa(len(args))+"::varchar[]")
	}
	args = append(args, limit)
	return Statement{SQL: `
        SELECT ` + storedMemoryColumns + `
        FROM ` + s.Table(ctx, "memory_units") + `
        WHERE ` + strings.Join(where, " AND ") + `
        ORDER BY created_at ASC, event_date, text COLLATE "C", chunk_id COLLATE "C"
        LIMIT $` + strconv.Itoa(len(args)) + `
        `, Args: args}
}

// FindUnconsolidated reads the bank's candidates for consolidation, oldest first (RP-3b order);
// scopeTags, when non-empty, keeps the memories whose tags contain them all.
func (s *Store) FindUnconsolidated(ctx context.Context, c *tx.Conn, bankID string, factTypes []string, limit int, scopeTags []string) ([]StoredMemory, error) {
	recs, err := s.query(ctx, c, s.findUnconsolidatedSQL(ctx, bankID, factTypes, limit, scopeTags))
	if err != nil {
		return nil, err
	}
	out := make([]StoredMemory, len(recs))
	for i, r := range recs {
		out[i] = storedFromRecord(r)
	}
	return out, nil
}

func (s *Store) countUnconsolidatedSQL(ctx context.Context, bankID string, factTypes []string, scopes [][]string, limit int) Statement {
	where := []string{"bank_id = $1", "consolidated_at IS NULL", "consolidation_failed_at IS NULL"}
	args := []any{bankID}
	if len(factTypes) > 0 {
		args = append(args, factTypes)
		where = append(where, "fact_type = ANY($"+strconv.Itoa(len(args))+")")
	}
	unscoped := slices.ContainsFunc(scopes, func(sc []string) bool { return sc == nil })
	if !unscoped {
		var clauses []string
		for _, sc := range scopes {
			args = append(args, sc)
			clauses = append(clauses, "tags @> $"+strconv.Itoa(len(args))+"::varchar[]")
		}
		if len(clauses) > 0 {
			where = append(where, "("+strings.Join(clauses, " OR ")+")")
		}
	}
	args = append(args, limit)
	return Statement{SQL: `
        SELECT COUNT(*) AS c FROM (
            SELECT 1 FROM ` + s.Table(ctx, "memory_units") + `
            WHERE ` + strings.Join(where, " AND ") + `
            ORDER BY created_at
            LIMIT $` + strconv.Itoa(len(args)) + `
        ) sub
        `, Args: args}
}

// CountUnconsolidated counts the candidates matching any scope, floored at limit. A nil scope is
// unscoped and matches every row; an empty non-nil scope binds an empty tag list.
func (s *Store) CountUnconsolidated(ctx context.Context, c *tx.Conn, bankID string, factTypes []string, scopes [][]string, limit int) (int64, error) {
	recs, err := s.query(ctx, c, s.countUnconsolidatedSQL(ctx, bankID, factTypes, scopes, limit))
	if err != nil || len(recs) == 0 {
		return 0, err
	}
	n, _ := recs[0].Get("c").(int64)
	return n, nil
}

func (s *Store) markConsolidatedSQL(ctx context.Context, bankID string, ids []string, when *time.Time, failed bool) Statement {
	column := "consolidated_at"
	if failed {
		column = "consolidation_failed_at"
	}
	guard := ""
	if when == nil {
		guard = " AND fact_type IN ('experience', 'world')"
	}
	// A fact that consolidates (or is requeued) starts its outage count over.
	reset := ""
	if !failed {
		reset = ", consolidation_outage_failures = NULL, consolidation_outage_at = NULL"
	}
	return Statement{SQL: `
        UPDATE ` + s.Table(ctx, "memory_units") + `
        SET ` + column + ` = $1` + reset + `
        WHERE bank_id = $2 AND id = ANY($3::uuid[])` + guard + `
        `, Args: []any{when, bankID, ids}}
}

func (s *Store) lockLiveMemoryIDsSQL(ctx context.Context, bankID string, unitIDs []string) Statement {
	return Statement{SQL: "SELECT id FROM " + s.Table(ctx, "memory_units") + " WHERE id = ANY($1::uuid[]) AND bank_id = $2 FOR SHARE",
		Args: []any{orEmpty(unitIDs), bankID}}
}

// LockLiveMemoryIDs is the set of unitIDs that still exist in the bank, FOR SHARE-locked until
// the transaction ends.
func (s *Store) LockLiveMemoryIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]bool, error) {
	recs, err := s.query(ctx, c, s.lockLiveMemoryIDsSQL(ctx, bankID, unitIDs))
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(recs))
	for _, r := range recs {
		out[uuidText(r.Get("id"))] = true
	}
	return out, nil
}

// FilterLiveSourceMemories keeps the ids of sourceIDs that still exist in the bank, in input
// order, FOR SHARE-locked; no statement for none.
func (s *Store) FilterLiveSourceMemories(ctx context.Context, c *tx.Conn, bankID string, sourceIDs []string) ([]string, error) {
	if len(sourceIDs) == 0 {
		return []string{}, nil
	}
	live, err := s.LockLiveMemoryIDs(ctx, c, bankID, sourceIDs)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, id := range sourceIDs {
		if live[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *Store) lockWriteSetSQL(ctx context.Context, bankID string, unitIDs []string) []Statement {
	mu := s.Table(ctx, "memory_units")
	return []Statement{
		{SQL: "SELECT d.id FROM " + s.Table(ctx, "documents") + " d WHERE d.bank_id = $1 AND d.id IN " +
			"(SELECT mu.document_id FROM " + mu + " mu WHERE mu.bank_id = $1 AND mu.id = ANY($2::uuid[])) " +
			"ORDER BY d.id FOR SHARE", Args: []any{bankID, unitIDs}},
		{SQL: "SELECT id FROM " + mu + " WHERE bank_id = $1 AND id = ANY($2::uuid[]) " +
			"ORDER BY id FOR NO KEY UPDATE", Args: []any{bankID, unitIDs}},
	}
}

// LockConsolidationWriteSet locks, in retain's order, the documents and then the rows of the
// batch facts, the observations and the observations' current sources.
func (s *Store) LockConsolidationWriteSet(ctx context.Context, c *tx.Conn, bankID string, factIDs, observationIDs []string) error {
	var observations []StoredMemory
	if len(observationIDs) > 0 {
		var err error
		if observations, err = s.GetMemories(ctx, c, bankID, observationIDs); err != nil {
			return err
		}
	}
	all := slices.Concat(factIDs, observationIDs)
	for _, o := range observations {
		all = append(all, o.SourceMemoryIDs...)
	}
	set := make([]uuid.UUID, 0, len(all))
	for _, raw := range all {
		id, err := uuid.Parse(raw)
		if err != nil {
			return &ValueError{Msg: "badly formed hexadecimal UUID string"}
		}
		set = append(set, id)
	}
	slices.SortStableFunc(set, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	set = slices.Compact(set)
	if len(set) == 0 {
		return nil
	}
	for _, st := range s.lockWriteSetSQL(ctx, bankID, idTexts(set)) {
		if err := s.exec(ctx, c, st); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) lockObservationTagsSQL(ctx context.Context, bankID, observationID string) Statement {
	return Statement{SQL: "SELECT tags FROM " + s.Table(ctx, "memory_units") +
		" WHERE id = $1 AND bank_id = $2 FOR NO KEY UPDATE", Args: []any{observationID, bankID}}
}

// LockObservationTags reads the observation's tags under FOR NO KEY UPDATE; ok is false when it
// is gone.
func (s *Store) LockObservationTags(ctx context.Context, c *tx.Conn, bankID, observationID string) (tagList []string, ok bool, err error) {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return nil, false, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	recs, err := s.query(ctx, c, s.lockObservationTagsSQL(ctx, bankID, id.String()))
	if err != nil || len(recs) == 0 {
		return nil, false, err
	}
	return stringArray(recs[0].Get("tags")), true, nil
}

// ReadAt is a memory's updated_at as a batch read it.
type ReadAt struct {
	ID        string
	UpdatedAt time.Time
}

func (s *Store) memoriesChangedSinceSQL(ctx context.Context, bankID string, ids []string) Statement {
	return Statement{SQL: "SELECT id, updated_at FROM " + s.Table(ctx, "memory_units") +
		" WHERE id = ANY($1::uuid[]) AND bank_id = $2 FOR SHARE", Args: []any{ids, bankID}}
}

// MemoriesChangedSince returns the ids of readAt whose updated_at moved since, FOR SHARE-locked,
// in the order the database returns them.
func (s *Store) MemoriesChangedSince(ctx context.Context, c *tx.Conn, bankID string, readAt []ReadAt) ([]string, error) {
	ids := make([]string, len(readAt))
	when := make(map[string]time.Time, len(readAt))
	for i, r := range readAt {
		id, err := uuid.Parse(r.ID)
		if err != nil {
			return nil, &ValueError{Msg: "badly formed hexadecimal UUID string"}
		}
		ids[i] = id.String()
		when[ids[i]] = r.UpdatedAt
	}
	recs, err := s.query(ctx, c, s.memoriesChangedSinceSQL(ctx, bankID, ids))
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, r := range recs {
		id := uuidText(r.Get("id"))
		t, _ := r.Get("updated_at").(time.Time)
		if !t.Equal(when[id]) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (s *Store) countObservationsWithTagsSQL(ctx context.Context, bankID string, tagList []string) Statement {
	return Statement{SQL: "SELECT COUNT(*) FROM " + s.Table(ctx, "memory_units") + " " +
		"WHERE bank_id = $1 AND fact_type = 'observation' AND tags @> $2::varchar[]", Args: []any{bankID, tagList}}
}

// CountObservationsWithTags counts the bank's observations whose tags contain all of tagList.
func (s *Store) CountObservationsWithTags(ctx context.Context, c *tx.Conn, bankID string, tagList []string) (int64, error) {
	st := s.countObservationsWithTagsSQL(ctx, bankID, tagList)
	var n int64
	err := c.QueryRow(ctx, st.SQL, st.Args...).Scan(&n)
	return n, err
}

func (s *Store) foldSourcesSQL(ctx context.Context, ts TextSearch, observationID, expectedText, mergedText string, sourceIDs []string, b TemporalBounds) Statement {
	return Statement{SQL: `
            UPDATE ` + s.Table(ctx, "memory_units") + `
            SET text = $1,
                source_memory_ids = (SELECT array_agg(DISTINCT e) FROM unnest(source_memory_ids || $2::uuid[]) e),
                proof_count = (SELECT count(DISTINCT e) FROM unnest(source_memory_ids || $2::uuid[]) e),
                event_date = LEAST(event_date, COALESCE($5, event_date)),
                occurred_start = LEAST(occurred_start, COALESCE($6, occurred_start)),
                occurred_end = GREATEST(occurred_end, COALESCE($7, occurred_end)),
                mentioned_at = GREATEST(mentioned_at, COALESCE($8, mentioned_at)),
                updated_at = now()` + ts.updateClause("$1") + `
            WHERE id = $3::uuid AND text = $4
            RETURNING id
            `, Args: []any{mergedText, orEmpty(sourceIDs), observationID, expectedText,
		b.EventDate, b.OccurredStart, b.OccurredEnd, b.MentionedAt}}
}

// FoldSourcesIntoObservation folds sourceIDs and mergedText into the observation, widening its
// dates and keeping its embedding; false when the row is gone or no longer has expectedText.
func (s *Store) FoldSourcesIntoObservation(ctx context.Context, c *tx.Conn, ts TextSearch, observationID, expectedText, mergedText string, sourceIDs []string, b TemporalBounds) (bool, error) {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return false, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	recs, err := s.query(ctx, c, s.foldSourcesSQL(ctx, ts, id.String(), expectedText, mergedText, sourceIDs, b))
	return len(recs) > 0, err
}

func (s *Store) foldTwinReadSQL(ctx context.Context, observationID, observationText string) Statement {
	return Statement{SQL: `
            SELECT source_memory_ids
            FROM ` + s.Table(ctx, "memory_units") + `
            WHERE id = $1::uuid AND text = $2
            `, Args: []any{observationID, observationText}}
}

func (s *Store) foldTwinSQL(ctx context.Context, ts TextSearch, mergedText, twinID, observationID, twinText, observationText string, live []string) Statement {
	mu := s.Table(ctx, "memory_units")
	return Statement{SQL: `
            UPDATE ` + mu + ` t
            SET text = $1,
                source_memory_ids = (
                    SELECT array_agg(DISTINCT e) FROM unnest(t.source_memory_ids || $6::uuid[]) e
                ),
                proof_count = (
                    SELECT count(DISTINCT e) FROM unnest(t.source_memory_ids || $6::uuid[]) e
                ),
                event_date = LEAST(t.event_date, COALESCE(u.event_date, t.event_date)),
                occurred_start = LEAST(t.occurred_start, COALESCE(u.occurred_start, t.occurred_start)),
                occurred_end = GREATEST(t.occurred_end, COALESCE(u.occurred_end, t.occurred_end)),
                mentioned_at = GREATEST(t.mentioned_at, COALESCE(u.mentioned_at, t.mentioned_at)),
                updated_at = now()` + ts.updateClause("$1") + `
            FROM ` + mu + ` u
            WHERE t.id = $2::uuid AND u.id = $3::uuid AND t.text = $4 AND u.text = $5
            RETURNING t.id
            `, Args: []any{mergedText, twinID, observationID, twinText, observationText, live}}
}

// FoldObservationIntoTwin folds the observation's live sources and dates into its twin with
// mergedText; false when there is nothing to fold or either row changed since it was read.
func (s *Store) FoldObservationIntoTwin(ctx context.Context, c *tx.Conn, ts TextSearch, bankID, observationID, observationText, twinID, twinText, mergedText string) (bool, error) {
	obs, err := uuid.Parse(observationID)
	if err != nil {
		return false, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	twin, err := uuid.Parse(twinID)
	if err != nil {
		return false, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	recs, err := s.query(ctx, c, s.foldTwinReadSQL(ctx, obs.String(), observationText))
	if err != nil || len(recs) == 0 {
		return false, err
	}
	sources := stringArray(recs[0].Get("source_memory_ids"))
	if len(sources) == 0 {
		return false, nil
	}
	live, err := s.LockLiveMemoryIDs(ctx, c, bankID, sources)
	if err != nil {
		return false, err
	}
	var liveSources []string
	for _, id := range sources {
		if live[id] {
			liveSources = append(liveSources, id)
		}
	}
	if len(liveSources) == 0 {
		return false, nil
	}
	recs, err = s.query(ctx, c, s.foldTwinSQL(ctx, ts, mergedText, twin.String(), obs.String(), twinText, observationText, liveSources))
	return len(recs) > 0, err
}

func (s *Store) rewriteObservationSQL(ctx context.Context, ts TextSearch, observationID, text string, embedding *string, sourceIDs, tagList []string, b TemporalBounds) Statement {
	return Statement{SQL: `
            UPDATE ` + s.Table(ctx, "memory_units") + `
            SET text = $1,
                embedding = $2::vector,
                source_memory_ids = $3,
                proof_count = $4,
                tags = $10,
                updated_at = now(),
                event_date = COALESCE(LEAST(event_date, COALESCE($6, event_date)), $6),
                occurred_start = COALESCE(LEAST(occurred_start, COALESCE($7, occurred_start)), $7),
                occurred_end = COALESCE(GREATEST(occurred_end, COALESCE($8, occurred_end)), $8),
                mentioned_at = COALESCE(GREATEST(mentioned_at, COALESCE($9, mentioned_at)), $9)` + ts.updateClause("$1") + `
            WHERE id = $5
            `, Args: []any{text, embedding, orEmpty(sourceIDs), len(sourceIDs), observationID,
		b.EventDate, b.OccurredStart, b.OccurredEnd, b.MentionedAt, orEmpty(tagList)}}
}

// RewriteObservation rewrites the observation in place, widening its dates by b; proof_count is
// len(sourceIDs). False when the row is gone.
func (s *Store) RewriteObservation(ctx context.Context, c *tx.Conn, ts TextSearch, observationID, text string, embedding *string, sourceIDs, tagList []string, b TemporalBounds) (bool, error) {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return false, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	st := s.rewriteObservationSQL(ctx, ts, id.String(), text, embedding, sourceIDs, tagList, b)
	n, err := c.RowsAffected(ctx, st.SQL, st.Args...)
	return n != 0, err
}

// NewObservation is the row InsertObservation writes.
type NewObservation struct {
	ID                                                 uuid.UUID
	Text                                               string
	Embedding                                          *string
	SourceMemoryIDs                                    []string
	Tags                                               []string
	EventDate, OccurredStart, OccurredEnd, MentionedAt *time.Time
}

func (s *Store) insertObservationSQL(ctx context.Context, ts TextSearch, bankID string, o NewObservation) Statement {
	svCol, svVal := "", ""
	if e := ts.observationExpr("$3"); e != "" {
		svCol, svVal = ", search_vector", ", "+e
	}
	return Statement{SQL: `
            INSERT INTO ` + s.Table(ctx, "memory_units") + ` (
                id, bank_id, text, fact_type, embedding, proof_count, source_memory_ids,
                tags, event_date, occurred_start, occurred_end, mentioned_at` + svCol + `
            )
            VALUES ($1, $2, $3, 'observation', $4::vector, $11, $5, $6, $7, $8, $9, $10` + svVal + `)
            RETURNING id
        `, Args: []any{o.ID.String(), bankID, o.Text, o.Embedding, orEmpty(o.SourceMemoryIDs), orEmpty(o.Tags),
		o.EventDate, o.OccurredStart, o.OccurredEnd, o.MentionedAt, len(o.SourceMemoryIDs)}}
}

// InsertObservation inserts a new observation row with proof_count len(SourceMemoryIDs) and
// returns its id.
func (s *Store) InsertObservation(ctx context.Context, c *tx.Conn, ts TextSearch, bankID string, o NewObservation) (string, error) {
	recs, err := s.query(ctx, c, s.insertObservationSQL(ctx, ts, bankID, o))
	if err != nil {
		return "", err
	}
	if len(recs) == 0 {
		return "", errors.New("insert_observation returned no row")
	}
	return uuidText(recs[0].Get("id")), nil
}

func (s *Store) deleteObservationSQL(ctx context.Context, bankID, observationID string) []Statement {
	return []Statement{
		{SQL: "DELETE FROM " + s.Table(ctx, "memory_units") + " WHERE id = $1 AND bank_id = $2 AND fact_type = 'observation'",
			Args: []any{observationID, bankID}},
		{SQL: "DELETE FROM " + s.Table(ctx, "observation_history") + " WHERE bank_id = $1 AND observation_id = $2",
			Args: []any{bankID, observationID}},
	}
}

// DeleteObservation deletes one observation row; its history stays (DeleteObservationHistory).
func (s *Store) DeleteObservation(ctx context.Context, c *tx.Conn, bankID, observationID string) error {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	return s.exec(ctx, c, s.deleteObservationSQL(ctx, bankID, id.String())[0])
}

// DeleteObservationHistory drops the bank's history rows of one observation.
func (s *Store) DeleteObservationHistory(ctx context.Context, c *tx.Conn, bankID, observationID string) error {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	return s.exec(ctx, c, s.deleteObservationSQL(ctx, bankID, id.String())[1])
}

// ObservationHistorySnapshot is an observation's state before an update, stored as one
// observation_history content blob; the temporal fields are ISO strings.
type ObservationHistorySnapshot struct {
	PreviousText          *string
	PreviousTags          []string
	PreviousOccurredStart *string
	PreviousOccurredEnd   *string
	PreviousMentionedAt   *string
	NewSourceMemoryIDs    []string
}

func optAny[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func listOrNone(xs []string) any {
	if xs == nil {
		return nil
	}
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// JSON is the snapshot as ASCII-escaped JSON in field order; nil lists are null.
func (h ObservationHistorySnapshot) JSON() (string, error) {
	m := pyjson.NewOrderedMap()
	m.Set("previous_text", optAny(h.PreviousText))
	m.Set("previous_tags", listOrNone(h.PreviousTags))
	m.Set("previous_occurred_start", optAny(h.PreviousOccurredStart))
	m.Set("previous_occurred_end", optAny(h.PreviousOccurredEnd))
	m.Set("previous_mentioned_at", optAny(h.PreviousMentionedAt))
	m.Set("new_source_memory_ids", listOrNone(h.NewSourceMemoryIDs))
	return pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
}

func (s *Store) historyAppendSQL(ctx context.Context, bankID, observationID, content string, maxEntries int) []Statement {
	h := s.Table(ctx, "observation_history")
	return []Statement{
		{SQL: `
        INSERT INTO ` + h + ` (observation_id, bank_id, content, changed_at)
        VALUES ($1, $2, $3::jsonb, now())
        `, Args: []any{observationID, bankID, content}},
		{SQL: `
            DELETE FROM ` + h + `
            WHERE observation_id = $1
              AND id NOT IN (
                  SELECT id FROM ` + h + `
                  WHERE observation_id = $1
                  ORDER BY changed_at DESC, id DESC
                  LIMIT $2
              )
            `, Args: []any{observationID, maxEntries}},
	}
}

// AppendObservationHistory inserts one snapshot and trims the observation's history to the
// newest maxEntries (no trim when maxEntries <= 0). A foreign key violation is logged and skipped.
func (s *Store) AppendObservationHistory(ctx context.Context, c *tx.Conn, bankID, observationID string, snap ObservationHistorySnapshot, maxEntries int) error {
	id, err := uuid.Parse(observationID)
	if err != nil {
		return &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	content, err := snap.JSON()
	if err != nil {
		return err
	}
	sts := s.historyAppendSQL(ctx, bankID, id.String(), content, maxEntries)
	if err := s.exec(ctx, c, sts[0]); err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23503" {
			slog.WarnContext(ctx, fmt.Sprintf("FK violation writing observation_history for %s: "+
				"observation was removed before history could be written (race with parallel consolidation). Skipping.", observationID))
			return nil
		}
		return err
	}
	if maxEntries > 0 {
		return s.exec(ctx, c, sts[1])
	}
	return nil
}

func (s *Store) pendingRefreshTagsSQL(ctx context.Context, operationID string, forUpdate bool) Statement {
	lock := ""
	if forUpdate {
		lock = " FOR UPDATE"
	}
	return Statement{SQL: "SELECT task_payload FROM " + s.Table(ctx, "async_operations") + " WHERE operation_id = $1" + lock,
		Args: []any{operationID}}
}

func taskPayload(v any) *pyjson.OrderedMap {
	if m, ok := ParseJSON(v).(*pyjson.OrderedMap); ok {
		return m
	}
	return pyjson.NewOrderedMap()
}

func payloadTags(p *pyjson.OrderedMap) []string {
	v, _ := p.Get("pending_refresh_tags")
	xs, _ := v.([]any)
	out := []string{}
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Store) pendingRefreshTagsUpdateSQL(ctx context.Context, operationID, body string) Statement {
	return Statement{SQL: "UPDATE " + s.Table(ctx, "async_operations") +
		" SET task_payload = $1::jsonb, updated_at = now() WHERE operation_id = $2", Args: []any{body, operationID}}
}

// mergePendingRefreshTags is the task payload with newTags unioned into its sorted
// pending_refresh_tags, as ASCII-escaped JSON text (pyjson.Dumps); changed is false when nothing was new.
func mergePendingRefreshTags(taskPayloadValue any, newTags []string) (body string, changed bool, err error) {
	payload := taskPayload(taskPayloadValue)
	existing := payloadTags(payload)
	merged := slices.Concat(existing, newTags)
	slices.Sort(merged)
	merged = slices.Compact(merged)
	if len(merged) == len(existing) {
		return "", false, nil
	}
	payload.Set("pending_refresh_tags", listOrNone(merged))
	body, err = pyjson.Dumps(payload, pyjson.Options{EnsureASCII: true})
	return body, err == nil, err
}

// PersistPendingRefreshTags unions newTags into the operation's task_payload
// pending_refresh_tags (sorted), under FOR UPDATE; no write when nothing is new.
func (s *Store) PersistPendingRefreshTags(ctx context.Context, c *tx.Conn, operationID string, newTags []string) error {
	op, err := uuid.Parse(operationID)
	if err != nil {
		return &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	recs, err := s.query(ctx, c, s.pendingRefreshTagsSQL(ctx, op.String(), true))
	if err != nil || len(recs) == 0 {
		return err
	}
	body, changed, err := mergePendingRefreshTags(recs[0].Get("task_payload"), newTags)
	if err != nil || !changed {
		return err
	}
	return s.exec(ctx, c, s.pendingRefreshTagsUpdateSQL(ctx, op.String(), body))
}

// ReadPendingRefreshTags is the operation's durable pending_refresh_tags, sorted.
func (s *Store) ReadPendingRefreshTags(ctx context.Context, c *tx.Conn, operationID string) ([]string, error) {
	op, err := uuid.Parse(operationID)
	if err != nil {
		return nil, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	recs, err := s.query(ctx, c, s.pendingRefreshTagsSQL(ctx, op.String(), false))
	if err != nil || len(recs) == 0 {
		return []string{}, err
	}
	return payloadTags(taskPayload(recs[0].Get("task_payload"))), nil
}

// ClearObservationsAndRequeue deletes the bank's observations, clears consolidated_at on its
// facts and returns how many observations there were.
func (s *Store) ClearObservationsAndRequeue(ctx context.Context, c *tx.Conn, bankID string) (int64, error) {
	mu := s.Table(ctx, "memory_units")
	var n int64
	if err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+mu+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+mu+" WHERE bank_id = $1 AND fact_type = 'observation'", bankID); err != nil {
		return 0, err
	}
	_, err := c.Exec(ctx, "UPDATE "+mu+" SET consolidated_at = NULL WHERE bank_id = $1 AND fact_type IN ('experience', 'world')", bankID)
	return n, err
}

// RequeueBatchSize is how many failed facts one RequeueFailedConsolidation update clears.
var RequeueBatchSize = 1000

// RequeueFailedConsolidation clears the failure, consolidated and outage markers on the bank's
// failed facts and returns how many it cleared: one read finds the ids, then updates of
// RequeueBatchSize ids clear them, each committing on its own (no transaction of its own).
func (s *Store) RequeueFailedConsolidation(ctx context.Context, c *tx.Conn, bankID string) (int64, error) {
	mu := s.Table(ctx, "memory_units")
	rows, err := c.Query(ctx, `
        SELECT id FROM `+mu+`
        WHERE bank_id = $1
          AND consolidation_failed_at IS NOT NULL
          AND fact_type IN ('experience', 'world')
        ORDER BY id
        `, bankID)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	var n int64
	for start := 0; start < len(ids); start += RequeueBatchSize {
		tag, err := c.Exec(ctx, `
            UPDATE `+mu+`
            SET consolidation_failed_at = NULL, consolidated_at = NULL,
                consolidation_outage_failures = NULL, consolidation_outage_at = NULL
            WHERE bank_id = $1
              AND id = ANY($2::uuid[])
              AND consolidation_failed_at IS NOT NULL
            `, bankID, ids[start:min(start+RequeueBatchSize, len(ids))])
		if err != nil {
			return n, err
		}
		n += tag.RowsAffected()
	}
	return n, nil
}

// RecordConsolidationOutage counts a consolidation run a provider outage stopped on the fact,
// at most once per minInterval, and returns the count; updated_at stays.
func (s *Store) RecordConsolidationOutage(ctx context.Context, c *tx.Conn, bankID, unitID string, now time.Time, minInterval time.Duration) (int, error) {
	id, err := uuid.Parse(unitID)
	if err != nil {
		return 0, &ValueError{Msg: "badly formed hexadecimal UUID string"}
	}
	var count *int64
	err = c.QueryRow(ctx, `
        UPDATE `+s.Table(ctx, "memory_units")+`
        SET consolidation_outage_failures = CASE
                WHEN consolidation_outage_at IS NULL OR consolidation_outage_at <= $3
                THEN COALESCE(consolidation_outage_failures, 0) + 1
                ELSE COALESCE(consolidation_outage_failures, 0) END,
            consolidation_outage_at = CASE
                WHEN consolidation_outage_at IS NULL OR consolidation_outage_at <= $3
                THEN CAST($4 AS TIMESTAMP WITH TIME ZONE) ELSE consolidation_outage_at END
        WHERE bank_id = $1 AND id = $2
        RETURNING consolidation_outage_failures
        `, bankID, id.String(), now.Add(-minInterval), now).Scan(&count)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	if count == nil {
		return 0, nil
	}
	return int(*count), nil
}

// RequeueSourceMemory clears one fact's consolidated_at; updated_at stays.
func (s *Store) RequeueSourceMemory(ctx context.Context, c *tx.Conn, bankID string, unitID uuid.UUID) error {
	_, err := c.Exec(ctx, `
        UPDATE `+s.Table(ctx, "memory_units")+`
        SET consolidated_at = NULL
        WHERE id = $1
          AND bank_id = $2
          AND fact_type IN ('experience', 'world')
        `, unitID.String(), bankID)
	return err
}

// ScopeCount is one observation scope (its sorted tags) and how many observations it holds.
type ScopeCount struct {
	Tags  []string
	Count int64
}

// ScopeCounts is one page of a bank's observation scope histogram.
type ScopeCounts struct {
	Scopes               []ScopeCount
	Total, Limit, Offset int64
}

func (s *Store) observationScopeCountsSQL(ctx context.Context, bankID string, limit, offset int, groups []tags.Group) (Statement, error) {
	gc, err := tags.GroupsWhereClause(groups, 2, "")
	if err != nil {
		return Statement{}, err
	}
	li := gc.Next
	return Statement{SQL: `
        WITH raw_counts AS (
            SELECT tags, COUNT(*) AS count
            FROM ` + s.Table(ctx, "memory_units") + `
            WHERE bank_id = $1 AND fact_type = 'observation' ` + gc.SQL + `
            GROUP BY tags
        ),
        scopes AS MATERIALIZED (
            SELECT COALESCE(ARRAY(SELECT unnest(tags) ORDER BY 1), '{}'::text[]) AS scope,
                   SUM(count)::bigint AS count
            FROM raw_counts
            GROUP BY 1
        ),
        page AS (
            SELECT scope, count FROM scopes
            ORDER BY count DESC, scope
            LIMIT $` + strconv.Itoa(li) + ` OFFSET $` + strconv.Itoa(li+1) + `
        )
        SELECT tally.total, page.scope, page.count
        FROM (SELECT COUNT(*) AS total FROM scopes) tally
        LEFT JOIN page ON TRUE
        ORDER BY page.count DESC, page.scope
        `, Args: slices.Concat([]any{bankID}, gc.Params, []any{limit, offset})}, nil
}

// ObservationScopeCounts pages the bank's distinct observation scopes, most populous first;
// groups keeps only the observations they admit.
func (s *Store) ObservationScopeCounts(ctx context.Context, c *tx.Conn, bankID string, limit, offset int, groups []tags.Group) (ScopeCounts, error) {
	st, err := s.observationScopeCountsSQL(ctx, bankID, limit, offset, groups)
	if err != nil {
		return ScopeCounts{}, err
	}
	recs, err := s.query(ctx, c, st)
	if err != nil {
		return ScopeCounts{}, err
	}
	out := ScopeCounts{Scopes: []ScopeCount{}, Limit: int64(limit), Offset: int64(offset)}
	if len(recs) > 0 {
		out.Total, _ = recs[0].Get("total").(int64)
	}
	for _, r := range recs {
		if r.Get("scope") == nil {
			continue
		}
		n, _ := r.Get("count").(int64)
		out.Scopes = append(out.Scopes, ScopeCount{Tags: stringArray(r.Get("scope")), Count: n})
	}
	return out, nil
}
