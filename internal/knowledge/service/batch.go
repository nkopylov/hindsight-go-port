package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// inFlight is a document while its batch is processed. The embed rounds share err, done, mediaKeys, saves and
// reserved with the splitter: the batch's mutex guards them while a round of the document may run.
type inFlight struct {
	work        work
	document    kb.Document
	title       *string
	mediaPrefix string
	// unsupported is why this server cannot process the document; its file is kept for one that can.
	unsupported error

	err        error
	done       map[int]kb.Passage
	mediaKeys  []string
	rounds     []*job
	saves      []*job
	reserved   int
	queued     int
	staged     int
	committed  int
	committing bool
	replaced   bool
}

// passages are the embedded ones not yet written, in order.
func (d *inFlight) passages() []kb.Passage {
	out := make([]kb.Passage, 0, len(d.done))
	for _, i := range slices.Sorted(maps.Keys(d.done)) {
		out = append(out, d.done[i])
	}
	return out
}

// queuedPassage waits in the current embed round; cost is what it reserved of the memory budget.
type queuedPassage struct {
	doc   *inFlight
	draft *kb.Draft
	index int
	cost  int
}

type batch struct {
	s        *Service
	bankID   string
	settings kb.Settings
	embedder kb.Embedder
	enc      *tokenizer.Encoding
	// imageTokens is set only when the bank overrides the server's.
	imageTokens *int
	excludeTags *pyre.Regexp
	docs        []*inFlight
	budget      *memoryBudget
	roundSlots  semaphore
	fileSlots   semaphore

	waiting  []queuedPassage
	finished []*inFlight
	rounds   []*job
	early    []*job

	mu        sync.Mutex
	committed map[string]bool
}

// RunTask is the worker's knowledge_ingest task.
func (s *Service) RunTask(ctx context.Context, payload *pyjson.OrderedMap, retryCount int) error {
	bankID, _ := payload.Get("bank_id")
	id, _ := bankID.(string)
	documents, _ := payload.Get("documents")
	list, _ := documents.([]any)
	todo := make([]work, 0, len(list))
	unsupported := map[string]error{}
	for _, d := range list {
		m, ok := d.(*pyjson.OrderedMap)
		if !ok {
			return fmt.Errorf("knowledge_ingest: a document of the payload is not an object")
		}
		get := func(key string) string {
			v, _ := m.Get(key)
			text, _ := v.(string)
			return text
		}
		split, _ := m.Get("was_split")
		w := work{documentID: get("document_id"), storageKey: get("storage_key"), wasSplit: split == true}
		if handler, _ := m.Get("handler"); handler != nil {
			unsupported[w.documentID] = &kb.MediaError{Msg: fmt.Sprintf(
				"the ingestion strategy '%s' is a Python class, which this server cannot run", get("strategy"))}
		}
		todo = append(todo, w)
	}
	return s.process(ctx, id, todo, unsupported, retryCount < s.cfg.WorkerMaxRetries)
}

func (s *Service) processBatch(ctx context.Context, bankID string, todo []work, retriesLeft bool) error {
	return s.process(ctx, bankID, todo, nil, retriesLeft)
}

// process splits stored documents into passages, embeds them and commits them as one batch. A ValueError fails its
// document alone; any other error commits nothing more and is returned for a retry, which skips what is ready.
func (s *Service) process(ctx context.Context, bankID string, todo []work, unsupported map[string]error, retriesLeft bool) error {
	ctx, timing := kb.WithTiming(ctx)
	defer func() { emitTiming(ctx, opIngest, bankID, len(todo), timing) }()
	b, err := s.newBatch(ctx, bankID, todo)
	if err != nil || len(b.docs) == 0 {
		return err
	}
	for _, d := range b.docs {
		d.unsupported = unsupported[d.work.documentID]
	}
	started := clock.MonoNow()
	failed, err := b.run(ctx)
	if err != nil {
		b.settleAll()
		if ctx.Err() != nil {
			return err
		}
		if serr := b.giveUp(ctx, err, retriesLeft); serr != nil {
			return serr
		}
		return err
	}
	documents, passages, tokens := 0, 0, 0
	for _, d := range b.docs {
		if b.committed[d.work.documentID] {
			documents++
			passages += d.committed
			tokens += d.document.ContentTokens
		}
	}
	slog.InfoContext(ctx, fmt.Sprintf("Knowledge ingest %s: %d documents, %d passages, %d failed, in %.1fs, holding at most %.0f MB of passages",
		bankID, documents, passages, len(failed), clock.Since(started).Seconds(), float64(b.budget.peak)/bytesPerMegabyte))
	if passages > 0 {
		s.Engine.Tell(ctx, "knowledge_bank_ingest", func(v plugin.OperationValidator) error {
			return v.OnKnowledgeBankIngestComplete(ctx, &plugin.KnowledgeBankIngest{By: engine.Actor(ctx, nil), Bank: bankID, Passages: passages, ContentTokens: tokens})
		})
	}
	if len(failed) > 0 {
		return &kb.MediaError{Msg: fmt.Sprintf("%d of %d documents failed; '%s': %s",
			len(failed), len(b.docs), failed[0].work.documentID, pyerrors.Str(failed[0].err))}
	}
	return nil
}

// newBatch reads the documents and marks them processing; one replaced, deleted or done is left out.
func (s *Service) newBatch(ctx context.Context, bankID string, todo []work) (*batch, error) {
	if err := s.setUp(ctx); err != nil {
		return nil, err
	}
	settings, err := s.bankSettings(ctx, bankID)
	if err != nil {
		return nil, err
	}
	embedder, err := s.theEmbedder()
	if err != nil {
		return nil, err
	}
	enc, err := s.tokens()
	if err != nil {
		return nil, err
	}
	b := &batch{
		s: s, bankID: bankID, settings: settings, embedder: embedder, enc: enc, committed: map[string]bool{},
		budget:     newMemoryBudget(s.cfg.KBIngestMemoryBudgetMb * bytesPerMegabyte),
		roundSlots: make(semaphore, embedRoundsInFlight), fileSlots: make(semaphore, passageFileConcurrency),
	}
	if settings.ImageTokens != s.cfg.KBImageTokens {
		b.imageTokens = &settings.ImageTokens
	}
	if p := deref(s.cfg.KBEmbedExcludeTags); p != "" {
		if b.excludeTags, err = wholeTag(p); err != nil {
			return nil, err
		}
	}
	documentIDs := make([]string, len(todo))
	for i, w := range todo {
		documentIDs[i] = w.documentID
	}
	done := kb.Timed(ctx, "store.read")
	rows, err := s.Store.GetDocuments(ctx, bankID, documentIDs)
	done()
	if err != nil {
		return nil, err
	}
	var updates []kb.StatusUpdate
	for _, w := range todo {
		row, ok := rows[w.documentID]
		if !ok || deref(row.StorageKey) != w.storageKey || row.Status == kb.Ready {
			slog.InfoContext(ctx, fmt.Sprintf("Knowledge ingest skipped: %s/%s was replaced, deleted or is done", bankID, w.documentID))
			continue
		}
		b.docs = append(b.docs, &inFlight{
			work: w, document: row, title: titleHint(&row), done: map[int]kb.Passage{},
			mediaPrefix: s.storagePrefix(ctx, bankID) + "media/" + banks.KeySegment(w.documentID) + "/" + ids.NewUUID().String() + "/",
		})
		updates = append(updates, kb.StatusUpdate{DocumentID: w.documentID, Status: kb.Processing, StorageKey: &w.storageKey})
	}
	if len(b.docs) == 0 {
		return b, nil
	}
	defer kb.Timed(ctx, "store.status")()
	_, err = s.Store.SetStatuses(ctx, bankID, updates)
	return b, err
}

// run processes the documents and answers those that failed for good, already marked so.
func (b *batch) run(ctx context.Context) ([]*inFlight, error) {
	for _, d := range b.docs {
		cut, err := b.cut(ctx, d)
		if err != nil {
			return nil, err
		}
		if !cut {
			continue
		}
		b.finished = append(b.finished, d)
		queued := 0
		for _, f := range b.finished {
			queued += f.queued
		}
		if b.errOf(d) == nil && d.queued >= earlyCommitPassages || queued >= commitGroupPassages {
			if err := b.commitFinished(ctx); err != nil {
				return nil, err
			}
		}
	}
	if err := b.flushRound(ctx); err != nil {
		return nil, err
	}
	if err := waitAll(b.rounds); err != nil {
		return nil, err
	}
	var rest []*inFlight
	for _, d := range b.docs {
		if !d.committing {
			rest = append(rest, d)
		}
	}
	if err := b.commit(ctx, rest); err != nil {
		return nil, err
	}
	if err := waitAll(b.early); err != nil {
		return nil, err
	}
	return b.markFailed(ctx)
}

func (b *batch) errOf(d *inFlight) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return d.err
}

func (b *batch) fail(d *inFlight, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d.err = err
}

// cut opens a document and queues its passages; false when there was nothing to open.
func (b *batch) cut(ctx context.Context, d *inFlight) (bool, error) {
	if d.unsupported != nil {
		b.fail(d, d.unsupported)
		return false, nil
	}
	drafts, err := b.open(ctx, d)
	var gone *fileGone
	switch {
	case errors.As(err, &gone):
		return false, b.originalGone(ctx, d, gone)
	case err != nil && IsValueError(err):
		b.fail(d, err)
		return false, nil
	case err != nil:
		return false, err
	}
	err = b.queuePassages(ctx, d, drafts)
	done := kb.Timed(ctx, "split")
	cerr := drafts.Close()
	done()
	if err == nil {
		err = cerr
	}
	if err != nil && IsValueError(err) {
		b.fail(d, err)
		err = nil
	}
	return err == nil, err
}

// originalGone tells a file a newer upload replaced from one that is lost, which fails its document.
func (b *batch) originalGone(ctx context.Context, d *inFlight, gone error) error {
	rows, err := b.s.Store.GetDocuments(ctx, b.bankID, []string{d.work.documentID})
	if err != nil {
		return err
	}
	if row, ok := rows[d.work.documentID]; ok && deref(row.StorageKey) == d.work.storageKey {
		b.fail(d, gone)
		return nil
	}
	d.replaced = true
	slog.InfoContext(ctx, fmt.Sprintf("Knowledge ingest skipped: %s/%s was replaced", b.bankID, d.work.documentID))
	return nil
}

func (b *batch) queuePassages(ctx context.Context, d *inFlight, drafts Drafts) error {
	for b.errOf(d) == nil && !d.replaced {
		done := kb.Timed(ctx, "split")
		draft, err := drafts.Next(ctx)
		done()
		if err != nil || draft == nil {
			return err
		}
		if d.queued == 0 && d.title == nil && draft.Modality == kb.Text && deref(draft.Text) != "" {
			title := openingTitle(*draft.Text)
			d.title = &title
		}
		cost := passageEstimate(draft)
		if b.budget.limit > 0 && b.reservedBy(d)+cost > b.budget.limit && d.queued > d.staged {
			if err := b.stage(ctx, d); err != nil {
				return err
			}
		}
		if err := b.budget.reserve(ctx, cost, b.reservedBy(d), func() error { return b.commitFinished(ctx) }); err != nil {
			return err
		}
		b.hold(d, cost)
		b.waiting = append(b.waiting, queuedPassage{d, draft, d.queued, cost})
		d.queued++
		if len(b.waiting) >= embedRoundPassages {
			if err := b.flushRound(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *batch) reservedBy(d *inFlight) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return d.reserved
}

func (b *batch) hold(d *inFlight, delta int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	d.reserved += delta
}

// release gives back all d holds of the budget and forgets its passages.
func (b *batch) release(d *inFlight) {
	b.mu.Lock()
	held := d.reserved
	d.reserved, d.done = 0, map[int]kb.Passage{}
	b.mu.Unlock()
	b.budget.adjust(-held)
}

func (b *batch) flushRound(ctx context.Context) error {
	if len(b.waiting) == 0 {
		return nil
	}
	passages := b.waiting
	b.waiting = nil
	done := kb.Timed(ctx, "split.wait_embed")
	err := b.roundSlots.take(ctx)
	done()
	if err != nil {
		return err
	}
	round := start(func() error {
		defer b.roundSlots.give()
		err := b.embedRound(ctx, passages)
		if err != nil {
			b.budget.fail(err)
		}
		return err
	})
	b.rounds = append(b.rounds, round)
	for _, d := range documentsOf(passages) {
		d.rounds = append(d.rounds, round)
	}
	return nil
}

func documentsOf(passages []queuedPassage) []*inFlight {
	var docs []*inFlight
	for _, p := range passages {
		if !slices.Contains(docs, p.doc) {
			docs = append(docs, p.doc)
		}
	}
	return docs
}

// commitFinished commits the documents cut so far once their rounds are embedded, while the next ones are cut.
func (b *batch) commitFinished(ctx context.Context) error {
	if err := b.flushRound(ctx); err != nil {
		return err
	}
	if len(b.finished) == 0 {
		return nil
	}
	group := b.finished
	b.finished = nil
	var rounds []*job
	for _, d := range group {
		d.committing = true
		rounds = append(rounds, d.rounds...)
	}
	b.early = append(b.early, start(func() error {
		err := waitAll(rounds)
		if err == nil {
			err = b.commit(ctx, group)
		}
		if err != nil {
			b.budget.fail(err)
		}
		return err
	}))
	return nil
}

// stage writes what d has embedded so far out of sight and gives back its memory: a document over the budget is held a
// piece at a time.
func (b *batch) stage(ctx context.Context, d *inFlight) error {
	if err := b.flushRound(ctx); err != nil {
		return err
	}
	if err := waitAll(d.rounds); err != nil {
		return err
	}
	if err := waitAll(b.savesOf(d)); err != nil {
		return err
	}
	if b.errOf(d) != nil {
		return nil
	}
	piece := d.passages()
	done := kb.Timed(ctx, "store.stage")
	skipped, err := b.s.Store.StagePassages(ctx, b.bankID,
		[]kb.PassageStage{{DocumentID: d.work.documentID, Passages: piece, StorageKey: &d.work.storageKey, Staged: d.staged}})
	done()
	if err != nil {
		return err
	}
	d.replaced = d.replaced || len(skipped) > 0
	d.staged += len(piece)
	b.release(d)
	return nil
}

func (b *batch) savesOf(docs ...*inFlight) []*job {
	b.mu.Lock()
	defer b.mu.Unlock()
	var saves []*job
	for _, d := range docs {
		saves = append(saves, d.saves...)
	}
	return saves
}

// commit writes the documents' passages in one go. The store skips one replaced or deleted meanwhile.
func (b *batch) commit(ctx context.Context, group []*inFlight) error {
	if err := waitAll(b.savesOf(group...)); err != nil {
		return err
	}
	var ready []*inFlight
	for _, d := range group {
		if d.replaced {
			b.s.deleteKeys(ctx, d.mediaKeys)
			d.mediaKeys = nil
			continue
		}
		if b.errOf(d) == nil && len(d.done) == 0 && d.staged == 0 {
			b.fail(d, &kb.MediaError{Msg: "the file holds nothing to search"})
		}
		if b.errOf(d) == nil {
			ready = append(ready, d)
		}
	}
	defer func() {
		for _, d := range group {
			d.committed = d.staged + len(d.done)
			b.release(d)
		}
	}()
	if len(ready) == 0 {
		return nil
	}
	return b.write(ctx, ready)
}

func (b *batch) write(ctx context.Context, ready []*inFlight) error {
	items := make([]kb.PassageReplacement, len(ready))
	for i, d := range ready {
		items[i] = kb.PassageReplacement{DocumentID: d.work.documentID, Passages: d.passages(), StorageKey: &d.work.storageKey, Staged: d.staged}
	}
	done := kb.Timed(ctx, "store.write")
	replaced, err := b.s.Store.ReplacePassages(ctx, b.bankID, items)
	done()
	if err != nil {
		return err
	}
	var wereSplit []string
	for _, d := range ready {
		if slices.Contains(replaced.SkippedDocumentIDs, d.work.documentID) {
			b.s.deleteKeys(ctx, d.mediaKeys)
			continue
		}
		b.mu.Lock()
		b.committed[d.work.documentID] = true
		b.mu.Unlock()
		if d.work.wasSplit {
			wereSplit = append(wereSplit, d.work.documentID)
		}
	}
	b.s.deleteKeys(ctx, replaced.StaleMediaKeys)
	if len(wereSplit) == 0 {
		return nil
	}
	derived, err := b.s.derived(ctx, b.bankID, wereSplit)
	if err != nil {
		return err
	}
	_, err = b.s.deleteTrees(ctx, b.bankID, derived)
	return err
}

// markFailed records the documents that failed for good and drops their files.
func (b *batch) markFailed(ctx context.Context) ([]*inFlight, error) {
	var failed []*inFlight
	var updates []kb.StatusUpdate
	for _, d := range b.docs {
		if d.err == nil {
			continue
		}
		failed = append(failed, d)
		b.s.deleteKeys(ctx, d.mediaKeys)
		msg := pyfmt.Slice(pyerrors.Str(d.err), 0, documentErrorChars)
		updates = append(updates, kb.StatusUpdate{DocumentID: d.work.documentID, Status: kb.Failed, Error: &msg,
			StorageKey: &d.work.storageKey, DropFile: d.unsupported == nil})
	}
	if len(failed) == 0 {
		return nil, nil
	}
	updated, err := b.s.Store.SetStatuses(ctx, b.bankID, updates)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, d := range failed {
		if d.unsupported == nil && slices.Contains(updated, d.work.documentID) {
			files = append(files, d.work.storageKey)
		}
	}
	b.s.deleteKeys(ctx, files)
	return failed, nil
}

// settleAll waits until nothing of the batch runs any more, so the clean-up never deletes a file being written.
func (b *batch) settleAll() {
	_ = waitAll(b.rounds)
	_ = waitAll(b.early)
	_ = waitAll(b.savesOf(b.docs...))
}

// giveUp drops what is not committed; its documents wait for the retry, or failed when none will come.
func (b *batch) giveUp(ctx context.Context, cause error, retriesLeft bool) error {
	status, note := kb.Failed, pyRepr(cause)
	if !IsValueError(cause) && (retriesLeft || tasks.IsStoreBackpressure(cause)) {
		status, note = kb.Pending, "retrying after: "+note
	}
	note = pyfmt.Slice(note, 0, documentErrorChars)
	updates := []kb.StatusUpdate{}
	for _, d := range b.docs {
		if b.committed[d.work.documentID] {
			continue
		}
		b.s.deleteKeys(ctx, d.mediaKeys)
		updates = append(updates, kb.StatusUpdate{DocumentID: d.work.documentID, Status: status, Error: &note, StorageKey: &d.work.storageKey})
	}
	_, err := b.s.Store.SetStatuses(ctx, b.bankID, updates)
	return err
}

// fileGone is a stored original that is not there: replaced by a newer upload, or lost.
type fileGone struct{ msg string }

func (e *fileGone) Error() string   { return e.msg }
func (e *fileGone) PyClass() string { return "_FileGone" }

// open downloads the document's file, as its splitter may be a program that reads it by name, and starts splitting it.
func (b *batch) open(ctx context.Context, d *inFlight) (Drafts, error) {
	path, err := b.download(ctx, d.work.storageKey, deref(d.document.Filename))
	if err != nil {
		return nil, err
	}
	defer kb.Timed(ctx, "split")()
	kind := b.s.Media.Classify(d.document.ContentType, d.document.Filename)
	if kind == "" {
		kind = media.KindText
	}
	drafts, err := b.s.Media.Split(ctx, kind, path, d.document.Filename, b.settings)
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return &deletingDrafts{drafts, path}, nil
}

// deletingDrafts deletes the local file once its passages are cut.
type deletingDrafts struct {
	Drafts
	path string
}

func (d *deletingDrafts) Close() error {
	defer func() { _ = os.Remove(d.path) }()
	return d.Drafts.Close()
}

// download copies a stored file to a local one with the same extension, which tells ffmpeg a raw stream's format.
func (b *batch) download(ctx context.Context, key, filename string) (string, error) {
	defer kb.Timed(ctx, "file.read")()
	_, suffix := splitName(pathName(filename))
	f, err := os.CreateTemp("", "hs-kb-src-*"+pyfmt.Slice(suffix, 0, 16))
	if err != nil {
		return "", err
	}
	err = b.s.Files.CopyTo(ctx, key, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		var missing *filestore.NotFoundError
		if errors.As(err, &missing) {
			return "", &fileGone{missing.Error()}
		}
		return "", err
	}
	return f.Name(), nil
}
