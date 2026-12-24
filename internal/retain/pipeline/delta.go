package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// deltaANNTopK is how many stored neighbours a delta fact's semantic ANN probe keeps.
const deltaANNTopK = 50

// ChunkDiff classifies chunk positions of a new body against the stored chunks.
type ChunkDiff struct {
	Unchanged, Changed, New, Removed []int
}

// ClassifyChunkDiff compares the new chunk hashes (by position, in position order) with the
// stored chunks: same position and hash is unchanged, same position another hash changed, a new
// position new, a stored position the body no longer reaches removed.
func ClassifyChunkDiff(stored []pg.ExistingChunk, newHashes []string) ChunkDiff {
	d := ChunkDiff{Unchanged: []int{}, Changed: []int{}, New: []int{}, Removed: []int{}}
	byIndex := map[int]pg.ExistingChunk{}
	for _, c := range stored {
		byIndex[c.ChunkIndex] = c
	}
	for i, h := range newHashes {
		c, ok := byIndex[i]
		switch {
		case ok && c.ContentHash != nil && *c.ContentHash == h:
			d.Unchanged = append(d.Unchanged, i)
		case ok:
			d.Changed = append(d.Changed, i)
		default:
			d.New = append(d.New, i)
		}
	}
	seen := map[int]bool{}
	for _, c := range stored {
		if c.ChunkIndex >= len(newHashes) && !seen[c.ChunkIndex] {
			seen[c.ChunkIndex] = true
			d.Removed = append(d.Removed, c.ChunkIndex)
		}
	}
	return d
}

// DeltaBatches splits the chunks to process into the batches a delta commits one by one: one
// batch when they fit (or batchSize <= 0), so a delta that only removes chunks still has one.
func DeltaBatches(indices []int, batchSize int) [][]int {
	if batchSize <= 0 || len(indices) <= batchSize {
		return [][]int{indices}
	}
	var out [][]int
	for i := 0; i < len(indices); i += batchSize {
		out = append(out, indices[i:min(i+batchSize, len(indices))])
	}
	return out
}

// ChunksMovedSincePlan are the chunk indices, sorted, whose stored hash is neither the planned
// one nor the one being written; an absent chunk counts as nil on every side.
func ChunksMovedSincePlan(stored, planned map[int]*string, written map[int]string) []int {
	keys := map[int]bool{}
	for k := range stored {
		keys[k] = true
	}
	for k := range planned {
		keys[k] = true
	}
	var out []int
	for k := range keys {
		s := stored[k]
		w, hasW := written[k]
		if eqHash(s, planned[k]) || (hasW && s != nil && *s == w) || (!hasW && s == nil) {
			continue
		}
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func eqHash(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// BuildDeltaContents turns the chunks to process (in index order, empty chunks skipped) into
// contents carrying the first content's context, date, metadata, entities, tags and scopes, the
// neighbouring chunks and the chunk's place in the document, and maps each delta content's
// position to its document chunk index. earlier is the stored body an append on a scan bank adds to.
func BuildDeltaContents(contents []Content, chunks []string, toProcess []int, dates map[int]*pyiso.Zoned, earlier string) ([]Content, map[int]int) {
	out := []Content{}
	m := map[int]int{}
	if len(toProcess) == 0 || len(contents) == 0 {
		return out, m
	}
	t := contents[0]
	idx := slices.Clone(toProcess)
	slices.Sort(idx)
	for _, i := range idx {
		if i < 0 || i >= len(chunks) || chunks[i] == "" {
			continue
		}
		m[len(out)] = i
		date := t.EventDate
		if z, ok := dates[i]; ok {
			date = z
		}
		c := Content{Content: chunks[i], Context: t.Context, EventDate: date, EventDateDefaulted: t.EventDateDefaulted, Metadata: t.Metadata,
			Entities: t.Entities, ResolveEntities: t.ResolveEntities, Tags: t.Tags, ObservationScopes: t.ObservationScopes,
			EarlierText: earlier}
		if i > 0 {
			c.ContextBefore = chunks[i-1]
		}
		if i+1 < len(chunks) {
			c.ContextAfter = chunks[i+1]
		}
		index, count := i, len(chunks)
		c.DocumentChunkIndex, c.DocumentChunkCount = &index, &count
		out = append(out, c)
	}
	return out, m
}

// delta is the state of one delta retain of one document.
type delta struct {
	req       Request
	prep      *Prep
	changes   *history.ObservationChanges
	hashAt    *string
	tagsAt    []string
	existing  map[int]pg.ExistingChunk
	chunks    []string
	newHashes []string
	dates     map[int]*pyiso.Zoned
	diff      ChunkDiff
}

func (d *delta) emptyResult() *Result {
	ids := make([][]string, len(d.prep.Contents))
	for i := range ids {
		ids[i] = []string{}
	}
	zero := 0
	return &Result{MemoryIDs: ids, ProcessedContentTokens: &zero}
}

func (d *delta) combinedContent() string {
	if d.req.FullDocumentBody != nil {
		return *d.req.FullDocumentBody
	}
	s := ""
	for i, it := range d.prep.Items {
		if i > 0 {
			s += "\n"
		}
		s += contentOf(it)
	}
	return s
}

// tryDelta is the delta retain: it rewrites only the chunks of the stored document that changed,
// or only the document's labels. A nil result sends the call on to the streaming write.
func (p *Pipeline) tryDelta(ctx context.Context, req Request, prep *Prep, changes *history.ObservationChanges) (*Result, error) {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	state, err := p.Store.PG.LoadDocumentChunks(ctx, c.Conn, req.BankID, prep.DocumentID, req.FullDocumentBody != nil)
	c.Release()
	if err != nil {
		return nil, err
	}
	if prep.AppendBaseHash != nil {
		expected := *prep.AppendBaseHash
		if expected == AppendBaseAbsent {
			expected = "__pending__"
		}
		if state.ContentHash != nil && *state.ContentHash != expected {
			return nil, &ConcurrentAppendConflictError{Msg: "Document " + prep.DocumentID +
				" was updated by a concurrent retain between this append's read and its delta plan"}
		}
	}
	if len(state.Chunks) == 0 {
		return nil, nil
	}
	for _, ch := range state.Chunks {
		if ch.ContentHash == nil {
			slog.InfoContext(ctx, "Delta retain skipped for "+prep.DocumentID+": existing chunks lack content_hash (pre-migration)")
			return nil, nil
		}
	}

	d := &delta{req: req, prep: prep, changes: changes, hashAt: state.ContentHash, tagsAt: state.Tags,
		existing: map[int]pg.ExistingChunk{}}
	for _, ch := range state.Chunks {
		d.existing[ch.ChunkIndex] = ch
	}
	x := req.Settings.Extractor
	var frozen *frozenAppend
	if prep.AppendSplit != nil {
		if frozen, err = p.frozenAppendChunks(ctx, req.BankID, prep.DocumentID, state.Chunks, prep.AppendSplit, x); err != nil {
			return nil, err
		}
	}
	if frozen != nil {
		d.chunks, d.newHashes = frozen.texts, frozen.hashes
	} else {
		texts := []string{}
		if prep.DeltaFullBody != nil {
			texts = append(texts, *prep.DeltaFullBody)
		} else {
			for _, ct := range prep.Contents {
				texts = append(texts, ct.Content)
			}
		}
		d.chunks = chunkForDelta(x, texts...)
		for _, ch := range d.chunks {
			d.newHashes = append(d.newHashes, chunking.ComputeChunkHash(ch))
		}
	}
	if c0 := prep.Contents; frozen != nil && len(c0) > 0 && c0[0].EventDateDefaulted && c0[0].EventDate != nil {
		first, err := p.firstRetainedDate(ctx, req.BankID, state.Chunks[len(state.Chunks)-1].ChunkID)
		if err != nil {
			return nil, err
		}
		if first != nil {
			tz, _ := c0[0].EventDate.TZ()
			z := NowIn(*first, tz)
			d.dates = map[int]*pyiso.Zoned{}
			for _, i := range frozen.oldTexts {
				d.dates[i] = &z
			}
		}
	}
	d.diff = ClassifyChunkDiff(state.Chunks, d.newHashes)

	if len(d.diff.Unchanged) == 0 && frozen == nil {
		if IsStrictAppendOfStoredDocument(state.OriginalText, prep.DeltaFullBody) {
			return p.deltaMetadataOnly(ctx, d, d.hashAt, d.tagsAt)
		}
		slog.InfoContext(ctx, "Delta retain: no unchanged chunks for "+prep.DocumentID+", falling back to full retain")
		return nil, nil
	}
	toProcess := append(slices.Clone(d.diff.Changed), d.diff.New...)
	if len(toProcess) > 0 && req.DocumentBodyHash != nil && d.hashAt != nil && *d.hashAt == *req.DocumentBodyHash {
		return nil, nil
	}
	if len(toProcess) == 0 && len(d.diff.Removed) == 0 {
		return p.deltaMetadataOnly(ctx, d, d.hashAt, d.tagsAt)
	}
	earlier := ""
	if prep.AppendSplit != nil && readsWhole(x, prep.AppendSplit.StoredBody) {
		earlier = prep.AppendSplit.StoredBody
	}
	deltaContents, chunkMap := BuildDeltaContents(prep.Contents, d.chunks, toProcess, d.dates, earlier)
	if len(deltaContents) == 0 && len(d.diff.Removed) == 0 {
		return p.deltaMetadataOnly(ctx, d, d.hashAt, d.tagsAt)
	}

	if c, err = p.Store.Acquire(ctx); err != nil {
		return nil, err
	}
	recheck, err := p.Store.PG.CurrentDocumentHash(ctx, c.Conn, req.BankID, prep.DocumentID)
	c.Release()
	if err != nil {
		return nil, err
	}
	if recheck != nil && d.hashAt != nil && *recheck != *d.hashAt {
		if c, err = p.Store.Acquire(ctx); err != nil {
			return nil, err
		}
		current, err := p.Store.PG.LoadExistingChunks(ctx, c.Conn, req.BankID, prep.DocumentID, nil)
		c.Release()
		if err != nil {
			return nil, err
		}
		if len(current) == 0 || slices.ContainsFunc(current, func(ch pg.ExistingChunk) bool { return ch.ContentHash == nil }) {
			return nil, nil
		}
		r := ClassifyChunkDiff(current, d.newHashes)
		if len(r.Changed) == 0 && len(r.New) == 0 && len(r.Removed) == 0 {
			return p.deltaMetadataOnly(ctx, d, recheck, nil)
		}
		return nil, nil
	}

	groups := DeltaBatches(toProcess, req.Settings.ChunkBatchSize)
	allIDs := [][]string{}
	var usage llm.TokenUsage
	processed := 0
	for g, group := range groups {
		isFinal := g == len(groups)-1
		if len(groups) > 1 {
			deltaContents, chunkMap = BuildDeltaContents(prep.Contents, d.chunks, group, d.dates, earlier)
		}
		meta := pyjson.NewOrderedMap()
		meta.Set("document_id", prep.DocumentID)
		ecs := make([]extract.Content, len(deltaContents))
		for i, ct := range deltaContents {
			ecs[i] = ct.Extract()
		}
		ext, err := embed.ExtractAndEmbed(llm.WithCallMetadata(ctx, meta), x, p.Embedder, ecs, req.FactTypeOverride, p.review(req, prep.DocumentID))
		if err != nil {
			return nil, err
		}
		usage = usage.Add(ext.Usage)
		b := &batch{contents: deltaContents, chunks: ext.Chunks}
		for j, f := range ext.Facts {
			b.extracted = append(b.extracted, f)
			b.processed = append(b.processed, processedFact(f, ext.Embeddings[j]))
		}
		var ids [][]string
		var ok bool
		err = p.writeWithRetry(ctx, func(ctx context.Context) (err error) {
			ids, ok, err = p.deltaWrite(ctx, d, b, chunkMap, group, isFinal)
			return err
		})
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		for _, ct := range deltaContents {
			processed += p.Tokens.Count(ct.Content) + p.Tokens.Count(ct.Context)
		}
		allIDs = append(allIDs, ids...)
	}
	total := 0
	for _, l := range allIDs {
		total += len(l)
	}
	p.recordDocument(ctx, req.BankID, prep.DocumentID, total)
	return &Result{MemoryIDs: allIDs, Usage: usage, ProcessedContentTokens: &processed}, nil
}

// deltaWrite writes one delta batch: phase 1 (entities and the semantic ANN against the bank),
// then the transaction that checks the document has not moved, drops chunks a concurrent retain
// already stored, moves the document on the final batch, deletes the replaced chunks, relabels
// the survivors (final batch), stores the new chunks, facts and links, and the outbox (final batch). ok is
// false when the document moved since the plan.
func (p *Pipeline) deltaWrite(ctx context.Context, d *delta, b *batch, chunkMap map[int]int, group []int, isFinal bool) ([][]string, bool, error) {
	req, prep := d.req, d.prep
	set := req.Settings
	stats := &entities.Stats{}
	ph, err := p.phase1(ctx, req.BankID, b, set, stats)
	if err != nil {
		return nil, false, err
	}
	if len(b.processed) > 0 {
		if ph.SemanticANN, err = p.deltaANN(ctx, req.BankID, b, set.SemanticThreshold); err != nil {
			return nil, false, err
		}
	}

	var ids [][]string
	ok := false
	err = p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		current, err := p.Store.PG.LockDocumentHash(ctx, c, req.BankID, prep.DocumentID)
		if err != nil {
			return err
		}
		if current != nil && d.hashAt != nil && *current != *d.hashAt {
			slog.InfoContext(ctx, "[delta] Document "+prep.DocumentID+" was modified by concurrent request "+
				"since chunks were loaded — aborting delta, falling back to full retain")
			return nil
		}
		storedRows, err := p.Store.PG.LoadExistingChunks(ctx, c, req.BankID, prep.DocumentID, nil)
		if err != nil {
			return err
		}
		stored := map[int]*string{}
		for _, ch := range storedRows {
			stored[ch.ChunkIndex] = ch.ContentHash
		}
		planned := map[int]*string{}
		for i, ch := range d.existing {
			planned[i] = ch.ContentHash
		}
		written := map[int]string{}
		for i, h := range d.newHashes {
			written[i] = h
		}
		if moved := ChunksMovedSincePlan(stored, planned, written); len(moved) > 0 {
			slog.InfoContext(ctx, fmt.Sprintf("[delta] Document %s: %d chunks were changed by a concurrent retain since "+
				"they were loaded — falling back to full retain", prep.DocumentID, len(moved)))
			return nil
		}

		docIndex := func(i int) int {
			if o, found := chunkMap[i]; found {
				return o
			}
			return i
		}
		already := map[int]bool{}
		for _, cm := range b.chunks {
			if h := stored[docIndex(cm.ChunkIndex)]; h != nil && *h == chunking.ComputeChunkHash(cm.ChunkText) {
				already[cm.ChunkIndex] = true
			}
		}
		kept := map[int]bool{}
		if len(already) > 0 {
			ph = DropCommittedChunks(already, &b.chunks, &b.extracted, &b.processed, ph, stats)
			for i := range already {
				kept[docIndex(i)] = true
			}
		}

		retainParams, mergedTags := BuildRetainParams(prep.Items, req.DocumentTags)
		if isFinal {
			if err := p.Store.UpsertDocumentMetadata(ctx, c, store.DocumentTracking{BankID: req.BankID,
				DocumentID: prep.DocumentID, Content: d.combinedContent(), RetainParams: retainParams,
				DocumentTags: mergedTags, StoreDocumentText: set.StoreDocumentText,
				Filenames: attachmentFilenames(prep.Contents)}); err != nil {
				return err
			}
			if err := store.PersistAppendApplied(ctx, c, p.Store.OperationsTable(ctx), prep.AppendOperationIDs, prep.DocumentID); err != nil {
				return err
			}
		}

		var toDelete []int
		for _, i := range d.diff.Changed {
			if slices.Contains(group, i) {
				toDelete = append(toDelete, i)
			}
		}
		if isFinal {
			toDelete = append(toDelete, d.diff.Removed...)
		}
		var chunkIDs []string
		for _, i := range toDelete {
			if ch, found := d.existing[i]; found && !kept[i] {
				chunkIDs = append(chunkIDs, ch.ChunkID)
			}
		}
		if _, err := p.Store.DeleteChunksByIDs(ctx, c, chunkIDs, req.BankID, d.changes); err != nil {
			return err
		}

		if isFinal {
			if _, err := p.relabel(ctx, c, d, retainParams, mergedTags, d.tagsAt); err != nil {
				return err
			}
		}

		chunkIDByIndex := map[int]string{}
		if len(b.chunks) > 0 {
			remapped := make([]extract.ChunkMetadata, len(b.chunks))
			for i, cm := range b.chunks {
				cm.ChunkIndex = docIndex(cm.ChunkIndex)
				remapped[i] = cm
			}
			if chunkIDByIndex, err = p.Store.StoreChunksBatch(ctx, c, req.BankID, prep.DocumentID, remapped, set.StoreDocumentText); err != nil {
				return err
			}
		}
		for i := range b.processed {
			doc := prep.DocumentID
			b.processed[i].DocumentID = &doc
			b.processed[i].ChunkID = nil
			if id, found := chunkIDByIndex[docIndex(b.extracted[i].ChunkIndex)]; found && id != "" {
				b.processed[i].ChunkID = &id
			}
		}
		var outbox OutboxFunc
		if isFinal {
			outbox = req.Outbox
		}
		if ids, err = p.insertFactsAndLinks(ctx, c, req.BankID, b, ph, stats, outbox, true, set.SemanticThreshold); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if err != nil || !ok {
		return nil, false, err
	}
	if err := p.Entities.FlushPendingStats(ctx, nil, stats); err != nil {
		slog.WarnContext(ctx, "Entity stats flush failed — retrieval unaffected", "error", err)
	}
	return ids, true, nil
}

// deltaANN probes the bank for each delta fact's nearest stored units (placeholder seeds, so a
// fact cannot find itself) on a connection of its own.
func (p *Pipeline) deltaANN(ctx context.Context, bankID string, b *batch, threshold float64) ([]links.Link, error) {
	embs := make([][]float32, len(b.processed))
	types := make([]string, len(b.processed))
	for i, f := range b.processed {
		embs[i], types[i] = f.Embedding, f.FactType
	}
	st := &p.Engine.Config.Static
	tuning := links.ANNTuning(st.VectorExtension, st.AnnIterativeScan, p.Engine.Pool.SettingRejected)
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return links.ComputeSemanticLinksANN(ctx, p.Store.PG, c.Conn, bankID, placeholders(len(b.processed)), embs, types,
		deltaANNTopK, threshold, tuning)
}

// relabel writes the document's tags, metadata and observation scopes (the request's, else the
// bank default) onto the document's units.
func (p *Pipeline) relabel(ctx context.Context, c *tx.Conn, d *delta, retainParams *pyjson.OrderedMap, mergedTags, previous []string) (int, error) {
	x := d.req.Settings.Extractor
	scopes, _ := retainParams.Get("observation_scopes")
	if scopes == nil {
		scopes = x.Settings.DefaultObservationScopes
	}
	metadata, found := retainParams.Get("metadata")
	if !found {
		metadata = pyjson.NewOrderedMap()
	}
	keys, err := entitylabels.TagKeys(x.Settings.EntityLabels)
	if err != nil {
		return 0, err
	}
	return p.Store.UpdateMemoryUnitsMetadataAndTags(ctx, c, store.Relabel{BankID: d.req.BankID, DocumentID: d.prep.DocumentID,
		Tags: mergedTags, Metadata: metadata, Scopes: scopes, LabelKeys: keys, PreviousDocumentTags: previous,
		Changes: d.changes})
}

// deltaMetadataOnly moves the document to the new body's labels without touching its chunks:
// under the document row lock (and only while its hash is still expected), the document row,
// the units' labels and the outbox, retried whole on a deadlock. A nil result means the
// document moved.
func (p *Pipeline) deltaMetadataOnly(ctx context.Context, d *delta, expected *string, previousTags []string) (*Result, error) {
	req, prep := d.req, d.prep
	moved := false
	err := pool.Retry(ctx, pool.DefaultMaxRetries, func(ctx context.Context) error {
		moved = false
		return p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
			current, err := p.Store.PG.LockDocumentHash(ctx, c, req.BankID, prep.DocumentID)
			if err != nil {
				return err
			}
			if expected != nil && !eqHash(current, expected) {
				moved = true
				return nil
			}
			retainParams, mergedTags := BuildRetainParams(prep.Items, req.DocumentTags)
			if err := p.Store.UpsertDocumentMetadata(ctx, c, store.DocumentTracking{BankID: req.BankID,
				DocumentID: prep.DocumentID, Content: d.combinedContent(), RetainParams: retainParams,
				DocumentTags: mergedTags, StoreDocumentText: req.Settings.StoreDocumentText,
				Filenames: attachmentFilenames(prep.Contents)}); err != nil {
				return err
			}
			if _, err := p.relabel(ctx, c, d, retainParams, mergedTags, previousTags); err != nil {
				return err
			}
			if req.Outbox != nil {
				return req.Outbox(ctx, c)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if moved {
		slog.InfoContext(ctx, "[delta] Document "+prep.DocumentID+" changed before metadata update — falling back to full retain")
		return nil, nil
	}
	return d.emptyResult(), nil
}
