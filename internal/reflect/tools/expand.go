package tools

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/present"
	pgstore "github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// SourceWithheld is said of a memory whose chunk or document is outside the reader's tag scope.
const SourceWithheld = "The source of this memory is outside the current tag scope."

type expandMemory struct {
	id                                      uuid.UUID
	text                                    string
	chunkID, documentID                     *string
	factType                                string
	context                                 *string
	tags                                    []string
	occurredStart, occurredEnd, mentionedAt *time.Time
}

type expandChunk struct {
	chunkID    string
	text       string
	index      int64
	documentID *string
}

type expandDocument struct {
	id           string
	originalText *string
	retainParams *string
}

func errorResult(msg string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	out.Set("error", msg)
	return out
}

// Expand is expand: each memory with its chunk, and with depth "document" its document. A memory
// outside the reader's filter reads as not found; the source of a visible memory is returned only
// when its document passes the filter too.
func (t *Tools) Expand(ctx context.Context, c *tx.Conn, bankID string, memoryIDs []string, depth string,
	tagList []string, match tags.Match, groups []tags.Group) (*pyjson.OrderedMap, error) {
	if len(memoryIDs) == 0 {
		return errorResult("memory_ids is required and must not be empty"), nil
	}
	uuidByID := map[string]uuid.UUID{}
	errs := map[string]string{}
	var errOrder []string
	var valid []string
	for _, mid := range memoryIDs {
		u, ok := operations.ParseUUID(mid)
		if !ok {
			if _, seen := errs[mid]; !seen {
				errOrder = append(errOrder, mid)
			}
			errs[mid] = "Invalid memory_id format: " + mid
			continue
		}
		if _, seen := uuidByID[mid]; !seen {
			valid = append(valid, u.String())
		}
		uuidByID[mid] = u
	}
	if len(uuidByID) == 0 {
		details := pyjson.NewOrderedMap()
		for _, mid := range errOrder {
			details.Set(mid, errs[mid])
		}
		out := errorResult("No valid memory IDs provided")
		out.Set("details", details)
		return out, nil
	}

	memories, err := t.expandMemories(ctx, c, bankID, valid)
	if err != nil {
		return nil, err
	}
	scoped := tags.FilterActive(tagList, match, groups)
	if scoped {
		visible, err := idsPassing(memories, tagList, match, groups)
		if err != nil {
			return nil, err
		}
		memories = slices.DeleteFunc(memories, func(m expandMemory) bool { return !visible[m.id] })
	}
	var docIDs []string
	for _, m := range memories {
		if m.documentID != nil && *m.documentID != "" {
			docIDs = append(docIDs, *m.documentID)
		}
	}
	visibleDocs, err := t.visibleDocumentIDs(ctx, c, bankID, docIDs, tagList, match, groups)
	if err != nil {
		return nil, err
	}
	withheld := map[uuid.UUID]bool{}
	for i, m := range memories {
		hasDoc := m.documentID != nil && *m.documentID != ""
		if (hasDoc && !visibleDocs[*m.documentID]) || (scoped && m.chunkID != nil && *m.chunkID != "" && !hasDoc) {
			withheld[m.id] = true
			memories[i].chunkID, memories[i].documentID = nil, nil
		}
	}
	memoryMap := map[uuid.UUID]expandMemory{}
	for _, m := range memories {
		memoryMap[m.id] = m
	}

	var chunkIDs []string
	for _, m := range memories {
		if m.chunkID != nil && *m.chunkID != "" {
			chunkIDs = append(chunkIDs, *m.chunkID)
		}
	}
	chunkMap := map[string]expandChunk{}
	docSet := map[string]bool{}
	if len(chunkIDs) > 0 {
		if chunkMap, err = t.expandChunks(ctx, c, chunkIDs); err != nil {
			return nil, err
		}
		if depth == "document" {
			for _, ch := range chunkMap {
				if ch.documentID != nil && *ch.documentID != "" {
					docSet[*ch.documentID] = true
				}
			}
		}
	}
	if depth == "document" {
		for _, m := range memories {
			if (m.chunkID == nil || *m.chunkID == "") && m.documentID != nil && *m.documentID != "" {
				docSet[*m.documentID] = true
			}
		}
	}
	docMap := map[string]expandDocument{}
	if len(docSet) > 0 {
		allDocIDs := make([]string, 0, len(docSet))
		for id := range docSet {
			allDocIDs = append(allDocIDs, id)
		}
		slices.Sort(allDocIDs)
		if docMap, err = t.expandDocuments(ctx, c, bankID, allDocIDs); err != nil {
			return nil, err
		}
	}

	results := make([]any, 0, len(memoryIDs))
	for _, mid := range memoryIDs {
		if msg, bad := errs[mid]; bad {
			item := pyjson.NewOrderedMap()
			item.Set("memory_id", mid)
			item.Set("error", msg)
			results = append(results, item)
			continue
		}
		m, ok := memoryMap[uuidByID[mid]]
		if !ok {
			item := pyjson.NewOrderedMap()
			item.Set("memory_id", mid)
			item.Set("error", "Memory not found: "+mid)
			results = append(results, item)
			continue
		}
		mentionedAt := isoOpt(m.mentionedAt)
		mem := pyjson.NewOrderedMap()
		mem.Set("id", m.id.String())
		mem.Set("text", m.text)
		mem.Set("type", m.factType)
		if m.context != nil {
			mem.Set("context", present.TruncateContextForPrompt(*m.context))
		} else {
			mem.Set("context", nil)
		}
		mem.Set("occurred_start", isoOpt(m.occurredStart))
		mem.Set("occurred_end", isoOpt(m.occurredEnd))
		mem.Set("mentioned_at", mentionedAt)
		item := pyjson.NewOrderedMap()
		item.Set("memory_id", mid)
		item.Set("memory", present.PruneNulls(mem))
		if withheld[m.id] {
			item.Set("source_withheld", SourceWithheld)
		}
		hasChunk := m.chunkID != nil && *m.chunkID != ""
		if ch, ok := chunkMap[strDeref(m.chunkID)]; hasChunk && ok {
			cm := pyjson.NewOrderedMap()
			cm.Set("id", ch.chunkID)
			cm.Set("text", ch.text)
			cm.Set("index", ch.index)
			cm.Set("document_id", strOpt(ch.documentID))
			cm.Set("mentioned_at", mentionedAt)
			item.Set("chunk", present.PruneNulls(cm))
			if depth == "document" && ch.documentID != nil {
				if doc, ok := docMap[*ch.documentID]; ok {
					item.Set("document", documentItem(doc))
				}
			}
		} else if m.documentID != nil && *m.documentID != "" && depth == "document" {
			if doc, ok := docMap[*m.documentID]; ok {
				item.Set("document", documentItem(doc))
			}
		}
		results = append(results, item)
	}
	out := pyjson.NewOrderedMap()
	out.Set("results", results)
	out.Set("count", len(results))
	return out, nil
}

func strDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func documentItem(d expandDocument) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	out.Set("id", d.id)
	out.Set("full_text", strOpt(d.originalText))
	out.Set("metadata", documentMetadata(d.retainParams))
	out.Set("retain_params", strOpt(d.retainParams))
	return out
}

// documentMetadata is the metadata object a document's retain_params carry, or None.
func documentMetadata(retainParams *string) any {
	if retainParams == nil {
		return nil
	}
	v, err := pyjson.LoadsString(*retainParams)
	if err != nil {
		return nil
	}
	params, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	md, _ := params.Get("metadata")
	if m, ok := md.(*pyjson.OrderedMap); ok {
		return m
	}
	return nil
}

func idsPassing(rows []expandMemory, tagList []string, match tags.Match, groups []tags.Group) (map[uuid.UUID]bool, error) {
	tagsOf := func(m expandMemory) []string { return m.tags }
	kept, err := tags.FilterByTags(rows, tagsOf, tagList, match)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	for _, m := range tags.FilterByGroups(kept, tagsOf, groups) {
		out[m.id] = true
	}
	return out, nil
}

// visibleDocumentIDs is the subset of ids the reader's filter allows: all of them without an active
// filter, otherwise those whose document exists in the bank and whose tags pass.
func (t *Tools) visibleDocumentIDs(ctx context.Context, c *tx.Conn, bankID string, ids []string, tagList []string,
	match tags.Match, groups []tags.Group) (map[string]bool, error) {
	out := map[string]bool{}
	if !tags.FilterActive(tagList, match, groups) {
		for _, id := range ids {
			out[id] = true
		}
		return out, nil
	}
	if len(ids) == 0 {
		return out, nil
	}
	docTags, err := t.Store.RecallDocumentsTags(ctx, c, bankID, ids, pgstore.RecallFilter{Tags: tagList, TagsMatch: match, TagGroups: groups})
	if err != nil {
		return nil, err
	}
	type doc struct {
		id   string
		tags []string
	}
	keys := make([]string, 0, len(docTags))
	for id := range docTags {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	rows := make([]doc, 0, len(keys))
	for _, id := range keys {
		rows = append(rows, doc{id, docTags[id]})
	}
	tagsOf := func(d doc) []string { return d.tags }
	kept, err := tags.FilterByTags(rows, tagsOf, tagList, match)
	if err != nil {
		return nil, err
	}
	for _, d := range tags.FilterByGroups(kept, tagsOf, groups) {
		out[d.id] = true
	}
	return out, nil
}

func (t *Tools) expandMemories(ctx context.Context, c *tx.Conn, bankID string, ids []string) ([]expandMemory, error) {
	rows, err := c.Query(ctx, `
            SELECT id, text, chunk_id, document_id, fact_type, context, tags, occurred_start, occurred_end, mentioned_at
            FROM `+t.Names.StoreTable(ctx, "memory_units")+`
            WHERE id = ANY($1) AND bank_id = $2
            `, ids, bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []expandMemory
	for rows.Next() {
		var m expandMemory
		if err := rows.Scan(&m.id, &m.text, &m.chunkID, &m.documentID, &m.factType, &m.context, &m.tags,
			&m.occurredStart, &m.occurredEnd, &m.mentionedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (t *Tools) expandChunks(ctx context.Context, c *tx.Conn, chunkIDs []string) (map[string]expandChunk, error) {
	rows, err := c.Query(ctx, `
            SELECT chunk_id, chunk_text, chunk_index, document_id
            FROM `+t.Names.StoreTable(ctx, "chunks")+`
            WHERE chunk_id = ANY($1)
            `, chunkIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]expandChunk{}
	for rows.Next() {
		var ch expandChunk
		if err := rows.Scan(&ch.chunkID, &ch.text, &ch.index, &ch.documentID); err != nil {
			return nil, err
		}
		out[ch.chunkID] = ch
	}
	return out, rows.Err()
}

func (t *Tools) expandDocuments(ctx context.Context, c *tx.Conn, bankID string, ids []string) (map[string]expandDocument, error) {
	rows, err := c.Query(ctx, `
            SELECT id, original_text, retain_params
            FROM `+t.Names.StoreTable(ctx, "documents")+`
            WHERE id = ANY($1) AND bank_id = $2
            `, ids, bankID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]expandDocument{}
	for rows.Next() {
		var d expandDocument
		if err := rows.Scan(&d.id, &d.originalText, &d.retainParams); err != nil {
			return nil, err
		}
		out[d.id] = d
	}
	return out, rows.Err()
}
