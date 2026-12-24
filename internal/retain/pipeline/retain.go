package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
	"github.com/nkopylov/hindsight-go-port/internal/retain/links"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"golang.org/x/sync/errgroup"
)

const (
	annChunkSize   = 1000
	annTopK        = 20
	annParallelism = 4
)

// Embedder embeds fact texts and, before a retain spends LLM tokens, fails fast while the
// backend is known to be down (*embeddings.Client).
type Embedder interface {
	embed.Embedder
	EnsureReachable(ctx context.Context) error
}

// Settings is the resolved bank configuration the write path reads.
type Settings struct {
	Extractor         *extract.Extractor
	ChunkBatchSize    int
	StoreDocumentText bool
	SemanticThreshold float64
	EntityLabels      *entitylabels.Config
	// MemoryDefense is the bank's raw memory_defense value, nil for none.
	MemoryDefense any
	// ExtractConcurrency bounds the chunks extracted at once (0: no bound); the retain LLM cap.
	ExtractConcurrency int
	// MemoryBudgetBytes bounds the extracted but unwritten chunks (<= 0: no bound).
	MemoryBudgetBytes int64
}

// stream is the state of one streaming retain of one document.
type stream struct {
	bankID, docID   string
	isFirstBatch    bool
	set             *Settings
	combined        string
	contentHash     string
	isRecovery      bool
	retainParams    *pyjson.OrderedMap
	mergedTags      []string
	filenames       [][2]string
	appendBaseHash  *string
	appendOps       []string
	outbox          OutboxFunc
	changes         *history.ObservationChanges
	docTrackingDone bool
	aborted         bool
	outboxFired     bool
	batchesWritten  int
	unitIDs         []string
}

func (s *stream) assertAppendBaseUnchanged(existing *string) error {
	if s.appendBaseHash == nil || existing == nil {
		return nil
	}
	expected := *s.appendBaseHash
	if expected == AppendBaseAbsent {
		expected = "__pending__"
	}
	if *existing == expected {
		return nil
	}
	return &ConcurrentAppendConflictError{Msg: "Document " + s.docID +
		" was updated by a concurrent retain while this append was extracting"}
}

// attachmentFilenames merges the contents' filename maps, a later content winning a clash; a key
// keeps the position of its first appearance.
func attachmentFilenames(contents []Content) [][2]string {
	var out [][2]string
	at := map[string]int{}
	for _, c := range contents {
		if c.AttachmentFilenames == nil {
			continue
		}
		for k, v := range c.AttachmentFilenames.All() {
			name, _ := v.(string)
			if i, ok := at[k]; ok {
				out[i][1] = name
				continue
			}
			at[k] = len(out)
			out = append(out, [2]string{k, name})
		}
	}
	return out
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// RetainBatch is retain_batch on the Postgres store: preparation, the document fan-out (groups in
// order, P2-DV-3), the stale check, the delta gate, the streaming write, the final semantic ANN
// pass and the document's change event.
func (p *Pipeline) RetainBatch(ctx context.Context, req Request) (Result, error) {
	if err := banks.AssertJobBankAliveOnPool(ctx, p.Engine, req.BankID); err != nil {
		return Result{}, err
	}
	if err := p.Embedder.EnsureReachable(ctx); err != nil {
		return Result{}, err
	}
	prep, err := p.Prepare(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if prep.Groups != nil {
		limit := 1
		if req.Settings.Extractor.Settings.BatchEnabled {
			limit = batchGroups
		}
		results, err := runGroups(ctx, len(prep.Groups), limit, func(i int) (Result, error) {
			g := prep.Groups[i]
			sub := req
			sub.Items, sub.DocumentID, sub.DocumentBodyHash = g.Items, g.DocumentID, nil
			if req.OutboxFactory != nil {
				sub.Outbox = req.OutboxFactory(g.Items)
			}
			return p.RetainBatch(ctx, sub)
		})
		if err != nil {
			return Result{}, err
		}
		return MergeGroups(len(req.Items), prep.Groups, results), nil
	}
	if prep.Stale {
		return alignResult(StaleResult(len(prep.Contents)), prep.Kept, len(req.Items)), nil
	}
	if !prep.ForceReextract && req.IsFirstBatch {
		changes := history.NewObservationChanges()
		res, err := p.tryDelta(ctx, req, prep, changes)
		if err != nil {
			return Result{}, err
		}
		if res != nil {
			p.recordEvent(ctx, req, prep, *res, changes)
			return alignResult(*res, prep.Kept, len(req.Items)), nil
		}
	}
	changes := history.NewObservationChanges()
	res, err := p.streamRetain(ctx, req, prep, changes)
	if err != nil {
		return Result{}, err
	}
	p.recordEvent(ctx, req, prep, res, changes)
	return alignResult(res, prep.Kept, len(req.Items)), nil
}

func (p *Pipeline) recordEvent(ctx context.Context, req Request, prep *Prep, res Result, changes *history.ObservationChanges) {
	kind := history.KindRetain
	switch {
	case prep.ForceReextract:
		kind = history.KindReprocess
	case prep.UpdateMode == "append":
		kind = history.KindAppend
	}
	ev := history.NewEvent(p.Clock, prep.DocumentID, kind)
	for _, ids := range res.MemoryIDs {
		ev.FactsAdded += len(ids)
	}
	ev.FactsRemoved = len(changes.SweptFactIDs())
	ev.ObservationsRemoved = history.SampleOf(changes.Removed.IDs())
	history.AppendOperationEvents(ctx, p.Engine, req.OperationID, []history.Event{ev})
}

// chunkOptions are the chunker limits of the resolved configuration.
func chunkOptions(x *extract.Extractor) chunking.Options {
	maxAtt := x.Settings.MaxAttachmentsPerChunk
	return chunking.Options{StructuredChunkSize: x.Settings.StructuredChunkSize, MaxAttachmentsPerChunk: &maxAtt}
}

// wholeDocumentChars is the chunk size of a conversation scan chunking cuts itself.
const wholeDocumentChars = 2_000_000

// readsWhole reports whether text is a conversation on a bank scan chunking applies to.
func readsWhole(x *extract.Extractor, text string) bool {
	return scan.ReadsWholeDocument(scan.Applies(x.Settings.Chunking, x.Settings.Mode, x.Settings.BatchEnabled), text)
}

// contentChunking is the chunk size and limits for text: whole for a conversation on a scan bank.
func contentChunking(x *extract.Extractor, text string) (int, chunking.Options) {
	size, opt := x.Settings.ChunkSize, chunkOptions(x)
	if readsWhole(x, text) {
		whole := wholeDocumentChars
		size, opt.StructuredChunkSize = whole, &whole
	}
	return size, opt
}

// extracted is one pre-chunk after extraction and embedding.
type extracted struct {
	globalIdx int
	content   Content
	ext       embed.Extraction
}

// streamRetain is the streaming write of one document: recovery probe, prior chunk dates, then
// the concurrent extraction of every pre-chunk not already stored and the consumer batches in
// chunk order.
func (p *Pipeline) streamRetain(ctx context.Context, req Request, prep *Prep, changes *history.ObservationChanges) (Result, error) {
	set := req.Settings
	x := set.Extractor
	contents := prep.Contents
	var preChunks []string
	var chunkToContent []int
	for ci, c := range contents {
		size, opt := contentChunking(x, c.Content)
		for ch := range chunking.IterChunks(c.Content, size, opt) {
			preChunks = append(preChunks, ch)
			chunkToContent = append(chunkToContent, ci)
		}
	}
	isSlice := req.FullDocumentBody != nil
	contentChunkCount := map[int]int{}
	for _, ci := range chunkToContent {
		contentChunkCount[ci]++
	}
	chunkPosition := make([]int, len(chunkToContent))
	seenPerContent := map[int]int{}
	for i, ci := range chunkToContent {
		chunkPosition[i] = seenPerContent[ci]
		if isSlice {
			chunkPosition[i] += req.ChunkIndexOffset
		}
		seenPerContent[ci]++
	}
	// chunkSource is the content pre-chunk i is extracted as part of: its neighbours in the same
	// item and its place in the document.
	chunkSource := func(i int) Content {
		c := sourceOf(contents, chunkToContent, i)
		if x.Settings.ChunkContextTokens > 0 {
			if i > 0 && chunkToContent[i-1] == chunkToContent[i] {
				c.ContextBefore = preChunks[i-1]
			}
			if i+1 < len(preChunks) && chunkToContent[i+1] == chunkToContent[i] {
				c.ContextAfter = preChunks[i+1]
			}
		}
		if len(chunkToContent) > 0 {
			pos := chunkPosition[i]
			c.DocumentChunkIndex = &pos
			if !isSlice {
				n := contentChunkCount[chunkToContent[i]]
				c.DocumentChunkCount = &n
			}
		}
		return c
	}

	s := &stream{bankID: req.BankID, docID: prep.DocumentID, isFirstBatch: req.IsFirstBatch, set: set,
		appendBaseHash: prep.AppendBaseHash, appendOps: prep.AppendOperationIDs, outbox: req.Outbox, changes: changes,
		filenames: attachmentFilenames(contents)}
	if req.FullDocumentBody != nil {
		s.combined = *req.FullDocumentBody
	} else {
		parts := make([]string, len(prep.Items))
		for i, it := range prep.Items {
			parts[i] = contentOf(it)
		}
		s.combined = strings.Join(parts, "\n")
	}
	if req.DocumentBodyHash != nil {
		s.contentHash = *req.DocumentBodyHash
	} else {
		s.contentHash = sha256Hex(llm.SanitizeText(s.combined))
	}

	existing := map[string]bool{}
	// A re-extraction run again by the operation that already committed the document's first
	// sub-batch resumes from the chunks at its own positions only.
	resumed := false
	if prep.ForceReextract && req.OperationID != "" {
		resumed, _ = p.Store.FactsAlreadyCommitted(ctx, req.OperationID, s.docID)
	}
	if !prep.ForceReextract || resumed {
		var only []int
		if resumed {
			only = make([]int, 0, len(preChunks))
			for i := range preChunks {
				only = append(only, req.ChunkIndexOffset+i)
			}
		}
		if hashes, err := p.recoveryChunkHashes(ctx, s, only); err == nil && len(hashes) > 0 {
			for _, h := range hashes {
				existing[h] = true
			}
			s.isRecovery = true
		}
	}
	var prior *store.PriorChunkDates
	if req.IsFirstBatch && !s.isRecovery {
		for _, c := range contents {
			if c.EventDateDefaulted {
				var err error
				if prior, err = p.Store.LoadPriorChunkDates(ctx, s.bankID, s.docID, s.contentHash); err != nil {
					return Result{}, err
				}
				break
			}
		}
	}
	s.retainParams, s.mergedTags = BuildRetainParams(prep.Items, req.DocumentTags)

	committed := false
	if req.OperationID != "" && req.ChunkIndexOffset == 0 && (!prep.IsAppend || prep.AppendResumes) {
		var err error
		if committed, err = p.Store.FactsAlreadyCommitted(ctx, req.OperationID, s.docID); err != nil {
			slog.WarnContext(ctx, "Failed to check operation recovery state", "error", err)
			committed = false
		}
	}

	var usage llm.TokenUsage
	extractedTokens := 0
	if !committed {
		var jobs []int
		for i, ch := range preChunks {
			if existing[chunking.ComputeChunkHash(ch)] {
				continue
			}
			if s.isRecovery {
				extractedTokens += p.Tokens.Count(ch) + p.Tokens.Count(sourceOf(contents, chunkToContent, i).Context)
			}
			jobs = append(jobs, i)
		}
		chunksCommitted := 0
		run := &streamRun{
			batchSize: set.ChunkBatchSize,
			fanOut:    set.ExtractConcurrency,
			budget:    newMemoryBudget(set.MemoryBudgetBytes),
			extract: func(ctx context.Context, j int) (extracted, error) {
				i := jobs[j]
				return p.extractChunk(ctx, s, req, x, i, preChunks[i], chunkSource(i), prior)
			},
			aborted: func() bool { return s.aborted },
			write: func(ctx context.Context, items []extracted, isLast bool) error {
				b, u := p.assemble(req, items)
				usage = usage.Add(u)
				s.batchesWritten++
				if err := p.writeWithRetry(ctx, func(ctx context.Context) error {
					return p.writeBatch(ctx, s, b, isLast)
				}); err != nil {
					return err
				}
				chunksCommitted += len(items)
				p.chunkProgress(ctx, req.OperationID, chunksCommitted, len(preChunks), len(s.unitIDs))
				return nil
			},
		}
		if err := run.run(ctx, len(jobs)); err != nil {
			return Result{}, err
		}
		if !s.docTrackingDone && !s.aborted {
			if err := p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
				if err := p.Store.PG.LockPendingDocument(ctx, c, s.bankID, s.docID); err != nil {
					return err
				}
				if err := p.trackDocument(ctx, c, s); err != nil {
					return err
				}
				s.docTrackingDone = true
				return nil
			}); err != nil {
				return Result{}, err
			}
		}
		if s.outbox != nil && !s.outboxFired && !s.aborted {
			if err := p.Engine.Pool.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
				return s.outbox(ctx, c)
			}); err != nil {
				return Result{}, err
			}
			s.outboxFired = true
		}
		if req.OperationID != "" && len(s.unitIDs) > 0 {
			if err := p.persistCheckpoint(ctx, req.OperationID, s); err != nil {
				slog.WarnContext(ctx, "Failed to save facts_committed checkpoint", "error", err)
			}
		}
	} else {
		ids, err := p.documentUnitIDs(ctx, s)
		if err != nil {
			return Result{}, err
		}
		s.unitIDs = ids
	}

	if len(s.unitIDs) > 0 && !s.aborted {
		if err := p.finalSemanticANN(ctx, s); err != nil {
			slog.WarnContext(ctx, "[streaming] Final ANN pass failed for document "+s.docID+
				" (units may have been superseded by concurrent retain)", "error", err)
		}
	}
	if !s.aborted {
		p.recordDocument(ctx, s.bankID, s.docID, len(s.unitIDs))
	}

	ids := make([][]string, max(len(contents), 1))
	ids[0] = s.unitIDs
	if ids[0] == nil {
		ids[0] = []string{}
	}
	for i := 1; i < len(ids); i++ {
		ids[i] = []string{}
	}
	res := Result{MemoryIDs: ids, Usage: usage}
	if s.isRecovery {
		res.ProcessedContentTokens = &extractedTokens
	}
	return res, nil
}

// extractChunk extracts and embeds pre-chunk i as a content of its own, dated by its source
// content (or, on a re-extraction of an undated source, by when its text was first retained).
func (p *Pipeline) extractChunk(ctx context.Context, s *stream, req Request, x *extract.Extractor, i int, text string,
	source Content, prior *store.PriorChunkDates) (extracted, error) {
	eventDate := source.EventDate
	if prior != nil && source.EventDateDefaulted && eventDate != nil {
		if first := prior.ForChunk(chunking.ComputeChunkHash(text)); first != nil {
			tz, _ := eventDate.TZ()
			z := NowIn(*first, tz)
			eventDate = &z
		}
	}
	c := source
	c.Content, c.EventDate = text, eventDate
	meta := pyjson.NewOrderedMap()
	meta.Set("document_id", s.docID)
	ext, err := embed.ExtractAndEmbed(llm.WithCallMetadata(ctx, meta), x, p.Embedder, []extract.Content{c.Extract()}, req.FactTypeOverride,
		p.review(req, s.docID))
	if err != nil {
		return extracted{}, err
	}
	return extracted{globalIdx: i, content: c, ext: ext}, nil
}

func sourceOf(contents []Content, chunkToContent []int, i int) Content {
	if len(contents) == 0 {
		return Content{}
	}
	return contents[chunkToContent[i]]
}

// assemble joins a batch's chunks: each chunk's facts take the chunk's position in the batch as
// content index and its document chunk index, and their causal targets move past the facts of
// the chunks before it.
func (p *Pipeline) assemble(req Request, items []extracted) (*batch, llm.TokenUsage) {
	b := &batch{}
	var usage llm.TokenUsage
	for _, it := range items {
		contentIdx := len(b.contents)
		docChunk := it.globalIdx + req.ChunkIndexOffset
		offset := len(b.processed)
		for j, f := range it.ext.Facts {
			f.ContentIndex = contentIdx
			f.ChunkIndex = docChunk
			rels := make([]extract.CausalRelation, len(f.CausalRelations))
			for k, r := range f.CausalRelations {
				rels[k] = extract.CausalRelation{RelationType: r.RelationType, TargetFactIndex: r.TargetFactIndex + offset}
			}
			f.CausalRelations = rels
			pf := processedFact(f, it.ext.Embeddings[j])
			b.extracted = append(b.extracted, f)
			b.processed = append(b.processed, pf)
		}
		for _, cm := range it.ext.Chunks {
			cm.ChunkIndex = docChunk
			b.chunks = append(b.chunks, cm)
		}
		b.contents = append(b.contents, it.content)
		usage = usage.Add(it.ext.Usage)
	}
	return b, usage
}

func (p *Pipeline) recoveryChunkHashes(ctx context.Context, s *stream, chunkIndices []int) ([]string, error) {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return p.Store.PG.RecoveryChunkHashes(ctx, c.Conn, s.bankID, s.docID, s.contentHash, chunkIndices)
}

func (p *Pipeline) persistCheckpoint(ctx context.Context, operationID string, s *stream) error {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return store.PersistFactsCommittedCheckpoint(ctx, c.Conn, p.Store.OperationsTable(ctx), operationID, s.docID, len(s.unitIDs))
}

// chunkProgress records the "storing" progress of an operation after a consumer batch; a failed
// write is only logged.
func (p *Pipeline) chunkProgress(ctx context.Context, operationID string, processed, total, factsCommitted int) {
	if operationID == "" {
		return
	}
	snap := pyjson.NewOrderedMap()
	snap.Set("stage", "storing")
	snap.Set("at", NowIn(p.Clock.Now(), pyiso.UTC).Isoformat())
	snap.Set("processed", processed)
	snap.Set("total", total)
	detail := pyjson.NewOrderedMap()
	detail.Set("facts_committed", factsCommitted)
	snap.Set("detail", detail)
	c, err := p.Store.Acquire(ctx)
	if err == nil {
		err = store.WriteOperationProgress(ctx, c.Conn, p.Store.OperationsTable(ctx), operationID, snap)
		c.Release()
	}
	if err != nil {
		slog.DebugContext(ctx, "Failed to write operation progress for "+operationID, "error", err)
	}
}

func (p *Pipeline) documentUnitIDs(ctx context.Context, s *stream) ([]string, error) {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return p.Store.PG.DocumentUnitIDs(ctx, c.Conn, s.bankID, s.docID)
}

// recordDocument records the retain outcome metric of one document; a call that created no units
// reads whether the document has some already.
func (p *Pipeline) recordDocument(ctx context.Context, bankID, documentID string, units int) {
	if units == 0 {
		c, err := p.Store.Acquire(ctx)
		if err != nil {
			return
		}
		defer c.Release()
		n, err := p.Store.PG.CountDocumentMemories(ctx, c.Conn, bankID, documentID)
		if err != nil {
			return
		}
		units = int(n)
	}
	metrics.Default().RecordRetainDocument(ctx, bankID, units)
}

// finalSemanticANN links every committed unit to its nearest units of the same fact type, from
// the embeddings as stored, annChunkSize seeds per probe and up to annParallelism probes at once,
// each on its own connection.
func (p *Pipeline) finalSemanticANN(ctx context.Context, s *stream) error {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return err
	}
	rows, err := p.Store.PG.UnitEmbeddings(ctx, c.Conn, s.bankID, s.unitIDs)
	c.Release()
	if err != nil || len(rows) == 0 {
		return err
	}
	type unit struct {
		emb      *string
		factType string
	}
	byID := map[string]unit{}
	for _, r := range rows {
		id, _ := r.Get("id").(string)
		u := unit{}
		if e, ok := r.Get("embedding").(string); ok {
			u.emb = &e
		}
		u.factType, _ = r.Get("fact_type").(string)
		byID[id] = u
	}
	var ids, embs, types []string
	for _, id := range s.unitIDs {
		if u, ok := byID[id]; ok && u.emb != nil {
			ids, embs, types = append(ids, id), append(embs, *u.emb), append(types, u.factType)
		}
	}
	st := &p.Engine.Config.Static
	tuning := links.ANNTuning(st.VectorExtension, st.AnnIterativeScan, p.Engine.Pool.SettingRejected)
	var g errgroup.Group
	g.SetLimit(annParallelism)
	for start := 0; start < len(ids); start += annChunkSize {
		end := min(start+annChunkSize, len(ids))
		g.Go(func() error {
			return p.annChunk(ctx, s, ids[start:end], embs[start:end], types[start:end], tuning)
		})
	}
	return g.Wait()
}

func (p *Pipeline) annChunk(ctx context.Context, s *stream, ids, embs, types []string, tuning [][2]string) error {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	found, err := links.ComputeSemanticLinksANNText(ctx, p.Store.PG, c.Conn, s.bankID, ids, embs, types, annTopK,
		s.set.SemanticThreshold, tuning)
	if err != nil || len(found) == 0 {
		return err
	}
	return links.InsertLinks(ctx, p.Store.PG, c.Conn, found, s.bankID, links.InsertChunkSize)
}
