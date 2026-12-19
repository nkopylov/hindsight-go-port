package pg

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// idGroup is the most ids one statement binds (upstream keeps Oracle's IN-list cap).
const idGroup = 1000

// DocumentSelector picks a bank's documents for a bulk delete; every set filter must hold. A nil
// DocumentIDs or IDPrefix does not filter; an empty, non-nil DocumentIDs selects nothing.
type DocumentSelector struct {
	DocumentIDs []string
	IDPrefix    *string
	Tags        []string
	TagsMatch   tags.Match
	Metadata    map[string]string
}

// IsEmpty reports a selector with no filter, which would select every document.
func (d DocumentSelector) IsEmpty() bool {
	return d.DocumentIDs == nil && d.IDPrefix == nil && len(d.Tags) == 0 && len(d.Metadata) == 0
}

// Matches applies the id and metadata filters to one document; the tag filter is the query's.
func (d DocumentSelector) Matches(documentID string, metadata *pyjson.OrderedMap) bool {
	if d.DocumentIDs != nil && !slices.Contains(d.DocumentIDs, documentID) {
		return false
	}
	if d.IDPrefix != nil && !strings.HasPrefix(documentID, *d.IDPrefix) {
		return false
	}
	for k, want := range d.Metadata {
		if metadata == nil {
			return false
		}
		v, ok := metadata.Get(k)
		if !ok {
			return false
		}
		got, err := pyfmt.Format("{}", []any{v}, nil)
		if err != nil || got != want {
			return false
		}
	}
	return true
}

// SelectDocumentIDs are the sorted ids of the bank's documents sel matches. Ids, prefix and tags
// filter in SQL; metadata filters on retain_params.metadata in Go.
func (s *Store) SelectDocumentIDs(ctx context.Context, c *tx.Conn, bankID string, sel DocumentSelector) ([]string, error) {
	where := []string{"bank_id = $1"}
	params := []any{bankID}
	if sel.IDPrefix != nil {
		literal := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(*sel.IDPrefix)
		params = append(params, literal+"%")
		where = append(where, fmt.Sprintf("id LIKE $%d ESCAPE '!'", len(params)))
	}
	clause, err := tags.WhereClause(sel.Tags, len(params)+1, "", sel.TagsMatch)
	if err != nil {
		return nil, err
	}
	params = append(params, clause.Params...)
	columns := "id, NULL::text"
	if len(sel.Metadata) > 0 {
		columns = "id, retain_params::text"
	}
	sql := "SELECT " + columns + " FROM " + s.Table(ctx, "documents") + " WHERE " + strings.Join(where, " AND ") + " " + clause.SQL

	type row struct {
		id     string
		params *string
	}
	collect := func(args []any, q string) ([]row, error) {
		rows, err := c.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var x row
			err := r.Scan(&x.id, &x.params)
			return x, err
		})
	}
	var found []row
	if sel.DocumentIDs == nil {
		if found, err = collect(params, sql); err != nil {
			return nil, err
		}
	} else {
		wanted := slices.Clone(sel.DocumentIDs)
		slices.Sort(wanted)
		wanted = slices.Compact(wanted)
		for start := 0; start < len(wanted); start += idGroup {
			args := append(slices.Clone(params), wanted[start:min(start+idGroup, len(wanted))])
			part, err := collect(args, fmt.Sprintf("%s AND id = ANY($%d)", sql, len(params)+1))
			if err != nil {
				return nil, err
			}
			found = append(found, part...)
		}
	}
	out := []string{}
	for _, r := range found {
		var metadata *pyjson.OrderedMap
		if len(sel.Metadata) > 0 && r.params != nil {
			v, err := pyjson.LoadsString(*r.params)
			if err != nil {
				return nil, err
			}
			if m, ok := v.(*pyjson.OrderedMap); ok {
				if md, ok := m.Get("metadata"); ok {
					metadata, _ = md.(*pyjson.OrderedMap)
				}
			}
		}
		if sel.Matches(r.id, metadata) {
			out = append(out, r.id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// LockDocumentRows row-locks a batch of documents in id order.
func (s *Store) LockDocumentRows(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) error {
	ordered := slices.Clone(documentIDs)
	slices.Sort(ordered)
	for start := 0; start < len(ordered); start += idGroup {
		if _, err := c.Exec(ctx, "SELECT id FROM "+s.Table(ctx, "documents")+" WHERE bank_id = $1 AND id = ANY($2) ORDER BY id FOR UPDATE",
			bankID, ordered[start:min(start+idGroup, len(ordered))]); err != nil {
			return err
		}
	}
	return nil
}

// DocumentsSourceUnits are a batch's experience/world unit ids and its total unit count.
func (s *Store) DocumentsSourceUnits(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string) ([]uuid.UUID, int64, error) {
	var ids []uuid.UUID
	var count int64
	for start := 0; start < len(documentIDs); start += idGroup {
		rows, err := c.Query(ctx, "SELECT id, fact_type FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND document_id = ANY($2)",
			bankID, documentIDs[start:min(start+idGroup, len(documentIDs))])
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var id uuid.UUID
			var factType string
			if err := rows.Scan(&id, &factType); err != nil {
				rows.Close()
				return nil, 0, err
			}
			count++
			if factType == "experience" || factType == "world" {
				ids = append(ids, id)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	return ids, count, nil
}

// DeleteDocumentsRows deletes a batch of documents set-based: the units' links once, then per id
// group the memories locked in id order and the documents rows, whose cascade takes the memories.
// It returns the ids that existed and their uploaded originals' storage keys.
func (s *Store) DeleteDocumentsRows(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string, unitIDs []uuid.UUID) ([]string, []string, error) {
	docs := s.Table(ctx, "documents")
	if err := s.DeleteUnitLinks(ctx, c, bankID, unitIDs, nil); err != nil {
		return nil, nil, err
	}
	deleted, keys := []string{}, []string{}
	for start := 0; start < len(documentIDs); start += idGroup {
		group := documentIDs[start:min(start+idGroup, len(documentIDs))]
		if err := s.lockMemoriesForDelete(ctx, c, bankID, "document_id = ANY($2)", group); err != nil {
			return nil, nil, err
		}
		rows, err := c.Query(ctx, "SELECT id, file_storage_key FROM "+docs+" WHERE bank_id = $1 AND id = ANY($2)", bankID, group)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id string
			var key *string
			if err := rows.Scan(&id, &key); err != nil {
				rows.Close()
				return nil, nil, err
			}
			deleted = append(deleted, id)
			if key != nil && *key != "" {
				keys = append(keys, *key)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		if _, err := c.Exec(ctx, "DELETE FROM "+docs+" WHERE bank_id = $1 AND id = ANY($2)", bankID, group); err != nil {
			return nil, nil, err
		}
	}
	return deleted, keys, nil
}

// DeleteDocumentsTraces is DeleteDocumentTraces for a batch of documents.
func (s *Store) DeleteDocumentsTraces(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string, unitIDs []uuid.UUID) error {
	llm := s.Table(ctx, "llm_requests")
	_, err := c.Exec(ctx, "WITH target AS MATERIALIZED (SELECT id FROM "+llm+" WHERE bank_id = $1 AND (metadata->>'document_id' = ANY($2::text[])"+
		" OR metadata->'memory_ids' ?| $3::text[]"+
		" OR metadata->'source_memory_ids' ?| $3::text[]) ORDER BY id FOR UPDATE) "+
		"DELETE FROM "+llm+" t USING target WHERE t.id = target.id", bankID, documentIDs, uuidTexts(unitIDs))
	return err
}

// lockMemoriesForDelete locks, in id order, the memory rows a DELETE or FK cascade is about to
// remove; where selects them with $2 bound to arg.
func (s *Store) lockMemoriesForDelete(ctx context.Context, c *tx.Conn, bankID, where string, arg any) error {
	_, err := c.Exec(ctx, "SELECT id FROM "+s.Table(ctx, "memory_units")+" WHERE bank_id = $1 AND "+where+" ORDER BY id FOR UPDATE", bankID, arg)
	return err
}

// LockMemoryIDsForDelete locks unitIDs in id order, in ascending groups, before their links go.
func (s *Store) LockMemoryIDsForDelete(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID) error {
	ids := slices.Clone(unitIDs)
	slices.SortFunc(ids, compareUUID)
	ids = slices.Compact(ids)
	for start := 0; start < len(ids); start += idGroup {
		if err := s.lockMemoriesForDelete(ctx, c, bankID, "id = ANY($2::uuid[])", uuidTexts(ids[start:min(start+idGroup, len(ids))])); err != nil {
			return err
		}
	}
	return nil
}
