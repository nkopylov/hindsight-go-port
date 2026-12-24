// Package entry is the engine's retain entry point: ingress normalization of the items, the
// shared-document grouping, the token splitter over sub-batches, the operation's outcome metadata
// and the maintenance a fact insert queues.
package entry

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/retain/split"
	retainstore "github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

// InvalidRetainRequestError is a retain item that can never succeed as sent; the API answers 400.
type InvalidRetainRequestError struct{ Msg string }

func (e *InvalidRetainRequestError) Error() string   { return e.Msg }
func (e *InvalidRetainRequestError) PyClass() string { return "InvalidRetainRequestError" }

// InternalRequest is one engine-internal retain pass over items already sized to fit.
type InternalRequest struct {
	BankID           string
	RC               *engine.RequestContext
	Items            []pipeline.Item
	DocumentID       string
	IsFirstBatch     bool
	FactTypeOverride string
	// DocumentTags nil means no tags were given.
	DocumentTags     []string
	OperationID      string
	Strategy         string
	Outbox           pipeline.OutboxFunc
	OutboxFactory    func([]pipeline.Item) pipeline.OutboxFunc
	FullDocumentBody *string
	DocumentBodyHash *string
	ChunkIndexOffset int
}

// Runner runs one engine-internal retain: the bank's resolved configuration and strategy, the
// retain LLM and its trace, the append retry, the pipeline.
type Runner func(ctx context.Context, r InternalRequest) (pipeline.Result, error)

// Service runs retains against one engine.
type Service struct {
	Engine   *engine.Engine
	Internal Runner
	// Webhooks fires retain.completed; nil builds no outbox callbacks.
	Webhooks *outbox.Manager
	Tokens   *tokenizer.Encoding
}

// Request is one batch retain call.
type Request struct {
	BankID string
	Items  []pipeline.Item
	RC     *engine.RequestContext
	// DocumentID is the deprecated batch-level id, applied to items without the key.
	DocumentID       string
	FactTypeOverride string
	// DocumentTags nil means no tags were given: appends without tags then carry the document's tags.
	DocumentTags []string
	OperationID  string
	// FoldMembers is every operation a claim folded into this one, primary first.
	FoldMembers []string
	// FoldItems is how many of the items each of them brought.
	FoldItems     []int
	Strategy      string
	Outbox        pipeline.OutboxFunc
	OutboxFactory func([]pipeline.Item) pipeline.OutboxFunc
	// Ingress are the attachments just stored for each document: a refused retain takes them back.
	Ingress map[string][]string
}

// Result is the unit ids per submitted item, the LLM usage and the content tokens extraction
// read (nil when unknown). A cancelled retain stops between documents or sub-batches and skips
// the completion side effects.
type Result struct {
	MemoryIDs              [][]string
	Usage                  llm.TokenUsage
	ProcessedContentTokens *int
	Cancelled              bool
}

func mergeProcessed(a, b *int) *int {
	if a == nil || b == nil {
		return nil
	}
	n := *a + *b
	return &n
}

func (s *Service) acquire(ctx context.Context) (*pool.Conn, error) {
	e := s.Engine
	return e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
}

func get(it pipeline.Item, key string) any {
	v, _ := it.Get(key)
	return v
}

func has(it pipeline.Item, key string) bool {
	_, ok := it.Get(key)
	return ok
}

func (s *Service) countTokens(items []pipeline.Item) int {
	n := 0
	for _, it := range items {
		c, _ := get(it, "content").(string)
		n += s.Tokens.Count(c)
	}
	return n
}

// RetainBatchAsync stores the items as memory units: ingress normalization, then one pass per
// shared document, or the token splitter over the whole batch, then the outcome metadata and the
// post-insert maintenance.
func (s *Service) RetainBatchAsync(ctx context.Context, req Request) (Result, error) {
	if len(req.Items) == 0 {
		return Result{MemoryIDs: [][]string{}}, nil
	}
	e := s.Engine
	ctx, record := metrics.WithRetain(ctx)
	defer func() { record(ctx) }()
	ctx, _, err := e.Scoped(ctx, req.RC, "", engine.NoBank)
	if err != nil {
		return Result{}, err
	}
	if req.Items, err = s.admit(ctx, req, req.Ingress); err != nil {
		return Result{}, err
	}
	if _, err := banks.New(e).EnsureBankExists(ctx, req.RC, req.BankID, nil); err != nil {
		return Result{}, err
	}
	items, err := normalize(req.Items)
	if err != nil {
		return Result{}, err
	}
	if req.DocumentID != "" {
		for _, it := range items {
			if !has(it, "document_id") {
				it.Set("document_id", req.DocumentID)
			}
		}
	}
	if req.DocumentTags == nil {
		if err := s.carryDocumentTagsOntoAppends(ctx, req.BankID, items); err != nil {
			return Result{}, err
		}
	}
	if err := s.ValidateRetainUpdateModes(ctx, req.BankID, items); err != nil {
		return Result{}, err
	}
	var explicit []string
	seen := map[string]bool{}
	shared := false
	for _, it := range items {
		if d, ok := get(it, "document_id").(string); ok && d != "" {
			explicit = append(explicit, d)
			if seen[d] {
				shared = true
			}
			seen[d] = true
		}
	}
	attached, err := s.documentAttachmentKeys(ctx, req.BankID, explicit)
	if err != nil {
		return Result{}, err
	}
	var res Result
	if !shared {
		res, err = s.runExecution(ctx, req, items)
	} else {
		res, err = s.runGroups(ctx, req, items)
	}
	if err == nil && res.Cancelled && len(req.FoldMembers) > 1 {
		return Result{}, &tasks.DeferOperation{At: e.Clock.Now().UTC(), Reason: "a folded retain was cancelled"}
	}
	if err != nil || res.Cancelled {
		return res, err
	}
	operations.WriteRetainOutcomeMetadata(ctx, e, req.OperationID, res.MemoryIDs)
	if err := s.deleteUnnamedAttachments(ctx, req.BankID, attached); err != nil {
		return Result{}, err
	}
	s.tell(ctx, req, items, res)
	if err := s.SubmitPostInsertMaintenance(ctx, req.BankID, req.RC); err != nil {
		return Result{}, err
	}
	return res, nil
}

// normalize copies the items, sanitizes every string in them (keys included), turns a falsy
// content into "" and drops caller entities without text, blanking their falsy values. Malformed
// entities raise the AttributeError or TypeError the reference raises.
func normalize(in []pipeline.Item) ([]pipeline.Item, error) {
	out := make([]pipeline.Item, len(in))
	for i, it := range in {
		c, _ := llm.SanitizeValue(it).(*pyjson.OrderedMap)
		if v, ok := c.Get("content"); ok && !pyval.Truthy(v) {
			c.Set("content", "")
		}
		if ents := get(c, "entities"); pyval.Truthy(ents) {
			l, err := pyval.Iter(ents)
			if err != nil {
				return nil, err
			}
			kept := []any{}
			for _, x := range l {
				text, err := pyval.Get(x, "text", nil)
				if err != nil {
					return nil, err
				}
				if !pyval.Truthy(text) {
					continue
				}
				t, ok := text.(string)
				if !ok {
					return nil, &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(text) + "' object has no attribute 'strip'"}
				}
				if pyfmt.Strip(t) == "" {
					continue
				}
				ent := pyjson.NewOrderedMap()
				for k, v := range x.(*pyjson.OrderedMap).All() {
					if !pyval.Truthy(v) {
						v = ""
					}
					ent.Set(k, v)
				}
				kept = append(kept, ent)
			}
			c.Set("entities", kept)
		}
		out[i] = c
	}
	return out, nil
}

// carryDocumentTagsOntoAppends gives each append that omits "tags" its document's current tags.
func (s *Service) carryDocumentTagsOntoAppends(ctx context.Context, bankID string, items []pipeline.Item) error {
	var appends []pipeline.Item
	var docs []string
	for _, it := range items {
		d, _ := get(it, "document_id").(string)
		if get(it, "update_mode") == "append" && !has(it, "tags") && d != "" {
			appends = append(appends, it)
			if !slices.Contains(docs, d) {
				docs = append(docs, d)
			}
		}
	}
	if len(appends) == 0 {
		return nil
	}
	slices.Sort(docs)
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	current, err := pg.New(s.Engine.Names).DocumentsTags(ctx, c.Conn, bankID, docs)
	c.Release()
	if err != nil {
		return err
	}
	for _, it := range appends {
		d, _ := get(it, "document_id").(string)
		if tags := current[d]; len(tags) > 0 {
			l := make([]any, len(tags))
			for i, t := range tags {
				l[i] = t
			}
			it.Set("tags", l)
		}
	}
	return nil
}

// ValidateRetainUpdateModes refuses appends that can never succeed: one without a document id,
// or any append to a bank that does not store document text.
func (s *Service) ValidateRetainUpdateModes(ctx context.Context, bankID string, items []pipeline.Item) error {
	anyAppend := false
	for _, it := range items {
		if get(it, "update_mode") == "append" {
			anyAppend = true
			if !pyval.Truthy(get(it, "document_id")) {
				return &InvalidRetainRequestError{Msg: "update_mode='append' requires a document_id"}
			}
		}
	}
	if !anyAppend {
		return nil
	}
	cfg, err := s.Engine.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return err
	}
	store, ok := cfg.Get("store_document_text")
	if !ok {
		store = true
	}
	if !pyval.Truthy(store) {
		return &InvalidRetainRequestError{Msg: "update_mode='append' is not supported when document text storage " +
			"(store_document_text / HINDSIGHT_API_STORE_DOCUMENT_TEXT) is disabled: the prior " +
			"document text is not stored and cannot be appended to. Use update_mode='replace' instead."}
	}
	return nil
}

// documentAttachmentKeys is where the documents' attachments are stored.
func (s *Service) documentAttachmentKeys(ctx context.Context, bankID string, docs []string) ([]string, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	c, err := s.Engine.Pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	return pg.New(s.Engine.Names).AttachmentStorageKeys(ctx, c.Conn, bankID, docs)
}

// deleteUnnamedAttachments deletes the files of keys no attachment of the bank is stored under any more.
func (s *Service) deleteUnnamedAttachments(ctx context.Context, bankID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	gone, err := pg.New(s.Engine.Names).UnnamedStorageKeys(ctx, c.Conn, bankID, keys)
	c.Release()
	if err != nil {
		return err
	}
	banks.New(s.Engine).DeleteFilesQuietly(ctx, gone, nil)
	return nil
}

type group struct {
	documentID *string
	origins    []int
	items      []pipeline.Item
}

// runGroups runs each shared document, and each item without a document id, as one pass in
// first-appearance order, checking between documents that the operation is still alive.
func (s *Service) runGroups(ctx context.Context, req Request, items []pipeline.Item) (Result, error) {
	var groups []*group
	byDoc := map[string]*group{}
	for i, it := range items {
		var doc *string
		if d, ok := get(it, "document_id").(string); ok {
			doc = &d
			if g := byDoc[d]; g != nil {
				g.origins = append(g.origins, i)
				g.items = append(g.items, it)
				continue
			}
		}
		g := &group{documentID: doc, origins: []int{i}, items: []pipeline.Item{it}}
		groups = append(groups, g)
		if doc != nil {
			byDoc[*doc] = g
		}
	}
	res := Result{MemoryIDs: make([][]string, len(items))}
	for i := range res.MemoryIDs {
		res.MemoryIDs[i] = []string{}
	}
	zero := 0
	res.ProcessedContentTokens = &zero
	live := req.FoldMembers
	if len(live) == 0 && req.OperationID != "" {
		live = []string{req.OperationID}
	}
	for gi, g := range groups {
		alive := true
		for _, id := range live {
			alive = operations.CheckOpAlive(ctx, s.Engine, id) && alive
		}
		if !alive {
			slog.InfoContext(ctx, fmt.Sprintf("[BATCH_RETAIN] bank=%s operation %s (or an operation folded into it) cancelled, stopping after %d/%d documents",
				req.BankID, req.OperationID, gi, len(groups)))
			res.Cancelled = true
			break
		}
		stage.Set(ctx, fmt.Sprintf("batch_retain.document.%d", gi+1))
		var ob pipeline.OutboxFunc
		if req.OutboxFactory != nil {
			ob = req.OutboxFactory(g.items)
		} else if gi == len(groups)-1 {
			ob = req.Outbox
		}
		docID := ""
		if g.documentID != nil {
			docID = *g.documentID
		}
		out, err := s.Internal(ctx, InternalRequest{BankID: req.BankID, RC: req.RC, Items: g.items, DocumentID: docID, IsFirstBatch: true,
			FactTypeOverride: req.FactTypeOverride, DocumentTags: req.DocumentTags, OperationID: req.OperationID,
			Strategy: req.Strategy, Outbox: ob})
		if err != nil {
			return Result{}, err
		}
		for li, origin := range g.origins {
			if li < len(out.MemoryIDs) {
				res.MemoryIDs[origin] = out.MemoryIDs[li]
			}
		}
		res.Usage = res.Usage.Add(out.Usage)
		res.ProcessedContentTokens = mergeProcessed(res.ProcessedContentTokens, out.ProcessedContentTokens)
	}
	return res, nil
}

// runExecution is a batch without a shared document: one pass when it fits the token budget,
// otherwise the splitter's sub-batches, the first alone and the rest at most
// retain_subbatch_concurrency at a time, merged back in sub-batch order.
func (s *Service) runExecution(ctx context.Context, req Request, items []pipeline.Item) (Result, error) {
	ob := req.Outbox
	if ob == nil && req.OutboxFactory != nil {
		ob = req.OutboxFactory(items)
	}
	total := s.countTokens(items)
	budget := s.Engine.Config.Static.RetainBatchTokens
	onePass := false
	if total > budget {
		var err error
		if onePass, err = s.isAppliedAppend(ctx, items); err != nil {
			return Result{}, err
		}
		if !onePass {
			if onePass, err = s.readsAWholeDocument(ctx, req, items); err != nil {
				return Result{}, err
			}
		}
	}
	if total <= budget || onePass {
		stage.Set(ctx, "batch_retain.sub_batch.1")
		out, err := s.Internal(ctx, InternalRequest{BankID: req.BankID, RC: req.RC, Items: items, DocumentID: req.DocumentID, IsFirstBatch: true,
			FactTypeOverride: req.FactTypeOverride, DocumentTags: req.DocumentTags, OperationID: req.OperationID,
			Strategy: req.Strategy, Outbox: ob, OutboxFactory: req.OutboxFactory})
		if err != nil {
			return Result{}, err
		}
		return Result{MemoryIDs: out.MemoryIDs, Usage: out.Usage, ProcessedContentTokens: out.ProcessedContentTokens}, nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("Large batch detected (%s tokens from %d items). Splitting into sub-batches of ~%s tokens each...",
		thousands(total), len(items), thousands(budget)))
	return s.runSubBatches(ctx, req, items, ob, budget)
}

// isAppliedAppend reports whether items are one queued append that an earlier run of its operation
// already stored: splitting it would put its text on the stored body again.
func (s *Service) isAppliedAppend(ctx context.Context, items []pipeline.Item) (bool, error) {
	if len(items) != 1 {
		return false, nil
	}
	op, _ := get(items[0], "append_operation_id").(string)
	doc, _ := get(items[0], "document_id").(string)
	if op == "" || doc == "" {
		return false, nil
	}
	applied, err := retainstore.New(s.Engine).AppliedAppendOperations(ctx, []string{op}, doc)
	return len(applied) > 0, err
}

// retainConfig is the configuration a retain runs under, strategy overrides applied.
func (s *Service) retainConfig(ctx context.Context, req Request) (*configresolver.Resolved, error) {
	res, err := s.Engine.Resolver.Resolve(ctx, req.BankID, true)
	if err != nil {
		return nil, err
	}
	strategy := req.Strategy
	if strategy == "" {
		strategy, _ = res.Get("retain_default_strategy").(string)
	}
	if strategy != "" {
		return s.Engine.Resolver.ApplyStrategy(res, strategy)
	}
	return res, nil
}

// readsAWholeDocument reports whether scan chunking keeps one of items whole (a conversation), so
// the retain must not be sliced into sub-batches.
func (s *Service) readsAWholeDocument(ctx context.Context, req Request, items []pipeline.Item) (bool, error) {
	res, err := s.retainConfig(ctx, req)
	if err != nil {
		return false, err
	}
	chunking, _ := res.Get("retain_chunking").(string)
	mode, _ := res.Get("retain_extraction_mode").(string)
	applies := scan.Applies(chunking, mode, res.Static.RetainBatchEnabled)
	for _, it := range items {
		if content, _ := get(it, "content").(string); scan.ReadsWholeDocument(applies, content) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) chunkingOf(ctx context.Context, req Request) (split.Chunking, split.Screen, error) {
	res, err := s.retainConfig(ctx, req)
	if err != nil {
		return split.Chunking{}, split.Screen{}, err
	}
	size, err := intSetting(res.Get("retain_chunk_size"), "retain_chunk_size")
	if err != nil {
		return split.Chunking{}, split.Screen{}, err
	}
	maxAtt, err := intSetting(res.Get("retain_max_attachments_per_chunk"), "retain_max_attachments_per_chunk")
	if err != nil {
		return split.Chunking{}, split.Screen{}, err
	}
	c := split.Chunking{ChunkSize: size, MaxAttachmentsPerChunk: maxAtt}
	if v := res.Get("retain_structured_chunk_size"); v != nil {
		n, err := intSetting(v, "retain_structured_chunk_size")
		if err != nil {
			return split.Chunking{}, split.Screen{}, err
		}
		c.StructuredChunkSize = &n
	}
	redact := func(content string, exclude []string) string {
		return memorydefense.ApplyRedaction(content, exclude).Content
	}
	return c, split.Screen{MemoryDefense: res.Get("memory_defense"), ApplyRedaction: redact}, nil
}

func intSetting(v any, name string) (int, error) {
	switch x := v.(type) {
	case int64:
		return int(x), nil
	case int:
		return x, nil
	}
	return 0, fmt.Errorf("config: %s is %T, want an int", name, v)
}

type subOutcome struct {
	index   int
	origins []int
	res     pipeline.Result
}

type subTask struct {
	done bool
	out  subOutcome
	err  error
}

func named(it pipeline.Item) bool {
	d, _ := get(it, "document_id").(string)
	return d != ""
}

// nameSlicedItems gives each item that will be cut into slices a document id when it has none, so
// that its slices are one document. The id of an operation's item is the same in every run of it.
func (s *Service) nameSlicedItems(operationID string, items []pipeline.Item, budget int) error {
	for i, it := range items {
		if content, _ := get(it, "content").(string); named(it) || s.Tokens.Count(content) <= budget {
			continue
		}
		id := ids.NewUUID
		if operationID != "" {
			op, err := uuid.Parse(operationID)
			if err != nil {
				return err
			}
			id = func() uuid.UUID { return uuid.NewSHA1(op, []byte(strconv.Itoa(i))) }
		}
		it.Set("document_id", id().String())
	}
	return nil
}

func (s *Service) runSubBatches(ctx context.Context, req Request, items []pipeline.Item, ob pipeline.OutboxFunc, budget int) (Result, error) {
	c, screen, err := s.chunkingOf(ctx, req)
	if err != nil {
		return Result{}, err
	}
	prepend, base, err := s.appendBases(ctx, req.BankID, items, c)
	if err != nil {
		return Result{}, err
	}
	if req.DocumentID == "" {
		if err := s.nameSlicedItems(req.OperationID, items, budget); err != nil {
			return Result{}, err
		}
	}
	concurrency := max(1, s.Engine.Config.Static.RetainSubbatchConcurrency)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex
	cond := sync.NewCond(&mu)
	var pending []*subTask
	var collected []subOutcome
	chunkOffsets := map[string]int{}
	cancelled := false
	start := func(sub split.SubBatch, offset int, first bool) *subTask {
		t := &subTask{}
		var body, hash *string
		if sub.DocumentBody != nil {
			body, hash = &sub.DocumentBody.Text, &sub.DocumentBody.ContentHash
		}
		r := InternalRequest{BankID: req.BankID, RC: req.RC, Items: sub.Contents, DocumentID: req.DocumentID, IsFirstBatch: first,
			FactTypeOverride: req.FactTypeOverride, DocumentTags: req.DocumentTags, OperationID: req.OperationID,
			Strategy: req.Strategy, FullDocumentBody: body, DocumentBodyHash: hash, ChunkIndexOffset: offset}
		if sub.IsLast {
			r.Outbox, r.OutboxFactory = ob, req.OutboxFactory
		}
		go func() {
			res, err := s.Internal(runCtx, r)
			mu.Lock()
			t.done, t.out, t.err = true, subOutcome{index: sub.Index, origins: sub.Origins, res: res}, err
			cond.Broadcast()
			mu.Unlock()
		}()
		return t
	}
	waitAll := func() {
		mu.Lock()
		for _, t := range pending {
			for !t.done {
				cond.Wait()
			}
		}
		mu.Unlock()
	}
	abort := func(err error) (Result, error) {
		cancel()
		waitAll()
		return Result{}, err
	}
	collectAll := func() error {
		waitAll()
		for _, t := range pending {
			if t.err != nil {
				return t.err
			}
			collected = append(collected, t.out)
		}
		pending = nil
		return nil
	}
	for sub, err := range split.IterSubBatches(items, budget, c, screen, base, s.Tokens.Count) {
		if err != nil {
			return abort(err)
		}
		if req.OperationID != "" && !operations.CheckOpAlive(ctx, s.Engine, req.OperationID) {
			slog.InfoContext(ctx, fmt.Sprintf("[BATCH_RETAIN] bank=%s operation %s cancelled, stopping after %d sub-batches",
				req.BankID, req.OperationID, sub.Index-1))
			cancelled = true
			cancel()
			waitAll()
			pending = nil
			break
		}
		slog.InfoContext(ctx, fmt.Sprintf("Processing sub-batch %d: %d items, %s tokens", sub.Index, len(sub.Contents),
			thousands(s.countTokens(sub.Contents))))
		stage.Set(ctx, fmt.Sprintf("batch_retain.sub_batch.%d", sub.Index))
		subDoc := req.DocumentID
		if subDoc == "" && len(sub.Contents) == 1 {
			subDoc, _ = get(sub.Contents[0], "document_id").(string)
		}
		offset := 0
		first := sub.Index == 1 || slices.ContainsFunc(sub.Contents, named)
		if subDoc != "" {
			var seen bool
			offset, seen = chunkOffsets[subDoc]
			first = !seen
			n := sub.ChunkCount
			if first {
				n += prepend[subDoc]
			}
			chunkOffsets[subDoc] = offset + n
		}
		pending = append(pending, start(sub, offset, first))
		// The later slices of a document build on the row its first slice writes.
		if sub.Index == 1 || first && sub.DocumentBody != nil {
			if err := collectAll(); err != nil {
				return Result{}, err
			}
			continue
		}
		for len(pending) >= concurrency {
			mu.Lock()
			idx := -1
			for idx < 0 {
				for i, p := range pending {
					if p.done {
						idx = i
						break
					}
				}
				if idx < 0 {
					cond.Wait()
				}
			}
			mu.Unlock()
			done := pending[idx]
			pending = slices.Delete(pending, idx, idx+1)
			if done.err != nil {
				return abort(done.err)
			}
			collected = append(collected, done.out)
		}
	}
	if err := collectAll(); err != nil {
		return Result{}, err
	}
	slices.SortStableFunc(collected, func(a, b subOutcome) int { return a.index - b.index })
	res := Result{MemoryIDs: make([][]string, len(items)), Cancelled: cancelled}
	for i := range res.MemoryIDs {
		res.MemoryIDs[i] = []string{}
	}
	zero := 0
	res.ProcessedContentTokens = &zero
	for _, o := range collected {
		for si, origin := range o.origins {
			if si < len(o.res.MemoryIDs) {
				res.MemoryIDs[origin] = append(res.MemoryIDs[origin], o.res.MemoryIDs[si]...)
			}
		}
		res.Usage = res.Usage.Add(o.res.Usage)
		res.ProcessedContentTokens = mergeProcessed(res.ProcessedContentTokens, o.res.ProcessedContentTokens)
	}
	return res, nil
}

// appendBases reads the stored text of each append's document: the body an oversized append
// extends, and how many chunks it already holds.
func (s *Service) appendBases(ctx context.Context, bankID string, items []pipeline.Item, c split.Chunking) (map[string]int, map[string]string, error) {
	var docs []string
	for _, it := range items {
		d, _ := get(it, "document_id").(string)
		if get(it, "update_mode") == "append" && d != "" && !slices.Contains(docs, d) {
			docs = append(docs, d)
		}
	}
	slices.Sort(docs)
	prepend, base := map[string]int{}, map[string]string{}
	store := pg.New(s.Engine.Names)
	maxAtt := c.MaxAttachmentsPerChunk
	for _, d := range docs {
		conn, err := s.acquire(ctx)
		if err != nil {
			return nil, nil, err
		}
		text, err := store.DocumentOriginalText(ctx, conn.Conn, bankID, d)
		conn.Release()
		if err != nil {
			return nil, nil, err
		}
		if text != nil && *text != "" {
			base[d] = *text
			prepend[d] = len(chunking.ChunkText(*text, c.ChunkSize,
				chunking.Options{StructuredChunkSize: c.StructuredChunkSize, MaxAttachmentsPerChunk: &maxAtt}))
		}
	}
	return prepend, base, nil
}

// thousands is n with comma digit groups.
func thousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if neg {
		return "-" + s
	}
	return s
}

// autoConsolidates is the post-insert gate: a fact insert queues consolidation only when the bank
// has observations and auto-consolidation on.
func autoConsolidates(cfg interface{ Get(string) any }) bool {
	return pyval.Truthy(cfg.Get("enable_observations")) && pyval.Truthy(cfg.Get("enable_auto_consolidation"))
}

// SubmitPostInsertMaintenance queues what every fact insert queues: consolidation when the bank
// has observations and auto-consolidation on, graph maintenance, and the vector-index plan.
// Submit failures are logged; only reading the configuration can fail the retain.
func (s *Service) SubmitPostInsertMaintenance(ctx context.Context, bankID string, rc *engine.RequestContext) error {
	e := s.Engine
	res, err := e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return err
	}
	if autoConsolidates(res) {
		if _, err := submit.Consolidation(ctx, e, rc, bankID, submit.ConsolidationOptions{}); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("Failed to submit consolidation task for bank %s: %v", bankID, err))
		}
	}
	if _, err := submit.GraphMaintenance(ctx, e, rc, bankID, nil, false); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit graph maintenance task for bank %s: %v", bankID, err))
	}
	if _, err := submit.VectorIndexMaintenance(ctx, e, rc, bankID, true); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit vector index maintenance after retain for bank %s: %v", bankID, err))
	}
	return nil
}
