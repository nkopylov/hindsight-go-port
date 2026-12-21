package pg

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// CausalLinkTypes are the link types retain extracts and nothing can recompute.
var CausalLinkTypes = []string{"caused_by", "causes", "enables", "prevents"}

const archiveSelect = "id, text, fact_type, context, occurred_start, occurred_end, mentioned_at, " +
	"document_id, chunk_id, tags, metadata, proof_count, event_date, created_at, " +
	"consolidated_at, entity_ids"

// ArchivedMemory is an invalidated memory and the entities it posted when it was archived.
type ArchivedMemory struct {
	StoredMemory
	EntityIDs []string
}

func archivedFromRecord(r Record) ArchivedMemory {
	m := ArchivedMemory{StoredMemory: StoredMemory{
		UnitID:         uuidText(r.Get("id")),
		Text:           stringOrEmpty(r.Get("text")),
		FactType:       stringOrEmpty(r.Get("fact_type")),
		Context:        optString(r.Get("context")),
		DocumentID:     optString(r.Get("document_id")),
		ChunkID:        truthyString(r.Get("chunk_id")),
		Tags:           stringArray(r.Get("tags")),
		Metadata:       ParseJSON(r.Get("metadata")),
		ProofCount:     1,
		EventDate:      timePtr(r.Get("event_date")),
		OccurredStart:  timePtr(r.Get("occurred_start")),
		OccurredEnd:    timePtr(r.Get("occurred_end")),
		MentionedAt:    timePtr(r.Get("mentioned_at")),
		CreatedAt:      timePtr(r.Get("created_at")),
		ConsolidatedAt: timePtr(r.Get("consolidated_at")),
	}, EntityIDs: stringArray(r.Get("entity_ids"))}
	if n, ok := r.Get("proof_count").(int64); ok && n != 0 {
		m.ProofCount = n
	}
	return m
}

// GetArchivedMemory is the bank's invalidated memory, or nil.
func (s *Store) GetArchivedMemory(ctx context.Context, c *tx.Conn, bankID, unitID string) (*ArchivedMemory, error) {
	recs, err := s.query(ctx, c, Statement{SQL: "SELECT " + archiveSelect + " FROM " + s.Table(ctx, "invalidated_memory_units") +
		" WHERE id = $1 AND bank_id = $2", Args: []any{unitID, bankID}})
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	m := archivedFromRecord(recs[0])
	return &m, nil
}

// archiveColumns are the live table's columns, in table order, without the two the archive leaves
// out because the server's configuration decides their type.
func (s *Store) archiveColumns(ctx context.Context, c *tx.Conn) (string, error) {
	rows, err := c.Query(ctx, "SELECT a.attname FROM pg_attribute a "+
		"WHERE a.attrelid = '"+s.Table(ctx, "memory_units")+"'::regclass "+
		"AND a.attnum > 0 AND NOT a.attisdropped ORDER BY a.attnum")
	if err != nil {
		return "", err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	var cols []string
	for _, n := range names {
		if n != "embedding" && n != "search_vector" {
			cols = append(cols, `"`+n+`"`)
		}
	}
	return strings.Join(cols, ", "), nil
}

// CausalLink is one causal edge, parked on the archive row while an endpoint is invalidated.
type CausalLink struct {
	From, To, Type string
	Weight         float64
}

// snapshotCausalLinks maps each of unitIDs to the causal edges its archive row keeps: its live
// ones and those parked on archived peers. An edge between two of unitIDs is on both lists.
func (s *Store) snapshotCausalLinks(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string][]CausalLink, error) {
	rows, err := c.Query(ctx, `
        SELECT from_unit_id, to_unit_id, link_type, weight
        FROM `+s.Table(ctx, "memory_links")+`
        WHERE (from_unit_id = ANY($1::uuid[]) OR to_unit_id = ANY($4::uuid[]))
          AND bank_id = $2
          AND link_type = ANY($3::text[])
        UNION
        SELECT d.from_unit_id, d.to_unit_id, d.link_type, d.weight
        FROM `+s.Table(ctx, "invalidated_memory_units")+` a
        CROSS JOIN LATERAL jsonb_to_recordset(a.causal_links)
            AS d(from_unit_id uuid, to_unit_id uuid, link_type text, weight float8)
        WHERE a.bank_id = $2
          AND a.causal_links <> '[]'::jsonb
          AND (d.from_unit_id = ANY($5::uuid[]) OR d.to_unit_id = ANY($6::uuid[]))
          -- Same guard as CausalLinkDescriptor.from_json_dict: the column is
          -- schemaless JSON, and a malformed entry would otherwise be copied
          -- forward as a NULL-endpoint descriptor.
          AND d.from_unit_id IS NOT NULL
          AND d.to_unit_id IS NOT NULL
          AND d.link_type = ANY($7::text[])
        `, unitIDs, bankID, CausalLinkTypes, unitIDs, unitIDs, unitIDs, CausalLinkTypes)
	if err != nil {
		return nil, err
	}
	links, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CausalLink, error) {
		var from, to uuid.UUID
		var l CausalLink
		var w *float64
		err := r.Scan(&from, &to, &l.Type, &w)
		l.From, l.To, l.Weight = from.String(), to.String(), 1
		if w != nil {
			l.Weight = *w
		}
		return l, err
	})
	if err != nil {
		return nil, err
	}
	byUnit := make(map[string][]CausalLink, len(unitIDs))
	for _, u := range unitIDs {
		byUnit[u] = nil
	}
	for _, l := range links {
		for _, end := range []string{l.From, l.To} {
			if _, ok := byUnit[end]; ok {
				byUnit[end] = append(byUnit[end], l)
			}
			if l.From == l.To {
				break
			}
		}
	}
	return byUnit, nil
}

// InvalidateMemory moves a live memory to the archive; false when there is no such memory.
func (s *Store) InvalidateMemory(ctx context.Context, c *tx.Conn, bankID, unitID string, reason *string) (bool, error) {
	moved, err := s.InvalidateMemories(ctx, c, bankID, []string{unitID}, reason)
	return len(moved) > 0, err
}

// InvalidateMemories moves the live unitIDs to the archive with their entity postings and causal
// edges as snapshots, then deletes their links and rows; it returns the sorted ids it moved. The
// rows are locked in id order before any link, and every archive row is written before a link goes.
func (s *Store) InvalidateMemories(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string, reason *string) ([]string, error) {
	mu := s.Table(ctx, "memory_units")
	cols, err := s.archiveColumns(ctx, c)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, u := range unitIDs {
		id, err := uuid.Parse(u)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := s.LockMemoryIDsForDelete(ctx, c, bankID, ids); err != nil {
		return nil, err
	}
	rows, err := c.Query(ctx, "SELECT id FROM "+mu+" WHERE id = ANY($1::uuid[]) AND bank_id = $2", uuidTexts(ids), bankID)
	if err != nil {
		return nil, err
	}
	live, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return nil, err
	}
	moved := uuidTexts(live)
	slices.Sort(moved)
	if len(moved) == 0 {
		return []string{}, nil
	}
	entityIDs := make(map[string][]string, len(moved))
	rows, err = c.Query(ctx, "SELECT unit_id, entity_id FROM "+s.Table(ctx, "unit_entities")+" WHERE unit_id = ANY($1::uuid[])", moved)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u, e uuid.UUID
		if err := rows.Scan(&u, &e); err != nil {
			rows.Close()
			return nil, err
		}
		entityIDs[u.String()] = append(entityIDs[u.String()], e.String())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	causal, err := s.snapshotCausalLinks(ctx, c, bankID, moved)
	if err != nil {
		return nil, err
	}
	insert := "INSERT INTO " + s.Table(ctx, "invalidated_memory_units") + " (" + cols + ", invalidation_reason, invalidated_at, entity_ids, causal_links) " +
		"SELECT " + cols + ", $2, now(), $3::uuid[], $5::jsonb FROM " + mu + " WHERE id = $1 AND bank_id = $4"
	for _, u := range moved {
		descriptors := make([]any, len(causal[u]))
		for i, l := range causal[u] {
			d := pyjson.NewOrderedMap()
			d.Set("from_unit_id", l.From)
			d.Set("to_unit_id", l.To)
			d.Set("link_type", l.Type)
			d.Set("weight", l.Weight)
			descriptors[i] = d
		}
		causalText, err := pyjson.Dumps(descriptors, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		ents := entityIDs[u]
		if ents == nil {
			ents = []string{}
		}
		if _, err := c.Exec(ctx, insert, u, reason, ents, bankID, causalText); err != nil {
			return nil, err
		}
	}
	movedIDs := make([]uuid.UUID, len(moved))
	for i, u := range moved {
		movedIDs[i] = uuid.MustParse(u)
	}
	if err := s.DeleteUnitLinks(ctx, c, bankID, movedIDs, nil); err != nil {
		return nil, err
	}
	_, err = c.Exec(ctx, "DELETE FROM "+mu+" WHERE id = ANY($1::uuid[]) AND bank_id = $2", moved, bankID)
	return moved, err
}

// SetInvalidationReason rewrites the reason of an archived memory.
func (s *Store) SetInvalidationReason(ctx context.Context, c *tx.Conn, bankID, unitID, reason string) error {
	_, err := c.Exec(ctx, "UPDATE "+s.Table(ctx, "invalidated_memory_units")+" SET invalidation_reason = $3, updated_at = now() "+
		"WHERE id = $1 AND bank_id = $2", unitID, bankID, reason)
	return err
}

// CausalInserter writes causal edges in the link writers' lock order, dropping those with a
// missing endpoint.
type CausalInserter func(ctx context.Context, c *tx.Conn, links []CausalLink) error

// RestoreMemory moves an archived memory back to the live table, unconsolidated and without its
// embedding, posts its surviving entities, writes its causal edges through insert and queues it for
// relinking; nil when it is not archived.
func (s *Store) RestoreMemory(ctx context.Context, c *tx.Conn, bankID, unitID string, search TextSearch, insert CausalInserter) (*ArchivedMemory, error) {
	mu, arch := s.Table(ctx, "memory_units"), s.Table(ctx, "invalidated_memory_units")
	cols, err := s.archiveColumns(ctx, c)
	if err != nil {
		return nil, err
	}
	m, err := s.GetArchivedMemory(ctx, c, bankID, unitID)
	if err != nil || m == nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, "INSERT INTO "+mu+" ("+cols+") SELECT "+cols+" FROM "+arch+" WHERE id = $1 AND bank_id = $2", unitID, bankID); err != nil {
		return nil, err
	}
	if sv := SearchVectorExpr(search.Extension, search.NativeLanguage, true, "text", "context", "text_signals"); sv != "" {
		if _, err := c.Exec(ctx, "UPDATE "+mu+" SET search_vector = "+sv+" WHERE id = $1 AND bank_id = $2", unitID, bankID); err != nil {
			return nil, err
		}
	}
	if _, err := c.Exec(ctx, "UPDATE "+mu+" SET consolidated_at = NULL, consolidation_failed_at = NULL, "+
		"consolidation_outage_failures = NULL, consolidation_outage_at = NULL, updated_at = now() "+
		"WHERE id = $1 AND bank_id = $2", unitID, bankID); err != nil {
		return nil, err
	}
	if err := s.restoreEntityPostings(ctx, c, bankID, unitID, m.EntityIDs); err != nil {
		return nil, err
	}
	var causal *string
	if err := c.QueryRow(ctx, "SELECT causal_links FROM "+arch+" WHERE id = $1 AND bank_id = $2", unitID, bankID).Scan(&causal); err != nil {
		return nil, err
	}
	if causal != nil {
		links, err := parseCausalLinks(*causal)
		if err != nil {
			return nil, err
		}
		if len(links) > 0 {
			if err := insert(ctx, c, links); err != nil {
				return nil, err
			}
		}
	}
	id, err := uuid.Parse(unitID)
	if err != nil {
		return nil, err
	}
	if err := s.EnqueueGraphMaintenanceAtCommit(ctx, c, bankID, []uuid.UUID{id}); err != nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, "DELETE FROM "+arch+" WHERE id = $1 AND bank_id = $2", unitID, bankID); err != nil {
		return nil, err
	}
	return m, nil
}

// parseCausalLinks reads an archive row's causal_links; entries that are not a usable causal edge
// are skipped.
func parseCausalLinks(text string) ([]CausalLink, error) {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil, err
	}
	list, _ := v.([]any)
	var out []CausalLink
	for _, raw := range list {
		d, ok := raw.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		str := func(k string) string { x, _ := d.Get(k); t, _ := x.(string); return t }
		l := CausalLink{From: str("from_unit_id"), To: str("to_unit_id"), Type: str("link_type"), Weight: 1}
		if l.From == "" || l.To == "" || !slices.Contains(CausalLinkTypes, l.Type) {
			continue
		}
		switch w, _ := d.Get("weight"); x := w.(type) {
		case float64:
			if x != 0 {
				l.Weight = x
			}
		case int64:
			if x != 0 {
				l.Weight = float64(x)
			}
		}
		out = append(out, l)
	}
	return out, nil
}

// restoreEntityPostings posts the unit to those of entityIDs that still exist, locking them in id
// order, and credits one mention to each posting it wrote.
func (s *Store) restoreEntityPostings(ctx context.Context, c *tx.Conn, bankID, unitID string, entityIDs []string) error {
	if len(entityIDs) == 0 {
		return nil
	}
	ents := s.Table(ctx, "entities")
	rows, err := c.Query(ctx, `
            SELECT id
            FROM `+ents+`
            WHERE bank_id = $1
              AND id = ANY($2::uuid[])
            ORDER BY id
            FOR UPDATE
            `, bankID, entityIDs)
	if err != nil {
		return err
	}
	survivors, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(survivors) == 0 {
		return err
	}
	rows, err = c.Query(ctx, `
            INSERT INTO `+s.Table(ctx, "unit_entities")+` (unit_id, entity_id)
            SELECT $1, v FROM unnest($2::uuid[]) AS t(v)
            ON CONFLICT DO NOTHING
            RETURNING entity_id
            `, unitID, uuidTexts(survivors))
	if err != nil {
		return err
	}
	posted, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil || len(posted) == 0 {
		return err
	}
	_, err = c.Exec(ctx, "UPDATE "+ents+" SET mention_count = mention_count + 1 WHERE bank_id = $1 AND id = ANY($2::uuid[])",
		bankID, uuidTexts(posted))
	return err
}

// SetMemoryEmbedding writes a memory's embedding, given as a pgvector literal.
func (s *Store) SetMemoryEmbedding(ctx context.Context, c *tx.Conn, bankID, unitID, embedding string) error {
	_, err := c.Exec(ctx, "UPDATE "+s.Table(ctx, "memory_units")+" SET embedding = $3::vector, updated_at = now() "+
		"WHERE id = $1 AND bank_id = $2", unitID, bankID, embedding)
	return err
}

// ClearUnitEntities deletes a memory's entity postings.
func (s *Store) ClearUnitEntities(ctx context.Context, c *tx.Conn, unitID string) error {
	_, err := c.Exec(ctx, "DELETE FROM "+s.Table(ctx, "unit_entities")+" WHERE unit_id = $1", unitID)
	return err
}

// MemoryEdit is the full set of values an edit leaves on a memory.
type MemoryEdit struct {
	Text                                               string
	Context                                            *string
	FactType                                           string
	OccurredStart, OccurredEnd, EventDate, MentionedAt *time.Time
	// Embedding is the pgvector literal of the edited text.
	Embedding string
}

// ApplyEdit writes the edit, marks the memory unconsolidated and edited, and deletes its derived
// (not causal) links.
func (s *Store) ApplyEdit(ctx context.Context, c *tx.Conn, bankID string, unitID uuid.UUID, e MemoryEdit, search TextSearch) error {
	sv := SearchVectorExpr(search.Extension, search.NativeLanguage, true, "$3", "$4", "text_signals")
	if sv != "" {
		sv = ", search_vector = " + sv
	}
	if _, err := c.Exec(ctx, `
        UPDATE `+s.Table(ctx, "memory_units")+`
        SET text = $3, context = $4, fact_type = $5, occurred_start = $6, occurred_end = $7,
            event_date = $8, mentioned_at = $9, consolidated_at = NULL, consolidation_failed_at = NULL,
            consolidation_outage_failures = NULL, consolidation_outage_at = NULL,
            edited_at = now(), updated_at = now()`+sv+`, embedding = $10::vector
        WHERE id = $1 AND bank_id = $2
        `, unitID.String(), bankID, e.Text, e.Context, e.FactType, e.OccurredStart, e.OccurredEnd, e.EventDate, e.MentionedAt, e.Embedding); err != nil {
		return err
	}
	return s.DeleteUnitLinks(ctx, c, bankID, []uuid.UUID{unitID}, CausalLinkTypes)
}

// EntityNamesByID are the canonical names of the bank's entities among ids, by entity id.
func (s *Store) EntityNamesByID(ctx context.Context, c *tx.Conn, bankID string, ids []string) ([]string, error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	rows, err := c.Query(ctx, "SELECT canonical_name FROM "+s.Table(ctx, "entities")+" WHERE id = ANY($1::uuid[]) AND bank_id = $2 ORDER BY id", ids, bankID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
