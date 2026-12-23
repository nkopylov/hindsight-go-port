package kbstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

const (
	passageColumns = "idx, modality, text, page, start_ms, end_ms, media_key, view_of"

	// Each statement stays well inside the command timeout, however big the document.
	insertChunk = 256
	moveWindow  = 200
)

func passageDest(p *kb.Passage) []any {
	return []any{&p.Index, &p.Modality, &p.Text, &p.Page, &p.StartMS, &p.EndMS, &p.MediaKey, &p.ViewOf}
}

// held is each document's storage key, its row locked, in the document_id order of every batch
// write.
func (s *Store) held(ctx context.Context, c *tx.Conn, bankID string, ids []string) (map[string]*string, error) {
	rows, err := c.Query(ctx, "SELECT document_id, storage_key FROM "+s.table(ctx, "kb_documents")+
		" WHERE bank_id = $1 AND document_id = ANY($2::text[]) ORDER BY document_id FOR UPDATE", bankID, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]*string{}
	return out, eachKey(rows, out)
}

func holds(held map[string]*string, id string, key *string) bool {
	current, ok := held[id]
	return ok && (key == nil || current != nil && *current == *key)
}

type newPassages struct {
	documentID string
	passages   []kb.Passage
}

func float32s(v []float64) []float32 {
	if v == nil {
		return nil
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(x)
	}
	return out
}

type inserter struct {
	c     *tx.Conn
	batch pgx.Batch
}

func (i *inserter) queue(ctx context.Context, sql string, args ...any) error {
	i.batch.Queue(sql, args...)
	if i.batch.Len() < insertChunk {
		return nil
	}
	return i.flush(ctx)
}

func (i *inserter) flush(ctx context.Context) error {
	if i.batch.Len() == 0 {
		return nil
	}
	err := i.c.SendBatch(ctx, &i.batch)
	i.batch = pgx.Batch{}
	return err
}

// insertPassages writes the passages, then their extra vectors; searchVector also writes the
// keyword index, which a staged piece gets only when its version commits.
func insertPassages(ctx context.Context, c *tx.Conn, bankID string, items []newPassages, table, vectorsTable string, searchVector bool) error {
	column, value := "", ""
	if searchVector {
		column, value = ", search_vector", ", to_tsvector('simple', coalesce($5, ''))"
	}
	in := &inserter{c: c}
	sql := "INSERT INTO " + table + " (bank_id, document_id, idx, modality, text, page, start_ms, end_ms, media_key, embedding, view_of" + column +
		") VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::real[]::vector, $11" + value + ")"
	for _, i := range items {
		for _, p := range i.passages {
			if err := in.queue(ctx, sql, bankID, i.documentID, p.Index, string(p.Modality), p.Text, p.Page, p.StartMS, p.EndMS, p.MediaKey,
				float32s(p.Embedding), p.ViewOf); err != nil {
				return err
			}
		}
	}
	if err := in.flush(ctx); err != nil {
		return err
	}
	sql = "INSERT INTO " + vectorsTable + " (bank_id, document_id, idx, role, n, embedding) VALUES ($1, $2, $3, $4, $5, $6::real[]::vector)"
	for _, i := range items {
		for _, p := range i.passages {
			for _, v := range p.ExtraVectors {
				if err := in.queue(ctx, sql, bankID, i.documentID, p.Index, v.Role, v.N, float32s(v.Embedding)); err != nil {
					return err
				}
			}
		}
	}
	return in.flush(ctx)
}

// StagePassages writes pieces of the documents' next versions out of sight and returns the
// documents it skipped.
func (s *Store) StagePassages(ctx context.Context, bankID string, items []kb.PassageStage) ([]string, error) {
	skipped := []string{}
	if len(items) == 0 {
		return skipped, nil
	}
	staged := s.table(ctx, "kb_staged_passages")
	err := s.transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		ids := make([]string, len(items))
		for i, it := range items {
			ids[i] = it.DocumentID
		}
		held, err := s.held(ctx, c, bankID, ids)
		if err != nil {
			return err
		}
		var write []newPassages
		var restart []string
		for _, it := range items {
			if !holds(held, it.DocumentID, it.StorageKey) {
				skipped = append(skipped, it.DocumentID)
				continue
			}
			write = append(write, newPassages{it.DocumentID, it.Passages})
			if it.Staged == 0 {
				restart = append(restart, it.DocumentID)
			}
		}
		if len(restart) > 0 {
			if _, err := c.Exec(ctx, "DELETE FROM "+staged+" WHERE bank_id = $1 AND document_id = ANY($2::text[])", bankID, restart); err != nil {
				return err
			}
		}
		return insertPassages(ctx, c, bankID, write, staged, s.table(ctx, "kb_staged_passage_vectors"), false)
	})
	return skipped, err
}

// ReplacePassages swaps the documents' passages for the staged ones and the given ones and marks
// the documents ready.
func (s *Store) ReplacePassages(ctx context.Context, bankID string, items []kb.PassageReplacement) (kb.PassagesReplaced, error) {
	var out kb.PassagesReplaced
	if len(items) == 0 {
		return out, nil
	}
	table, stagedTable := s.table(ctx, "kb_passages"), s.table(ctx, "kb_staged_passages")
	err := s.transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		all := make([]string, len(items))
		for i, it := range items {
			all[i] = it.DocumentID
		}
		held, err := s.held(ctx, c, bankID, all)
		if err != nil {
			return err
		}
		var (
			ids, stagedIDs []string
			write          []newPassages
			stagedCounts   []int32
			maxStaged      int
		)
		newKeys := map[string]bool{}
		for _, it := range items {
			if !holds(held, it.DocumentID, it.StorageKey) {
				out.SkippedDocumentIDs = append(out.SkippedDocumentIDs, it.DocumentID)
				continue
			}
			ids = append(ids, it.DocumentID)
			write = append(write, newPassages{it.DocumentID, it.Passages})
			if it.Staged != 0 {
				stagedIDs = append(stagedIDs, it.DocumentID)
				stagedCounts = append(stagedCounts, int32(it.Staged))
				maxStaged = max(maxStaged, it.Staged)
			}
			for _, p := range it.Passages {
				if p.MediaKey != nil {
					newKeys[*p.MediaKey] = true
				}
			}
		}
		if len(ids) == 0 {
			return nil
		}
		rows, err := c.Query(ctx, "DELETE FROM "+table+" WHERE bank_id = $1 AND document_id = ANY($2::text[]) RETURNING media_key", bankID, ids)
		if err != nil {
			return err
		}
		old, err := pgx.CollectRows(rows, pgx.RowTo[*string])
		if err != nil {
			return err
		}
		moved := map[string]int{}
		for lo := 0; lo < maxStaged; lo += moveWindow {
			rows, err := c.Query(ctx, `
                INSERT INTO `+table+` (bank_id, document_id, idx, modality, text, page, start_ms, end_ms,
                    media_key, embedding, view_of, search_vector)
                SELECT s.bank_id, s.document_id, s.idx, s.modality, s.text, s.page, s.start_ms, s.end_ms,
                    s.media_key, s.embedding, s.view_of, to_tsvector('simple', coalesce(s.text, ''))
                FROM `+stagedTable+` s
                JOIN unnest($2::text[], $3::int[]) AS u(document_id, staged)
                  ON s.document_id = u.document_id AND s.idx < u.staged
                WHERE s.bank_id = $1 AND s.idx >= $4 AND s.idx < $5
                RETURNING document_id, media_key`, bankID, stagedIDs, stagedCounts, lo, lo+moveWindow)
			if err != nil {
				return err
			}
			var id string
			var key *string
			if _, err := pgx.ForEachRow(rows, []any{&id, &key}, func() error {
				moved[id]++
				if key != nil {
					newKeys[*key] = true
				}
				return nil
			}); err != nil {
				return err
			}
			if _, err := c.Exec(ctx, `
                INSERT INTO `+s.table(ctx, "kb_passage_vectors")+` (bank_id, document_id, idx, role, n, embedding)
                SELECT v.bank_id, v.document_id, v.idx, v.role, v.n, v.embedding
                FROM `+s.table(ctx, "kb_staged_passage_vectors")+` v
                JOIN unnest($2::text[], $3::int[]) AS u(document_id, staged)
                  ON v.document_id = u.document_id AND v.idx < u.staged
                WHERE v.bank_id = $1 AND v.idx >= $4 AND v.idx < $5`, bankID, stagedIDs, stagedCounts, lo, lo+moveWindow); err != nil {
				return err
			}
		}
		if _, err := c.Exec(ctx, "DELETE FROM "+stagedTable+" WHERE bank_id = $1 AND document_id = ANY($2::text[])", bankID, ids); err != nil {
			return err
		}
		if err := insertPassages(ctx, c, bankID, write, table, s.table(ctx, "kb_passage_vectors"), true); err != nil {
			return err
		}
		counts := make([]int32, len(write))
		for i, w := range write {
			counts[i] = int32(moved[w.documentID] + len(w.passages))
		}
		if _, err := c.Exec(ctx, "UPDATE "+s.table(ctx, "kb_documents")+" d SET status = 'ready', error = NULL, "+
			"passage_count = u.passage_count, updated_at = now() "+
			"FROM unnest($2::text[], $3::int[]) AS u(document_id, passage_count) "+
			"WHERE d.bank_id = $1 AND d.document_id = u.document_id", bankID, ids, counts); err != nil {
			return err
		}
		for _, key := range old {
			if key != nil && *key != "" && !newKeys[*key] {
				out.StaleMediaKeys = append(out.StaleMediaKeys, *key)
			}
		}
		return nil
	})
	return out, err
}

// ListPassages is every passage of each document, in order.
func (s *Store) ListPassages(ctx context.Context, bankID string, ids []string) (map[string][]kb.Passage, error) {
	out := make(map[string][]kb.Passage, len(ids))
	for _, id := range ids {
		out[id] = []kb.Passage{}
	}
	if len(ids) == 0 {
		return out, nil
	}
	return out, s.with(ctx, func(c *pool.Conn) error {
		rows, err := c.Query(ctx, "SELECT document_id, "+passageColumns+" FROM "+s.table(ctx, "kb_passages")+
			" WHERE bank_id = $1 AND document_id = ANY($2::text[]) ORDER BY document_id, idx", bankID, ids)
		if err != nil {
			return err
		}
		var id string
		var p kb.Passage
		_, err = pgx.ForEachRow(rows, append([]any{&id}, passageDest(&p)...), func() error {
			out[id] = append(out[id], p)
			return nil
		})
		return err
	})
}

func (s *Store) fetchRanges(ctx context.Context, c *tx.Conn, bankID string, ranges []kb.PassageRange, each func(kb.PassageRange, kb.Passage)) error {
	ids, first, last := make([]string, len(ranges)), make([]int32, len(ranges)), make([]int32, len(ranges))
	for i, r := range ranges {
		ids[i], first[i], last[i] = r.DocumentID, int32(r.First), int32(r.Last)
	}
	rows, err := c.Query(ctx, "SELECT r.document_id AS range_document_id, r.first, r.last, "+passageColumns+
		" FROM unnest($2::text[], $3::int[], $4::int[]) AS r(document_id, first, last)"+
		" JOIN "+s.table(ctx, "kb_passages")+" p ON p.bank_id = $1 AND p.document_id = r.document_id"+
		" AND p.idx BETWEEN r.first AND r.last ORDER BY p.idx", bankID, ids, first, last)
	if err != nil {
		return err
	}
	var r kb.PassageRange
	var p kb.Passage
	_, err = pgx.ForEachRow(rows, append([]any{&r.DocumentID, &r.First, &r.Last}, passageDest(&p)...), func() error {
		each(r, p)
		return nil
	})
	return err
}

// PassageRanges is the passages of each range, in order.
func (s *Store) PassageRanges(ctx context.Context, bankID string, ranges []kb.PassageRange) (map[kb.PassageRange][]kb.Passage, error) {
	out := make(map[kb.PassageRange][]kb.Passage, len(ranges))
	var distinct []kb.PassageRange
	for _, r := range ranges {
		if _, ok := out[r]; !ok {
			out[r] = []kb.Passage{}
			distinct = append(distinct, r)
		}
	}
	if len(distinct) == 0 {
		return out, nil
	}
	return out, s.with(ctx, func(c *pool.Conn) error {
		return s.fetchRanges(ctx, c.Conn, bankID, distinct, func(r kb.PassageRange, p kb.Passage) { out[r] = append(out[r], p) })
	})
}

// MediaKeys is the media key of every passage of the documents that has one.
func (s *Store) MediaKeys(ctx context.Context, bankID string, ids []string) (keys []string, err error) {
	if len(ids) == 0 {
		return []string{}, nil
	}
	err = s.with(ctx, func(c *pool.Conn) error {
		keys, err = queryStrings(ctx, c.Conn, "SELECT media_key FROM "+s.table(ctx, "kb_passages")+
			" WHERE bank_id = $1 AND document_id = ANY($2::text[]) AND media_key IS NOT NULL", bankID, ids)
		return err
	})
	return keys, err
}
