package pipeline

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// OutboxFunc writes a retain's outbox row on the transaction that commits it.
type OutboxFunc func(ctx context.Context, c *tx.Conn) error

// Phase1 is the entity resolution of a batch and, on the delta path, its semantic ANN links
// (from a placeholder to a stored unit), keyed by placeholder unit ids ("0", "1", ...: the fact
// positions).
type Phase1 struct {
	Resolved     []entities.Resolved
	EntityToUnit []entities.UnitRef
	UnitEntities map[string][]string
	SemanticANN  []links.Link
}

// batch is one consumer batch: its chunk contents, the facts that survived extraction (with their
// stored form) and the chunks, all renumbered into the batch.
type batch struct {
	contents  []Content
	extracted []extract.ExtractedFact
	processed []store.ProcessedFact
	chunks    []extract.ChunkMetadata
}

// processedFact is the stored form of an extracted fact with its embedding.
func processedFact(f extract.ExtractedFact, emb []float32) store.ProcessedFact {
	refs := make([]store.EntityRef, len(f.Entities))
	for i, n := range f.Entities {
		refs[i] = store.EntityRef{Name: n}
	}
	return store.ProcessedFact{
		FactText: f.FactText, FactType: f.FactType, Embedding: emb,
		OccurredStart: f.OccurredStart, OccurredEnd: f.OccurredEnd, MentionedAt: f.MentionedAt,
		Context: f.Context, Metadata: f.Metadata, Entities: refs, CausalRelations: f.CausalRelations,
		AttachmentIDs: append([]string{}, f.AttachmentIDs...), ContentIndex: f.ContentIndex, Tags: f.Tags,
		ObservationScopes: f.ObservationScopes,
	}
}

// userEntities are a content's caller-supplied entities: each {"text", "type"} pair.
func userEntities(v any) []entities.Entity {
	l, _ := v.([]any)
	out := make([]entities.Entity, 0, len(l))
	for _, e := range l {
		m, _ := e.(*pyjson.OrderedMap)
		if m == nil {
			continue
		}
		text, _ := get(m, "text").(string)
		typ := entities.DefaultType
		if t, ok := m.Get("type"); ok {
			typ, _ = t.(string)
		}
		out = append(out, entities.Entity{Text: text, Type: typ})
	}
	return out
}

// FactEntities is each fact's entity list for resolution: its extracted names (resolved), then the
// caller entities of its content not already named, carrying the content's resolve flag; a caller
// entity matching an extracted name case-insensitively only AND-s the flag into it.
func FactEntities(facts []store.ProcessedFact, contents []Content) [][]entities.Entity {
	out := make([][]entities.Entity, len(facts))
	for i, f := range facts {
		list := make([]entities.Entity, 0, len(f.Entities))
		for _, e := range f.Entities {
			list = append(list, entities.Entity{Text: e.Name, Type: entities.DefaultType, Resolve: true})
		}
		var supplied []entities.Entity
		resolve := true
		if f.ContentIndex >= 0 && f.ContentIndex < len(contents) {
			if c := contents[f.ContentIndex]; pyval.Truthy(c.Entities) {
				supplied, resolve = userEntities(c.Entities), c.ResolveEntities
			}
		}
		byText := map[string]int{}
		for k, e := range list {
			byText[pyfmt.Lower(e.Text)] = k
		}
		for _, u := range supplied {
			key := pyfmt.Lower(u.Text)
			if k, ok := byText[key]; ok {
				list[k].Resolve = list[k].Resolve && resolve
				continue
			}
			byText[key] = len(list)
			list = append(list, entities.Entity{Text: u.Text, Type: u.Type, Resolve: resolve})
		}
		out[i] = list
	}
	return out
}

func factDate(f store.ProcessedFact) *pyiso.Zoned {
	if f.OccurredStart != nil {
		return f.OccurredStart
	}
	return f.MentionedAt
}

func placeholders(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = strconv.Itoa(i)
	}
	return out
}

// phase1 resolves the batch's entities outside the write transaction, each read on a connection
// of its own.
func (p *Pipeline) phase1(ctx context.Context, bankID string, b *batch, set *Settings, stats *entities.Stats) (*Phase1, error) {
	stage.Set(ctx, "retain.phase1.resolve")
	if len(b.processed) == 0 {
		return &Phase1{UnitEntities: map[string][]string{}}, nil
	}
	dates := make([]*pyiso.Zoned, len(b.processed))
	for i, f := range b.processed {
		dates[i] = factDate(f)
	}
	res, err := p.Entities.ResolveEntitiesOnly(ctx, nil, bankID, placeholders(len(b.processed)), dates,
		FactEntities(b.processed, b.contents), set.EntityLabels, stats)
	if err != nil {
		return nil, err
	}
	return &Phase1{Resolved: res.Resolved, EntityToUnit: res.EntityToUnit, UnitEntities: res.UnitToEntityIDs}, nil
}

// DropCommittedChunks removes the chunks in dropped and their facts from the batch, renumbering the
// kept facts in the phase-1 result and in their causal relations; the mentions queued for the
// dropped facts are un-queued from stats.
func DropCommittedChunks(dropped map[int]bool, chunks *[]extract.ChunkMetadata, ext *[]extract.ExtractedFact,
	proc *[]store.ProcessedFact, ph *Phase1, stats *entities.Stats) *Phase1 {
	var keep []int
	retained := make([]int, len(*ext))
	for i, f := range *ext {
		retained[i] = -1
		if !dropped[f.ChunkIndex] {
			retained[i] = len(keep)
			keep = append(keep, i)
		}
	}
	newPos := map[string]string{}
	for n, o := range keep {
		newPos[strconv.Itoa(o)] = strconv.Itoa(n)
	}
	out := &Phase1{Resolved: []entities.Resolved{}, EntityToUnit: []entities.UnitRef{}, UnitEntities: map[string][]string{}}
	var forget []string
	for i, ref := range ph.EntityToUnit {
		np, ok := newPos[ref.UnitID]
		if !ok {
			forget = append(forget, ph.Resolved[i].EntityID)
			continue
		}
		ref.UnitID = np
		out.Resolved = append(out.Resolved, ph.Resolved[i])
		out.EntityToUnit = append(out.EntityToUnit, ref)
	}
	stats.ForgetMentions(forget)
	for k, v := range ph.UnitEntities {
		if np, ok := newPos[k]; ok {
			out.UnitEntities[np] = v
		}
	}
	for _, l := range ph.SemanticANN {
		if np, ok := newPos[l.From]; ok {
			l.From = np
			out.SemanticANN = append(out.SemanticANN, l)
		}
	}

	perFact := make([][]extract.CausalRelation, len(*ext))
	for i, f := range *ext {
		perFact[i] = f.CausalRelations
	}
	relations := embed.RemapCausalRelations(perFact, retained)
	var kc []extract.ChunkMetadata
	for _, c := range *chunks {
		if !dropped[c.ChunkIndex] {
			kc = append(kc, c)
		}
	}
	ke := make([]extract.ExtractedFact, len(keep))
	kp := make([]store.ProcessedFact, len(keep))
	for n, o := range keep {
		ke[n], kp[n] = (*ext)[o], (*proc)[o]
		ke[n].CausalRelations, kp[n].CausalRelations = relations[n], relations[n]
	}
	*chunks, *ext, *proc = kc, ke, kp
	return out
}

// MapResultsToContents groups the unit ids by their fact's content, a content index out of range
// clamped into it.
func MapResultsToContents(nContents int, facts []store.ProcessedFact, unitIDs []string) [][]string {
	out := make([][]string, nContents)
	for i := range out {
		out[i] = []string{}
	}
	for i, f := range facts {
		idx := f.ContentIndex
		if idx < 0 || idx >= nContents {
			if nContents == 0 {
				continue
			}
			idx = min(max(idx, 0), nContents-1)
		}
		out[idx] = append(out[idx], unitIDs[i])
	}
	return out
}

// insertFactsAndLinks is the write half of a batch on its transaction: the facts, then (when any
// were stored) the re-asserted entities, the unit postings, and in one insert the temporal, the
// semantic (when semantic is set) and the causal links; the outbox, when given, last.
func (p *Pipeline) insertFactsAndLinks(ctx context.Context, c *tx.Conn, bankID string, b *batch, ph *Phase1,
	stats *entities.Stats, outbox OutboxFunc, semantic bool, threshold float64) ([][]string, error) {
	stage.Set(ctx, "retain.phase2.insert_facts")
	unitIDs, err := p.Store.InsertFactsBatch(ctx, c, bankID, b.processed, nil)
	if err != nil {
		return nil, err
	}
	if len(unitIDs) > 0 {
		actual := map[string]string{}
		for i, id := range unitIDs {
			actual[strconv.Itoa(i)] = id
		}
		pairs := make([]entities.UnitEntity, len(ph.EntityToUnit))
		for i, ref := range ph.EntityToUnit {
			u := ref.UnitID
			if a, ok := actual[u]; ok {
				u = a
			}
			pairs[i] = entities.UnitEntity{UnitID: u, EntityID: ph.Resolved[i].EntityID, EventDate: ref.FactDate}
		}
		if err := p.Entities.ReassertEntitiesBatch(ctx, c, bankID, ph.Resolved); err != nil {
			return nil, err
		}
		if err := p.Entities.LinkUnitsToEntitiesBatch(ctx, c, pairs, stats); err != nil {
			return nil, err
		}
		ann := make([]links.Link, len(ph.SemanticANN))
		for i, l := range ph.SemanticANN {
			if a, ok := actual[l.From]; ok {
				l.From = a
			}
			ann[i] = l
		}
		embs := make([][]float32, len(b.processed))
		rels := make([][]links.CausalRelation, len(b.processed))
		for i, f := range b.processed {
			embs[i], rels[i] = f.Embedding, f.CausalRelations
		}
		if err := links.CreateRetainLinks(ctx, p.Store.PG, c, bankID, unitIDs, embs, semantic, threshold, ann, rels); err != nil {
			return nil, err
		}
	}
	out := MapResultsToContents(len(b.contents), b.processed, unitIDs)
	if outbox != nil {
		if err := outbox(ctx, c); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// writeWithRetry runs one batch's database phase in a write slot. A deadlock victim rolled back only the write, so
// that is what runs again, with the facts already extracted.
func (p *Pipeline) writeWithRetry(ctx context.Context, write func(context.Context) error) error {
	if p.WriteSlots != nil {
		select {
		case p.WriteSlots <- struct{}{}:
			defer func() { <-p.WriteSlots }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return pool.RetryIf(ctx, pool.DefaultMaxRetries, pool.IsDeadlock, write)
}

// writeBatch is one consumer batch: entity resolution, then the write transaction (document lock,
// document tracking on the first write, ownership check on later ones, chunks already stored by a
// concurrent retain dropped, chunks, facts and links), then the entity stats.
func (p *Pipeline) writeBatch(ctx context.Context, s *stream, b *batch, isLast bool) error {
	hadFacts := len(b.extracted) > 0
	for _, c := range b.chunks {
		if c.FactCount > 0 {
			hadFacts = true
		}
	}
	if !hadFacts {
		if s.docTrackingDone {
			return nil
		}
		if err := p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			existing, err := p.Store.PG.LockDocumentForWrite(ctx, c, s.bankID, s.docID)
			if err != nil {
				return err
			}
			if err := s.assertAppendBaseUnchanged(existing); err != nil {
				return err
			}
			return p.trackDocument(ctx, c, s)
		}); err != nil {
			return err
		}
		s.docTrackingDone = true
		return nil
	}

	stats := &entities.Stats{}
	ph, err := p.phase1(ctx, s.bankID, b, s.set, stats)
	if err != nil {
		return err
	}
	var ids [][]string
	committed, tracked := false, false
	err = p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		existing, err := p.Store.PG.LockDocumentForWrite(ctx, c, s.bankID, s.docID)
		if err != nil {
			return err
		}
		cleared := false
		if !s.docTrackingDone {
			if err := s.assertAppendBaseUnchanged(existing); err != nil {
				return err
			}
			if err := p.trackDocument(ctx, c, s); err != nil {
				return err
			}
			cleared = !s.isRecovery
			tracked = true
		} else if existing != nil && *existing != s.contentHash {
			if s.appendBaseHash != nil {
				return &ConcurrentAppendConflictError{Msg: "Document " + s.docID +
					" was taken over by a concurrent retain while this append was storing its batches"}
			}
			s.aborted = true
			return nil
		}
		if len(b.chunks) > 0 && !cleared {
			idx := make([]int, len(b.chunks))
			for i, cm := range b.chunks {
				idx[i] = cm.ChunkIndex
			}
			stored, err := p.Store.PG.LoadExistingChunks(ctx, c, s.bankID, s.docID, idx)
			if err != nil {
				return err
			}
			byIndex := map[int]*string{}
			for _, ch := range stored {
				byIndex[ch.ChunkIndex] = ch.ContentHash
			}
			dropped := map[int]bool{}
			for _, cm := range b.chunks {
				if h := byIndex[cm.ChunkIndex]; h != nil && *h == chunking.ComputeChunkHash(cm.ChunkText) {
					dropped[cm.ChunkIndex] = true
				}
			}
			if len(dropped) > 0 {
				ph = DropCommittedChunks(dropped, &b.chunks, &b.extracted, &b.processed, ph, stats)
			}
		}
		chunkIDs := map[int]string{}
		if len(b.chunks) > 0 {
			if chunkIDs, err = p.Store.StoreChunksBatch(ctx, c, s.bankID, s.docID, b.chunks, s.set.StoreDocumentText); err != nil {
				return err
			}
		}
		for i := range b.processed {
			doc := s.docID
			b.processed[i].DocumentID = &doc
			if len(b.chunks) > 0 {
				if id, ok := chunkIDs[b.extracted[i].ChunkIndex]; ok && id != "" {
					b.processed[i].ChunkID = &id
				}
			}
		}
		var outbox OutboxFunc
		if isLast {
			outbox = s.outbox
		}
		if ids, err = p.insertFactsAndLinks(ctx, c, s.bankID, b, ph, stats, outbox, false, 0); err != nil {
			return err
		}
		committed = true
		return nil
	})
	if err != nil {
		return err
	}
	if tracked {
		s.docTrackingDone = true
	}
	if !committed {
		return nil
	}
	if isLast && s.outbox != nil {
		s.outboxFired = true
	}
	if err := p.Entities.FlushPendingStats(ctx, nil, stats); err != nil {
		slog.WarnContext(ctx, "Entity stats flush (consumer batch "+strconv.Itoa(s.batchesWritten)+") failed", "error", err)
	}
	for _, l := range ids {
		s.unitIDs = append(s.unitIDs, l...)
	}
	return nil
}

// trackDocument writes the document row on the batch's transaction: the recovery upsert (the
// stored chunks and facts stay), else the full replace of the document.
func (p *Pipeline) trackDocument(ctx context.Context, c *tx.Conn, s *stream) error {
	d := store.DocumentTracking{BankID: s.bankID, DocumentID: s.docID, Content: s.combined, IsFirstBatch: s.isFirstBatch,
		RetainParams: s.retainParams, DocumentTags: s.mergedTags, StoreDocumentText: s.set.StoreDocumentText,
		Filenames: s.filenames, Changes: s.changes}
	var err error
	if s.isRecovery {
		err = p.Store.UpsertDocumentMetadata(ctx, c, d)
	} else {
		err = p.Store.HandleDocumentTracking(ctx, c, d)
	}
	if err != nil {
		return err
	}
	return store.PersistAppendApplied(ctx, c, p.Store.OperationsTable(ctx), s.appendOps, s.docID)
}
