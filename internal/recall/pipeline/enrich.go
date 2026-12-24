package pipeline

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/budget"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// Enrichment is the store reads that enrich a recall's results.
type Enrichment interface {
	RecallObservationSourceIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string][]string, error)
	RecallObservationChunkIDs(ctx context.Context, c *tx.Conn, observationIDs []string) ([]budget.ObservationChunks, error)
	RecallChunks(ctx context.Context, c *tx.Conn, chunkIDs []string) (map[string]pg.RecallChunk, error)
	RecallDocumentsTags(ctx context.Context, c *tx.Conn, bankID string, documentIDs []string, f pg.RecallFilter) (map[string][]string, error)
	RecallObservationSources(ctx context.Context, c *tx.Conn, observationIDs []string) ([]budget.ObservationSources, error)
	RecallSourceFacts(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]*recall.RetrievalResult, error)
	RecallEntityMap(ctx context.Context, c *tx.Conn, unitIDs []string) (map[string][]pg.RecallEntity, error)
	UnitEmbeddings(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]pg.Record, error)
}

// EntityState is one entry of the response's entities map.
type EntityState struct {
	EntityID      string
	CanonicalName string
}

func withConn(ctx context.Context, p *pool.Pool, fn func(c *tx.Conn) error) error {
	c, err := p.AcquireWithRetry(ctx, 0)
	if err != nil {
		return err
	}
	defer c.Release()
	return fn(c.Conn)
}

// embeddings are the stored embeddings of ids; nil, when there are none or the read fails, makes dedup compare every pair.
func (s *Service) embeddings(ctx context.Context, bankID string, ids []string) map[string][]float32 {
	var rows []pg.Record
	err := withConn(ctx, s.d.Pool, func(c *tx.Conn) (err error) {
		rows, err = s.d.Enrich.UnitEmbeddings(ctx, c, bankID, ids)
		return err
	})
	out := make(map[string][]float32, len(rows))
	for _, r := range rows {
		id, _ := r.Get("id").(string)
		if text, ok := r.Get("embedding").(string); ok && err == nil {
			out[id], err = parseVector(text)
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "recall dedup: embeddings unavailable, asking every pair", "error", err)
		}
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseVector reads the text of a pgvector value, "[1,-2.5,3e-05]".
func parseVector(text string) ([]float32, error) {
	if len(text) > 1 && text[0] == '[' && text[len(text)-1] == ']' {
		list := text[1 : len(text)-1]
		v := make([]float32, 0, strings.Count(list, ",")+1)
		for x := range strings.SplitSeq(list, ",") {
			f, err := strconv.ParseFloat(x, 32)
			if err != nil {
				break
			}
			v = append(v, float32(f))
		}
		if len(v) == cap(v) {
			return v, nil
		}
	}
	var v []float32
	err := json.Unmarshal([]byte(text), &v)
	return v, err
}

func isRawType(ft string) bool { return ft == "world" || ft == "experience" }

// preferObservations drops the raw facts that an observation within the first window results was
// consolidated from; the sources read for those observations stay on their results.
func (s *Service) preferObservations(ctx context.Context, st settings, scored []*recall.ScoredResult) ([]*recall.ScoredResult, error) {
	var observations []*recall.ScoredResult
	for _, sr := range scored[:min(len(scored), st.thinkingBudget*2)] {
		if sr.Retrieval().FactType == "observation" {
			observations = append(observations, sr)
		}
	}
	if len(observations) == 0 {
		return scored, nil
	}
	dedupStart := clock.MonoNow()
	carried := true
	ids := make([]string, len(observations))
	for i, sr := range observations {
		ids[i] = sr.ID()
		if sr.Retrieval().SourceMemoryIDs == nil {
			carried = false
		}
	}
	if !carried {
		var byID map[string][]string
		if err := withConn(ctx, s.d.Pool, func(c *tx.Conn) error {
			var err error
			byID, err = s.d.Enrich.RecallObservationSourceIDs(ctx, c, st.req.BankID, ids)
			return err
		}); err != nil {
			return nil, err
		}
		for _, sr := range observations {
			if src, ok := byID[sr.ID()]; ok {
				sr.Retrieval().SourceMemoryIDs = src
			}
		}
	}
	st.tracer.AddPhase("prefer_observations_dedup", clock.Since(dedupStart), "observations_considered", len(observations))
	superseded := map[string]bool{}
	for _, sr := range observations {
		for _, id := range sr.Retrieval().SourceMemoryIDs {
			superseded[id] = true
		}
	}
	if len(superseded) == 0 {
		return scored, nil
	}
	kept := make([]*recall.ScoredResult, 0, len(scored))
	for _, sr := range scored {
		if !isRawType(sr.Retrieval().FactType) || !superseded[sr.ID()] {
			kept = append(kept, sr)
		}
	}
	return kept, nil
}

// chunks fills the chunk budget from the top results in rank order, an observation's source
// chunks standing in its place; with a tag filter only chunks of visible documents count. It
// returns the chunks and the tokens they hold.
func (s *Service) chunks(ctx context.Context, st settings, top []*recall.ScoredResult) ([]budget.Chunk, int, error) {
	plan := budget.PlanChunks(top)
	var byObs []budget.ObservationChunks
	if len(plan.ObservationIDs) > 0 {
		if err := withConn(ctx, s.d.ReadPool, func(c *tx.Conn) error {
			var err error
			byObs, err = s.d.Enrich.RecallObservationChunkIDs(ctx, c, plan.ObservationIDs)
			return err
		}); err != nil {
			return nil, 0, err
		}
	}
	ids := plan.ChunkIDs(byObs)
	if len(ids) == 0 {
		return nil, 0, nil
	}
	var lookup map[string]pg.RecallChunk
	if err := withConn(ctx, s.d.ReadPool, func(c *tx.Conn) error {
		var err error
		lookup, err = s.d.Enrich.RecallChunks(ctx, c, ids)
		return err
	}); err != nil {
		return nil, 0, err
	}
	req := st.req
	if len(lookup) > 0 && tags.FilterActive(req.Tags, req.TagsMatch, req.TagGroups) {
		visible, err := s.visibleDocuments(ctx, req, ids, lookup)
		if err != nil {
			return nil, 0, err
		}
		for id, row := range lookup {
			if row.DocumentID == nil || !visible[*row.DocumentID] {
				delete(lookup, id)
			}
		}
	}
	rows := make(map[string]budget.ChunkRow, len(lookup))
	for id, row := range lookup {
		rows[id] = row.ChunkRow
	}
	out, tokens := budget.SelectChunksWithinBudget(ids, rows, req.MaxChunkTokens, s.d.Encoding.Count,
		func(text string, n int) string { return s.d.Encoding.Truncate(text, n).Text })
	return out, tokens, nil
}

type taggedID struct {
	id   string
	tags []string
}

// visibleDocuments is the documents of the looked-up chunks that the request's tag filter
// allows; a document without a row is not visible.
func (s *Service) visibleDocuments(ctx context.Context, req Request, order []string, lookup map[string]pg.RecallChunk) (map[string]bool, error) {
	var docIDs []string
	for _, id := range order {
		if row, ok := lookup[id]; ok && row.DocumentID != nil {
			docIDs = append(docIDs, *row.DocumentID)
		}
	}
	var docTags map[string][]string
	if err := withConn(ctx, s.d.Pool, func(c *tx.Conn) error {
		var err error
		docTags, err = s.d.Enrich.RecallDocumentsTags(ctx, c, req.BankID, docIDs,
			pg.RecallFilter{Tags: req.Tags, TagsMatch: req.TagsMatch, TagGroups: req.TagGroups})
		return err
	}); err != nil {
		return nil, err
	}
	rows := make([]taggedID, 0, len(docTags))
	for id, t := range docTags {
		rows = append(rows, taggedID{id, t})
	}
	tagsOf := func(r taggedID) []string { return r.tags }
	rows, err := tags.FilterByTags(rows, tagsOf, req.Tags, req.TagsMatch)
	if err != nil {
		return nil, err
	}
	visible := map[string]bool{}
	for _, r := range tags.FilterByGroups(rows, tagsOf, req.TagGroups) {
		visible[r.id] = true
	}
	return visible, nil
}

// sourceFacts resolves the source facts of the observations among the returned results, in
// observation-rank order, and fills the source-facts budget.
func (s *Service) sourceFacts(ctx context.Context, st settings, top []*recall.ScoredResult, out *Result) error {
	var observations []*recall.ScoredResult
	for _, sr := range top {
		if sr.Retrieval().FactType == "observation" {
			observations = append(observations, sr)
		}
	}
	out.SourceFactIDs = map[string][]string{}
	if len(observations) == 0 {
		return nil
	}
	return withConn(ctx, s.d.ReadPool, func(c *tx.Conn) error {
		var byObs []budget.ObservationSources
		carried := true
		ids := make([]string, len(observations))
		for i, sr := range observations {
			ids[i] = sr.ID()
			if sr.Retrieval().SourceMemoryIDs == nil {
				carried = false
			}
		}
		if carried {
			for _, sr := range observations {
				byObs = append(byObs, budget.ObservationSources{ObservationID: sr.ID(), SourceIDs: sr.Retrieval().SourceMemoryIDs})
			}
		} else {
			var err error
			if byObs, err = s.d.Enrich.RecallObservationSources(ctx, c, ids); err != nil {
				return err
			}
		}
		seen := map[string]bool{}
		var order []string
		for i, o := range byObs {
			sids := append([]string{}, o.SourceIDs...)
			byObs[i].SourceIDs = sids
			out.SourceFactIDs[o.ObservationID] = sids
			for _, sid := range sids {
				if !seen[sid] {
					seen[sid] = true
					order = append(order, sid)
				}
			}
		}
		if len(order) == 0 {
			return nil
		}
		rows, err := s.d.Enrich.RecallSourceFacts(ctx, c, st.req.BankID, order)
		if err != nil {
			return err
		}
		order = orderSources(byObs, rows)
		text := make(map[string]string, len(rows))
		for id, r := range rows {
			text[id] = r.Text
		}
		sel := budget.SelectSourceFactsWithinBudget(order, byObs, text, st.req.MaxSourceFactsTokens,
			st.req.MaxSourceFactsTokensPerObservation, s.d.Encoding.Count)
		out.SourceFactsTruncated = sel.Truncated
		out.SourceFacts = make([]SourceFact, 0, len(sel.IDs))
		for _, id := range sel.IDs {
			r := *rows[id]
			if err := checkMetadata(&r); err != nil {
				return err
			}
			r.ID = id
			if len(r.Tags) == 0 {
				r.Tags = nil
			}
			if r.ChunkID != nil && *r.ChunkID == "" {
				r.ChunkID = nil
			}
			out.SourceFacts = append(out.SourceFacts, SourceFact{RetrievalResult: &r})
		}
		return nil
	})
}

// entities reads each returned fact's entities and builds the entities map: one entry per
// entity in rank order, keyed by canonical name (a later entity with the same name replaces the
// value in place).
func (s *Service) entities(ctx context.Context, top []*recall.ScoredResult, out *Result) (map[string][]pg.RecallEntity, error) {
	ids := make([]string, len(top))
	for i, sr := range top {
		ids[i] = sr.ID()
	}
	var byUnit map[string][]pg.RecallEntity
	if err := withConn(ctx, s.d.ReadPool, func(c *tx.Conn) error {
		var err error
		byUnit, err = s.d.Enrich.RecallEntityMap(ctx, c, ids)
		return err
	}); err != nil {
		return nil, err
	}
	if len(byUnit) == 0 {
		return byUnit, nil
	}
	seen := map[string]bool{}
	at := map[string]int{}
	out.Entities = []EntityState{}
	for _, sr := range top {
		for _, e := range byUnit[sr.ID()] {
			if seen[e.EntityID] {
				continue
			}
			seen[e.EntityID] = true
			es := EntityState{EntityID: e.EntityID, CanonicalName: e.CanonicalName}
			if i, ok := at[e.CanonicalName]; ok {
				out.Entities[i] = es
				continue
			}
			at[e.CanonicalName] = len(out.Entities)
			out.Entities = append(out.Entities, es)
		}
	}
	return byUnit, nil
}

// orderSources puts each observation's sources in tie-key order of their rows (ids without a row
// last, in their order) and returns the first-seen union in observation order.
func orderSources(byObs []budget.ObservationSources, rows map[string]*recall.RetrievalResult) []string {
	var order []string
	seen := map[string]bool{}
	for _, o := range byObs {
		slices.SortStableFunc(o.SourceIDs, func(a, b string) int {
			ra, rb := rows[a], rows[b]
			switch {
			case ra == nil && rb == nil:
				return 0
			case ra == nil:
				return 1
			case rb == nil:
				return -1
			}
			return recall.CompareTieKey(ra, rb)
		})
		for _, id := range o.SourceIDs {
			if !seen[id] {
				seen[id] = true
				order = append(order, id)
			}
		}
	}
	return order
}
