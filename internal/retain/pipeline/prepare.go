package pipeline

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/split"
	"github.com/nkopylov/hindsight-go-port/internal/retain/store"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
)

// AppendBaseAbsent is the append base of an append whose document had no row; a nil base is
// not an append (or a row with no content hash).
const AppendBaseAbsent = "__absent__"

// Request is one retain_batch call.
type Request struct {
	BankID           string
	RC               *engine.RequestContext
	Items            []Item
	DocumentID       string
	IsFirstBatch     bool
	DocumentTags     []string
	OperationID      string
	FullDocumentBody *string
	DefaultTimezone  string

	// The write path (RetainBatch) reads the rest.
	Settings         *Settings
	FactTypeOverride string
	DocumentBodyHash *string
	ChunkIndexOffset int
	// Outbox is written once, on the transaction that commits the retain's last facts.
	Outbox OutboxFunc
	// OutboxFactory, when set, gives each document of a fanned-out call its own outbox.
	OutboxFactory func(items []Item) OutboxFunc
}

// Group is one document of a call that carries several: its items in call order and their
// positions in the call.
type Group struct {
	DocumentID string
	Items      []Item
	Origins    []int
}

// Prep is a retain_batch call up to extraction. With Groups set the call fans out: each group
// runs as its own call with its DocumentID, in order (P2-DV-3), and MergeGroups joins the
// results. With Stale set the document moved on since the call started and nothing is written.
type Prep struct {
	StartTime      time.Time
	Groups         []Group
	DocumentID     string
	Items          []Item
	Contents       []Content
	UpdateMode     string
	IsAppend       bool
	AppendBaseHash *string
	// AppendSplit is the stored body and the appended text of an append merged into one item.
	AppendSplit *AppendSplit
	// AppendOperationIDs are the queued appends whose text this call adds; their marks are written
	// with the body.
	AppendOperationIDs []string
	// AppendResumes is an append whose text the stored body already holds: it adds none.
	AppendResumes  bool
	ForceReextract bool
	DeltaFullBody  *string
	Stale          bool
	// Kept are the call positions of the items the memory_defense policy let through, nil when it
	// dropped none.
	Kept []int
}

// Result is what one retain_batch call produced: the unit ids per submitted item, the LLM usage
// and the content tokens extraction actually read (nil when unknown).
type Result struct {
	MemoryIDs              [][]string
	Usage                  llm.TokenUsage
	ProcessedContentTokens *int
}

// StaleResult is the result of a stale call: no ids, no usage, 0 tokens processed.
func StaleResult(n int) Result {
	zero := 0
	return Result{MemoryIDs: make([][]string, n), ProcessedContentTokens: &zero}
}

// batchGroups is how many documents of one call wait for their batches at once, as in Hindsight.
const batchGroups = 8

// runGroups runs the n groups in order, at most limit at once, and returns the first failure. A failure
// does not stop the groups after it, which still write their documents (P2-DV-3); a done ctx does.
func runGroups(ctx context.Context, n, limit int, run func(i int) (Result, error)) ([]Result, error) {
	results := make([]Result, n)
	var mu sync.Mutex
	var first error
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return first != nil && ctx.Err() != nil
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, limit)
	for i := range n {
		slots <- struct{}{}
		if stopped() {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			r, err := run(i)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				results[i] = r
			} else if first == nil {
				first = err
			}
		})
	}
	wg.Wait()
	return results, first
}

// MergeGroups places each group's ids at its items' call positions and sums usage and tokens in
// group order; a nil token count on any side makes the total nil.
func MergeGroups(n int, groups []Group, results []Result) Result {
	zero := 0
	out := Result{MemoryIDs: make([][]string, n), ProcessedContentTokens: &zero}
	for i, g := range groups {
		r := results[i]
		for gi, orig := range g.Origins {
			if gi < len(r.MemoryIDs) {
				out.MemoryIDs[orig] = r.MemoryIDs[gi]
			}
		}
		out.Usage = out.Usage.Add(r.Usage)
		if out.ProcessedContentTokens == nil || r.ProcessedContentTokens == nil {
			out.ProcessedContentTokens = nil
		} else {
			sum := *out.ProcessedContentTokens + *r.ProcessedContentTokens
			out.ProcessedContentTokens = &sum
		}
	}
	for i := range out.MemoryIDs {
		if out.MemoryIDs[i] == nil {
			out.MemoryIDs[i] = []string{}
		}
	}
	return out
}

// Pipeline runs retain_batch against the engine's store.
type Pipeline struct {
	Store *store.Store
	Clock clock.Clock
	IDs   *ids.Generator

	Engine   *engine.Engine
	Entities *entities.Resolver
	Embedder Embedder
	Tokens   *tokenizer.Encoding
	// WriteSlots bounds the retains in their database phase; nil: no bound.
	WriteSlots chan struct{}
	// Webhooks and Audit get the memory_defense decisions; nil: none.
	Webhooks *outbox.Manager
	Audit    *audit.Logger
}

func docID(it Item) string {
	s, _ := get(it, "document_id").(string)
	return s
}

// SplitGroups groups the items by document when the call has no document id and its items name
// more than one document, or name one next to items that name none; each item without an id gets
// a fresh document. nil when the call is one document.
func (p *Pipeline) SplitGroups(items []Item, documentID string) []Group {
	if documentID != "" {
		return nil
	}
	unique := map[string]bool{}
	allNamed := true
	for _, it := range items {
		if d := docID(it); d != "" {
			unique[d] = true
		} else {
			allNamed = false
		}
	}
	if len(unique) <= 1 && (len(unique) == 0 || allNamed) {
		return nil
	}
	var groups []Group
	at := map[string]int{}
	for i, it := range items {
		key := docID(it)
		if key == "" {
			key = p.IDs.NewUUID().String()
		}
		g, ok := at[key]
		if !ok {
			g = len(groups)
			at[key] = g
			groups = append(groups, Group{DocumentID: key})
		}
		groups[g].Items = append(groups[g].Items, it)
		groups[g].Origins = append(groups[g].Origins, i)
	}
	return groups
}

// IsStale reports whether the document was updated after the call started, compared as Python
// compares datetime.timestamp() with time.time().
func IsStale(updatedAt *time.Time, start time.Time) bool {
	if updatedAt == nil {
		return false
	}
	return float64(updatedAt.UnixMicro())/1e6 > timeTime(start)
}

func timeTime(t time.Time) float64 {
	ns := t.UnixNano()
	if ns%1_000_000_000 == 0 {
		return float64(ns / 1_000_000_000)
	}
	return float64(ns) / 1e9
}

func withContent(it Item, content string) Item {
	out := pyjson.NewOrderedMap()
	for k, v := range it.All() {
		out.Set(k, v)
	}
	out.Set("content", content)
	return out
}

func without(it Item, key string) Item {
	out := pyjson.NewOrderedMap()
	for k, v := range it.All() {
		if k != key {
			out.Set(k, v)
		}
	}
	return out
}

func contentOf(it Item) string {
	s, _ := get(it, "content").(string)
	return s
}

// Prepare runs retain_batch from its start to the point where delta or streaming takes over:
// contents, the document fan-out, the memory_defense screening, the effective document id, the append merge and the
// stale-request check.
func (p *Pipeline) Prepare(ctx context.Context, req Request) (*Prep, error) {
	prep := &Prep{StartTime: p.Clock.Now()}
	tz := pyiso.UTC
	if req.DefaultTimezone != "" {
		var err error
		if tz, err = pyiso.LoadZone(req.DefaultTimezone); err != nil {
			return nil, err
		}
	}
	items := req.Items
	contents, err := BuildContents(items, req.DocumentTags, tz, p.Clock.Now)
	if err != nil {
		return nil, err
	}
	if prep.Groups = p.SplitGroups(items, req.DocumentID); prep.Groups != nil {
		return prep, nil
	}
	if items, contents, prep.Kept, err = p.screen(ctx, req, items, contents); err != nil {
		return nil, err
	}

	effective := req.DocumentID
	if effective == "" {
		unique := map[string]bool{}
		for _, it := range items {
			if d := docID(it); d != "" {
				unique[d] = true
				effective = d
			}
		}
		if len(unique) != 1 {
			effective = ""
		}
	}
	if effective == "" && req.OperationID != "" {
		if id, ok, err := p.Store.RecoveredDocumentID(ctx, req.OperationID); err == nil && ok {
			effective = id
		}
	}
	if effective == "" {
		effective = p.IDs.NewUUID().String()
	}
	if req.OperationID != "" {
		if err := p.Store.PersistDocumentID(ctx, req.OperationID, effective); err != nil {
			slog.WarnContext(ctx, "Failed to persist document_id", "error", err)
		}
	}
	prep.DocumentID = effective

	for _, it := range items {
		if m := get(it, "update_mode"); truthy(m) {
			prep.UpdateMode, _ = m.(string)
			break
		}
	}
	for _, it := range items {
		if truthy(get(it, "force_reextract")) {
			prep.ForceReextract = true
			break
		}
	}

	prep.IsAppend = prep.UpdateMode == "append" && req.IsFirstBatch
	if prep.IsAppend {
		itemOps := make([]string, len(items))
		for i, it := range items {
			if has(it, "append_operation_id") {
				itemOps[i], _ = get(it, "append_operation_id").(string)
				items[i] = without(it, "append_operation_id")
			}
			if itemOps[i] != "" {
				prep.AppendOperationIDs = append(prep.AppendOperationIDs, itemOps[i])
			}
		}
		base, err := p.Store.ReadDocumentBase(ctx, req.BankID, effective)
		if err != nil {
			return nil, err
		}
		var existing *string
		absent := AppendBaseAbsent
		prep.AppendBaseHash = &absent
		if base != nil {
			existing, prep.AppendBaseHash = base.OriginalText, base.ContentHash
		}
		first := items[0]
		hasExisting := existing != nil && *existing != ""
		nItems := len(items)
		if hasExisting && len(prep.AppendOperationIDs) > 0 {
			applied, err := p.Store.AppliedAppendOperations(ctx, prep.AppendOperationIDs, effective)
			if err != nil {
				return nil, err
			}
			var kept []Item
			for i, it := range items {
				if !applied[canonicalUUID(itemOps[i])] {
					kept = append(kept, it)
				}
			}
			items = kept
			prep.AppendResumes = len(items) == 0
		}
		if hasExisting {
			items = append([]Item{without(withContent(first, *existing), "attachment_filenames")}, items...)
		}
		if len(items) > 1 {
			parts := make([]string, len(items))
			for i, it := range items {
				parts[i] = contentOf(it)
			}
			text, ok := split.MergeJSONArrayParts(parts)
			if !ok && req.FullDocumentBody == nil && SameFieldsButContent(items) {
				text, ok = split.JoinDocumentParts(parts), true
			}
			if ok {
				m := withContent(first, text)
				names := pyjson.NewOrderedMap()
				for _, it := range items {
					if fn, isMap := get(it, "attachment_filenames").(*pyjson.OrderedMap); isMap {
						for k, v := range fn.All() {
							names.Set(k, v)
						}
					}
				}
				if names.Len() > 0 {
					m.Set("attachment_filenames", names)
				}
				items = []Item{m}
				if hasExisting && req.FullDocumentBody == nil {
					prep.AppendSplit = &AppendSplit{StoredBody: *existing, Tail: split.JoinDocumentParts(parts[1:])}
				}
			}
		} else if prep.AppendResumes && hasExisting && req.FullDocumentBody == nil {
			prep.AppendSplit = &AppendSplit{StoredBody: *existing}
		}
		if hasExisting || len(items) != nItems {
			if contents, err = BuildContents(items, req.DocumentTags, tz, p.Clock.Now); err != nil {
				return nil, err
			}
		}
		if hasExisting && req.FullDocumentBody != nil {
			if err := AssertAppendExtendsStoredBody(existing, *req.FullDocumentBody, effective); err != nil {
				return nil, err
			}
		}
	}
	prep.Items, prep.Contents = items, contents

	updatedAt, err := p.Store.DocumentUpdatedAt(ctx, req.BankID, effective)
	if err != nil {
		return nil, err
	}
	if IsStale(updatedAt, prep.StartTime) {
		if prep.IsAppend {
			return nil, &ConcurrentAppendConflictError{Msg: "Document " + effective +
				" was updated by a concurrent retain after this append read its content"}
		}
		prep.Stale = true
		return prep, nil
	}
	if prep.UpdateMode != "append" {
		prep.DeltaFullBody = req.FullDocumentBody
	}
	return prep, nil
}

func canonicalUUID(s string) string {
	if u, err := uuid.Parse(s); err == nil {
		return u.String()
	}
	return s
}
