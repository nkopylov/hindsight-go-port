package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// LockDocumentRow row-locks the document until the transaction ends; no row locks nothing.
func (s *Store) LockDocumentRow(ctx context.Context, c *tx.Conn, bankID, documentID string) error {
	rows, err := c.Query(ctx, "SELECT content_hash FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2 FOR UPDATE",
		documentID, bankID)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

// DocumentSourceUnits are the document's experience/world unit ids and its total unit count.
func (s *Store) DocumentSourceUnits(ctx context.Context, c *tx.Conn, bankID, documentID string) ([]uuid.UUID, int64, error) {
	mu := s.Table(ctx, "memory_units")
	rows, err := c.Query(ctx, "SELECT id FROM "+mu+" WHERE document_id = $1 AND bank_id = $2 AND fact_type IN ('experience', 'world')",
		documentID, bankID)
	if err != nil {
		return nil, 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, 0, err
	}
	var n int64
	err = c.QueryRow(ctx, "SELECT COUNT(*) FROM "+mu+" WHERE document_id = $1 AND bank_id = $2", documentID, bankID).Scan(&n)
	return ids, n, err
}

// DeleteDocumentRows deletes the document row (its FK cascade takes the units), first locking the
// units in id order and then deleting their links in lock order; it returns whether a row went and the uploaded original's storage key.
func (s *Store) DeleteDocumentRows(ctx context.Context, c *tx.Conn, bankID, documentID string, unitIDs []uuid.UUID) (bool, *string, error) {
	docs := s.Table(ctx, "documents")
	var key *string
	err := c.QueryRow(ctx, "SELECT file_storage_key FROM "+docs+" WHERE id = $1 AND bank_id = $2", documentID, bankID).Scan(&key)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, nil, err
	}
	if err := s.lockMemoriesForDelete(ctx, c, bankID, "document_id = $2", documentID); err != nil {
		return false, nil, err
	}
	if err := s.DeleteUnitLinks(ctx, c, bankID, unitIDs, nil); err != nil {
		return false, nil, err
	}
	var id string
	err = c.QueryRow(ctx, "DELETE FROM "+docs+" WHERE id = $1 AND bank_id = $2 RETURNING id", documentID, bankID).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, key, nil
	case err != nil:
		return false, nil, err
	}
	return id != "", key, nil
}

// DeleteDocumentTraces deletes the LLM requests of the document's runs and of every run that
// created or consumed one of unitIDs, locked in id order.
func (s *Store) DeleteDocumentTraces(ctx context.Context, c *tx.Conn, bankID, documentID string, unitIDs []uuid.UUID) error {
	llm := s.Table(ctx, "llm_requests")
	_, err := c.Exec(ctx, "WITH target AS MATERIALIZED (SELECT id FROM "+llm+" WHERE bank_id = $1 AND (metadata->>'document_id' = $2"+
		" OR metadata->'memory_ids' ?| $3::text[]"+
		" OR metadata->'source_memory_ids' ?| $3::text[]) ORDER BY id FOR UPDATE) "+
		"DELETE FROM "+llm+" t USING target WHERE t.id = target.id", bankID, documentID, uuidTexts(unitIDs))
	return err
}

// DropDocumentAttachments deletes the document's attachment rows and returns the storage keys no
// attachment row of the bank names any more.
func (s *Store) DropDocumentAttachments(ctx context.Context, c *tx.Conn, bankID, documentID string) ([]string, error) {
	att := s.Table(ctx, "attachments")
	rows, err := c.Query(ctx, "SELECT storage_key FROM "+att+" WHERE bank_id = $1 AND document_id = $2", bankID, documentID)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+att+" WHERE bank_id = $1 AND document_id = $2", bankID, documentID); err != nil {
		return nil, err
	}
	var wanted []string
	for _, k := range keys {
		if !containsString(wanted, k) {
			wanted = append(wanted, k)
		}
	}
	rows, err = c.Query(ctx, "SELECT DISTINCT storage_key FROM "+att+" WHERE bank_id = $1 AND storage_key = ANY($2::text[])", bankID, wanted)
	if err != nil {
		return nil, err
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range wanted {
		if !containsString(named, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// CurrentDocumentTags is the document row's tags (NULL reads as empty); found is false when there
// is no row. forUpdate holds a FOR NO KEY UPDATE lock until the transaction ends.
func (s *Store) CurrentDocumentTags(ctx context.Context, c *tx.Conn, bankID, documentID string, forUpdate bool) (bool, []string, error) {
	lock := ""
	if forUpdate {
		lock = " FOR NO KEY UPDATE"
	}
	var tags []string
	err := c.QueryRow(ctx, "SELECT tags FROM "+s.Table(ctx, "documents")+" WHERE id = $1 AND bank_id = $2"+lock, documentID, bankID).Scan(&tags)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if tags == nil {
		tags = []string{}
	}
	return true, tags, nil
}

// UpdateDocumentTags stamps the document row and sets its tags (when tags is non-nil) and the
// observation scopes its retain params carry (when scopes is non-nil); false when there is no row.
func (s *Store) UpdateDocumentTags(ctx context.Context, c *tx.Conn, bankID, documentID string, tags []string, scopes any) (bool, error) {
	docs := s.Table(ctx, "documents")
	set := "updated_at = now()"
	var args []any
	p := 1
	if tags != nil {
		set += fmt.Sprintf(", tags = $%d", p)
		args = append(args, tags)
		p++
	}
	args = append(args, documentID, bankID)
	var found string
	err := c.QueryRow(ctx, fmt.Sprintf(`
        UPDATE %s
        SET %s
        WHERE id = $%d AND bank_id = $%d
        RETURNING id
        `, docs, set, p, p+1), args...).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if found == "" || scopes == nil {
		return found != "", nil
	}
	var raw *string
	if err := c.QueryRow(ctx, "SELECT retain_params FROM "+docs+" WHERE id = $1 AND bank_id = $2", documentID, bankID).Scan(&raw); err != nil {
		return false, err
	}
	params := pyjson.NewOrderedMap()
	if raw != nil && *raw != "" {
		v, err := pyjson.LoadsString(*raw)
		if err != nil {
			return false, err
		}
		if pyval.Truthy(v) {
			m, ok := v.(*pyjson.OrderedMap)
			if !ok {
				return false, &TypeError{Msg: fmt.Sprintf("'%s' object does not support item assignment", pyval.TypeName(v))}
			}
			params = m
		}
	}
	params.Set("observation_scopes", scopesJSONValue(scopes))
	text, err := pyjson.Dumps(params, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return false, err
	}
	_, err = c.Exec(ctx, "UPDATE "+docs+" SET retain_params = $1 WHERE id = $2 AND bank_id = $3", text, documentID, bankID)
	return err == nil, err
}

// scopesJSONValue is a scopes value in the form pyjson encodes.
func scopesJSONValue(v any) any {
	l, ok := v.([][]string)
	if !ok {
		return v
	}
	out := make([]any, len(l))
	for i, s := range l {
		e := make([]any, len(s))
		for k, t := range s {
			e[k] = t
		}
		out[i] = e
	}
	return out
}

// ScopesJSON is json.dumps of a scopes value.
func ScopesJSON(v any) (string, error) {
	return pyjson.Dumps(scopesJSONValue(v), pyjson.Options{EnsureASCII: true})
}

// RetagResult is what a retag invalidated and requeued.
type RetagResult struct {
	InvalidatedObservations, RequeuedUnits int
}

// Retagger gives each unit's tags and observation scopes after a document retag: Retagged maps a
// unit's tags to its new ones; Rescoped maps its stored scopes (decoded JSON) to the new value and
// its JSON, or ok=false when they do not change.
type Retagger struct {
	Retagged func(existing []string) []string
	Rescoped func(scopes any) (value any, text string, ok bool, err error)
}

// RetagDocumentMemories deletes the observations built on the document's units whose observation
// scopes the retag moves, requeues their sources, writes the units' new scopes and tags (tags nil:
// a scope change alone), and requeues every unit that moved.
func (s *Store) RetagDocumentMemories(ctx context.Context, c *tx.Conn, bankID, documentID string, tags []string, r Retagger, changes *history.ObservationChanges) (RetagResult, error) {
	mu := s.Table(ctx, "memory_units")
	rows, err := c.Query(ctx, "SELECT id, tags, fact_type, observation_scopes FROM "+mu+" "+
		"WHERE document_id = $1 AND bank_id = $2", documentID, bankID)
	if err != nil {
		return RetagResult{}, err
	}
	recs, err := CollectRecords(rows)
	if err != nil {
		return RetagResult{}, err
	}
	type unit struct {
		id       uuid.UUID
		tags     []string
		factType string
		scopes   any
	}
	units := make([]unit, len(recs))
	for i, rec := range recs {
		u := unit{id: rec.Get("id").(uuid.UUID), factType: fmt.Sprint(rec.Get("fact_type"))}
		if l, ok := rec.Get("tags").([]any); ok {
			u.tags = make([]string, len(l))
			for k, t := range l {
				u.tags[k] = fmt.Sprint(t)
			}
		}
		if raw := rec.Get("observation_scopes"); raw != nil {
			if u.scopes, err = pyjson.LoadsString(raw.(string)); err != nil {
				return RetagResult{}, err
			}
		}
		units[i] = u
	}

	var moved []uuid.UUID
	for _, u := range units {
		if u.factType != "experience" && u.factType != "world" {
			continue
		}
		newScopes, _, ok, err := r.Rescoped(u.scopes)
		if err != nil {
			return RetagResult{}, err
		}
		if !ok {
			newScopes = u.scopes
		}
		changed, err := obscopes.WriteScopesChanged(u.tags, u.scopes, r.Retagged(u.tags), newScopes)
		if err != nil {
			return RetagResult{}, err
		}
		if changed {
			moved = append(moved, u.id)
		}
	}

	type group struct {
		key string
		ids []uuid.UUID
	}
	var byScopes []*group
	for _, u := range units {
		_, text, ok, err := r.Rescoped(u.scopes)
		if err != nil {
			return RetagResult{}, err
		}
		if !ok {
			continue
		}
		var g *group
		for _, x := range byScopes {
			if x.key == text {
				g = x
			}
		}
		if g == nil {
			g = &group{key: text}
			byScopes = append(byScopes, g)
		}
		g.ids = append(g.ids, u.id)
	}

	var ownWritten []uuid.UUID
	if tags != nil {
		for _, u := range units {
			ownWritten = append(ownWritten, u.id)
		}
	} else {
		for _, g := range byScopes {
			ownWritten = append(ownWritten, g.ids...)
		}
	}
	invalidated, err := s.DeleteStaleObservations(ctx, c, bankID, moved, ownWritten, changes)
	if err != nil {
		return RetagResult{}, err
	}

	for _, g := range byScopes {
		if _, err := c.Exec(ctx, "UPDATE "+mu+" SET observation_scopes = $1 "+
			"WHERE bank_id = $2 AND id = ANY($3::uuid[])", g.key, bankID, uuidTexts(g.ids)); err != nil {
			return RetagResult{}, err
		}
	}

	if tags == nil {
		if len(moved) > 0 {
			if _, err := c.Exec(ctx, "UPDATE "+mu+" SET updated_at = now() WHERE bank_id = $1 AND id = ANY($2::uuid[])",
				bankID, uuidTexts(moved)); err != nil {
				return RetagResult{}, err
			}
		}
	} else {
		if _, err := c.Exec(ctx, "UPDATE "+mu+" SET tags = $1, updated_at = now() WHERE document_id = $2 AND bank_id = $3",
			tags, documentID, bankID); err != nil {
			return RetagResult{}, err
		}
		type final struct {
			tags []string
			ids  []uuid.UUID
		}
		var byFinal []*final
		for _, u := range units {
			f := r.Retagged(u.tags)
			if equalStrings(f, tags) {
				continue
			}
			var g *final
			for _, x := range byFinal {
				if equalStrings(x.tags, f) {
					g = x
				}
			}
			if g == nil {
				g = &final{tags: f}
				byFinal = append(byFinal, g)
			}
			g.ids = append(g.ids, u.id)
		}
		for _, g := range byFinal {
			if _, err := c.Exec(ctx, "UPDATE "+mu+" SET tags = $1, updated_at = now() "+
				"WHERE document_id = $2 AND bank_id = $3 AND id = ANY($4::uuid[])", g.tags, documentID, bankID, uuidTexts(g.ids)); err != nil {
				return RetagResult{}, err
			}
		}
	}

	if len(moved) > 0 {
		if _, err := c.Exec(ctx, `
            UPDATE `+mu+`
            SET consolidated_at = NULL
            WHERE id = ANY($1::uuid[])
              AND fact_type IN ('experience', 'world')
            `, uuidTexts(moved)); err != nil {
			return RetagResult{}, err
		}
	}
	return RetagResult{InvalidatedObservations: invalidated, RequeuedUnits: len(moved)}, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// BankMemoriesOfType are a bank's memory ids of one fact type (source types only) and the count.
func (s *Store) BankMemoriesOfType(ctx context.Context, c *tx.Conn, bankID, factType string) ([]uuid.UUID, int64, error) {
	mu := s.Table(ctx, "memory_units")
	var ids []uuid.UUID
	if factType == "experience" || factType == "world" {
		rows, err := c.Query(ctx, "SELECT id FROM "+mu+" WHERE bank_id = $1 AND fact_type = $2", bankID, factType)
		if err != nil {
			return nil, 0, err
		}
		if ids, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
			return nil, 0, err
		}
	}
	var n int64
	err := c.QueryRow(ctx, "SELECT COUNT(*) FROM "+mu+" WHERE bank_id = $1 AND fact_type = $2", bankID, factType).Scan(&n)
	return ids, n, err
}

// DeleteBankMemoriesOfType deletes a bank's live and archived memories of one fact type: the
// rows locked in id order, then their links in lock order, then the rows.
func (s *Store) DeleteBankMemoriesOfType(ctx context.Context, c *tx.Conn, bankID, factType string, unitIDs []uuid.UUID) error {
	if err := s.lockMemoriesForDelete(ctx, c, bankID, "fact_type = $2", factType); err != nil {
		return err
	}
	if err := s.DeleteUnitLinks(ctx, c, bankID, unitIDs, nil); err != nil {
		return err
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND fact_type = $2", bankID, factType); err != nil {
		return err
	}
	_, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "invalidated_memory_units")+" WHERE bank_id = $1 AND fact_type = $2", bankID, factType)
	return err
}
