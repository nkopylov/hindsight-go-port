package consolidation

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	cprompts "github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const (
	closestShown       = 3
	prepareConcurrency = 8
)

// Memory is one unconsolidated fact of a batch.
type Memory struct {
	ID                                                 string
	Text                                               string
	Tags                                               []string
	EventDate, OccurredStart, OccurredEnd, MentionedAt *time.Time
	// UpdatedAt is the row's updated_at as the batch read it; nil skips its stale check.
	UpdatedAt *time.Time
}

func (m Memory) times() cprompts.Times {
	return cprompts.Times{OccurredStart: timeAny(m.OccurredStart), OccurredEnd: timeAny(m.OccurredEnd), MentionedAt: timeAny(m.MentionedAt)}
}

func (m Memory) sourceFields() core.SourceFields {
	return core.SourceFields{EventDate: timeAny(m.EventDate), OccurredStart: timeAny(m.OccurredStart),
		OccurredEnd: timeAny(m.OccurredEnd), MentionedAt: timeAny(m.MentionedAt), Tags: m.Tags}
}

func timeAny(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// PrepareStore is the store surface of the prepare phase.
type PrepareStore interface {
	CountObservationsWithTags(ctx context.Context, c *tx.Conn, bankID string, tags []string) (int64, error)
	LiveSourceIDs(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) (map[string]bool, error)
	RecordConsolidationOutage(ctx context.Context, c *tx.Conn, bankID, unitID string, now time.Time, minInterval time.Duration) (int, error)
}

// outageCountInterval is the operation retry's backoff cap (tasks.ConsolidationRetryBackoff): a
// fact's outage count goes up at most once per this long.
const outageCountInterval = 1800 * time.Second

// Pass is what one batch's prepare phase runs on.
type Pass struct {
	BankID string
	RC     *engine.RequestContext
	// Engine runs the hooks of the operation validator; nil runs none.
	Engine *engine.Engine
	// Config is the bank's configuration; the batch narrows it to its scope.
	Config *Config
	// LLM is bound to the consolidation run; DedupLLM to its dedup run (unused when dedup is off).
	LLM, DedupLLM LLM
	Embed         Embedder
	Recall        func(ctx context.Context, r pipeline.Request) (*pipeline.Result, error)
	Probe         ProbeFunc
	// Decision settles restatements and chatter before the LLM; nil leaves every fact to it.
	Decision *decision.Model
	Store    PrepareStore
	// Acquire lends a connection outside any transaction.
	Acquire func(ctx context.Context) (*tx.Conn, func(), error)
	// Sleep waits between LLM attempts; nil sleeps on the context.
	Sleep func(ctx context.Context, d time.Duration) error

	// Writes is the store surface of the write transaction (Process only).
	Writes WriteStore
	// Clock stamps consolidated_at and a new observation's missing dates; nil is the real clock.
	Clock clock.Clock
	// Changes collects the observation writes for the document history; nil collects nothing.
	Changes *history.ObservationChanges
	// AssertBankAlive fails the transaction when the job's bank was deleted; nil checks nothing.
	AssertBankAlive func(ctx context.Context, c *tx.Conn, bankID string) error
	// Perf collects the batch's timings and LLM counters; nil collects nothing.
	Perf *Perf

	consolidate func(ctx context.Context, b *Batcher, memories []BatchMemory) (*BatchLLMResult, error)
	transact    func(ctx context.Context, f func(ctx context.Context, c *tx.Conn) error) error
}

// PreparedDelete is a delete checked against the recall pool.
type PreparedDelete struct {
	ObservationID string
	IsMerge       bool
	// MergedInto is the pooled merge target; nil for a plain delete or an unnamed target.
	MergedInto *string
}

// PreparedUpdate is an update with its sources resolved, its text embedded and its dedup verdict.
type PreparedUpdate struct {
	Update *core.UpdateAction
	Model  *recall.RetrievalResult
	// ModelSourceFactIDs are the observation's source ids as its recall returned them.
	ModelSourceFactIDs []string
	SourceMems         []Memory
	SourceMemoryIDs    []string
	SourceFactTags     []string
	SourceBounds       core.TemporalBounds
	Embedding          string
	Dedup              *DedupOutcome
}

// PreparedCreate is a create with its sources resolved, its text embedded and its dedup verdict.
type PreparedCreate struct {
	Text            string
	SourceMems      []Memory
	SourceMemoryIDs []string
	SourceFactTags  []string
	Agg             core.SourceAggregation
	Embedding       string
	Dedup           *DedupOutcome
}

// Prepared is a batch's connection-free half: everything its write transaction applies.
type Prepared struct {
	FactTags         []string
	Config           *Config
	MaxObs           int64
	RemainingSlots   *int
	Pool             []*recall.RetrievalResult
	LLM              *BatchLLMResult
	HonoredSkips     []string
	Triage           *Triage
	Deletes          []PreparedDelete
	Updates          []*PreparedUpdate
	Creates          []*PreparedCreate
	DedupEnabled     bool
	ObservationsByID map[string]*recall.RetrievalResult
	// SourceFactIDsByID are the pooled observations' source ids from their recall.
	SourceFactIDsByID map[string][]string
}

// gatherOrCancel runs fs concurrently, at most limit at once (0: no limit); the first error
// cancels the rest and is returned.
func gatherOrCancel(ctx context.Context, n, limit int, f func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if limit <= 0 {
		limit = n
	}
	sem := make(chan struct{}, max(limit, 1))
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if err := f(ctx, i); err != nil {
				once.Do(func() { first = err; cancel() })
			}
		}()
	}
	wg.Wait()
	if first == nil {
		first = ctx.Err()
	}
	return first
}

func (p *Pass) withConn(ctx context.Context, f func(c *tx.Conn) error) error {
	c, release, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return f(c)
}

// Prepare runs a batch up to its write transaction: the fact embeddings, one recall per fact, the
// scope's capacity, the LLM call and the checked, embedded and adjudicated actions.
// obsTagsOverride non-nil scopes the pass to those tags instead of the facts' own.
func (p *Pass) Prepare(ctx context.Context, memories []Memory, obsTagsOverride []string) (*Prepared, error) {
	factTags := obsTagsOverride
	if factTags == nil {
		factTags = []string{}
		if len(memories) > 0 && len(memories[0].Tags) > 0 {
			factTags = memories[0].Tags
		}
	}
	cfg, err := p.Config.ForScope(factTags)
	if err != nil {
		return nil, err
	}
	out := &Prepared{FactTags: factTags, Config: cfg, Deletes: []PreparedDelete{}, Updates: []*PreparedUpdate{},
		Creates: []*PreparedCreate{}, ObservationsByID: map[string]*recall.RetrievalResult{}, Pool: []*recall.RetrievalResult{},
		SourceFactIDsByID: map[string][]string{}}

	texts := make([]string, len(memories))
	for i, m := range memories {
		texts[i] = m.Text
	}
	queryVecs, err := p.Embed.Embed(ctx, texts, embeddings.Query)
	if err != nil {
		return nil, err
	}
	if len(queryVecs) != len(memories) {
		return nil, fmt.Errorf("zip() argument 2 is shorter than argument 1")
	}
	settings := pipeline.ConsolidationSettings{RecallBudget: cfg.RecallBudget, MaxTokens: cfg.RecallMaxTokens,
		SourceFactsMaxTokens:               int(cfg.Scope.ConsolidationSourceFactsMaxTokens),
		SourceFactsMaxTokensPerObservation: int(cfg.Scope.ConsolidationSourceFactsMaxTokensPerObservation)}
	recalls := make([]*pipeline.Result, len(memories))
	recallStart := clock.MonoNow()
	err = gatherOrCancel(ctx, len(memories), 0, func(ctx context.Context, i int) error {
		tagList := obsTagsOverride
		if tagList == nil {
			tagList = memories[i].Tags
			if tagList == nil {
				tagList = []string{}
			}
		}
		span := tracing.StartLeaf(ctx, "hindsight.consolidation_recall")
		if span.Recording() {
			span.SetStr("hindsight.bank_id", p.BankID)
			span.SetStr("hindsight.query", pyfmt.Slice(memories[i].Text, 0, 100))
			span.SetStr("hindsight.fact_type", "observation")
		}
		defer span.End()
		r, err := p.Recall(ctx, pipeline.ConsolidationRequest(p.RC, p.BankID, memories[i].Text, tagList, settings, queryVecs[i]))
		recalls[i] = r
		return err
	})
	if err != nil {
		return nil, err
	}
	p.Perf.since("recall", recallStart)

	sourceFacts := map[string]cprompts.SourceFact{}
	var observations []cprompts.Observation
	for _, r := range recalls {
		for _, f := range r.Facts {
			if _, seen := out.ObservationsByID[f.ID]; seen {
				continue
			}
			out.ObservationsByID[f.ID] = f.RetrievalResult
			out.SourceFactIDsByID[f.ID] = f.SourceFactIDs
			out.Pool = append(out.Pool, f.RetrievalResult)
			observations = append(observations, cprompts.Observation{ID: f.ID, Text: f.Text, SourceFactIDs: f.SourceFactIDs,
				Times: cprompts.Times{OccurredStart: timeAny(f.OccurredStart), OccurredEnd: timeAny(f.OccurredEnd), MentionedAt: timeAny(f.MentionedAt)}})
		}
		for _, sf := range r.SourceFacts {
			sourceFacts[sf.ID] = cprompts.SourceFact{Text: sf.Text,
				Times: cprompts.Times{OccurredStart: timeAny(sf.OccurredStart), OccurredEnd: timeAny(sf.OccurredEnd), MentionedAt: timeAny(sf.MentionedAt)}}
		}
	}

	if out.MaxObs, err = core.EffectiveScopeLimit(&cfg.Scope, factTags); err != nil {
		return nil, err
	}
	if out.MaxObs >= 0 && len(factTags) > 0 {
		var count int64
		if out.MaxObs > 0 {
			if err := p.withConn(ctx, func(c *tx.Conn) error {
				count, err = p.Store.CountObservationsWithTags(ctx, c, p.BankID, factTags)
				return err
			}); err != nil {
				return nil, err
			}
		}
		remaining := int(max(out.MaxObs-count, 0))
		out.RemainingSlots = &remaining
		if remaining == 0 {
			r, _ := pyfmt.Repr(stringsAny(factTags))
			slog.Info(fmt.Sprintf("[CONSOLIDATION] bank=%s scope=%s at observation limit (%d/%d), only updates/deletes allowed",
				p.BankID, r, count, out.MaxObs))
		}
	}

	closest := make(map[string][]string, len(memories))
	out.Triage = &Triage{}
	if p.Decision != nil && cfg.UseDecisionModel && len(memories) > 0 {
		mission := cfg.Scope.ObservationsMission != nil && pyfmt.Strip(*cfg.Scope.ObservationsMission) != ""
		if out.Triage, err = triage(ctx, p.Decision, memories, recalls, mission); err != nil {
			return nil, err
		}
	}
	batch := make([]BatchMemory, 0, len(memories))
	for i, m := range memories {
		ids := []string{}
		for k, f := range recalls[i].Facts {
			if k == closestShown {
				break
			}
			ids = append(ids, f.ID)
		}
		closest[m.ID] = ids
		if !out.Triage.settled(m.ID) {
			batch = append(batch, BatchMemory{ID: m.ID, Text: m.Text, Times: m.times()})
		}
	}
	if len(batch) > 0 {
		b := &Batcher{LLM: p.LLM, Config: cfg, Sleep: p.Sleep}
		llmStart := clock.MonoNow()
		if p.consolidate != nil {
			out.LLM, err = p.consolidate(ctx, b, batch)
		} else {
			out.LLM, err = b.ConsolidateBatch(ctx, batch, observations, sourceFacts, out.RemainingSlots, int(out.MaxObs), closest)
		}
		if err != nil {
			return nil, err
		}
		p.Perf.since("llm", llmStart)
		p.Perf.llmCall(out.LLM)
		if out.LLM.Outage != nil {
			if err := p.recordOutage(ctx, cfg, batch[0].ID, out.LLM.Outage); err != nil {
				return nil, err
			}
		}
	} else {
		out.LLM = &BatchLLMResult{Creates: []*core.CreateAction{}, Updates: []*core.UpdateAction{}, Deletes: []core.DeleteAction{}, Skips: []core.SkipAction{}}
	}
	out.HonoredSkips = settleSkips(out.LLM)
	if !out.LLM.Failed && len(out.Triage.Restates) > 0 {
		textByID := make(map[string]string, len(out.Pool))
		for _, o := range out.Pool {
			textByID[o.ID] = o.Text
		}
		out.Triage.addTo(out.LLM, textByID)
	}

	out.DedupEnabled = DedupActive(cfg)
	dedup := &Dedup{BankID: p.BankID, Config: cfg, LLM: p.DedupLLM, Embed: p.Embed, Probe: p.Probe}

	updated := map[string]bool{}
	for _, u := range out.LLM.Updates {
		updated[u.ObservationID] = true
	}
	for _, d := range out.LLM.Deletes {
		if updated[d.ObservationID] {
			slog.Warn(fmt.Sprintf("Batch consolidation: dropped delete of observation %s — the same response updates it", d.ObservationID))
			continue
		}
		if _, ok := out.ObservationsByID[d.ObservationID]; !ok {
			slog.Debug(fmt.Sprintf("Batch consolidation: rejected delete — observation %s not in unioned recall", d.ObservationID))
			continue
		}
		var target *string
		if d.MergedInto != nil {
			if _, ok := out.ObservationsByID[*d.MergedInto]; ok && *d.MergedInto != d.ObservationID {
				t := *d.MergedInto
				target = &t
			}
		}
		out.Deletes = append(out.Deletes, PreparedDelete{ObservationID: d.ObservationID,
			IsMerge: d.MergedInto != nil && *d.MergedInto != "", MergedInto: target})
	}

	memByID := make(map[string]Memory, len(memories))
	ids := make([]string, len(memories))
	for i, m := range memories {
		memByID[m.ID] = m
		ids[i] = m.ID
	}
	live := map[string]bool{}
	if len(ids) > 0 {
		if err := p.withConn(ctx, func(c *tx.Conn) error {
			live, err = p.Store.LiveSourceIDs(ctx, c, p.BankID, ids)
			return err
		}); err != nil {
			return nil, err
		}
	}
	resolve := func(factIDs []string) ([]Memory, []string) {
		var mems []Memory
		var mids []string
		for _, fid := range factIDs {
			if m, ok := memByID[fid]; ok {
				mems = append(mems, m)
				mids = append(mids, m.ID)
			}
		}
		return mems, mids
	}
	anyLive := func(mids []string) bool {
		for _, id := range mids {
			if live[id] {
				return true
			}
		}
		return false
	}
	aggregate := func(mems []Memory) (core.SourceAggregation, error) {
		fields := make([]core.SourceFields, len(mems))
		for i, m := range mems {
			fields[i] = m.sourceFields()
		}
		return core.AggregateSourceFields(fields, factTags)
	}

	for _, u := range out.LLM.Updates {
		if pyfmt.Strip(u.Text) == "" {
			slog.Warn("[CONSOLIDATION] discarded observation UPDATE: empty text")
			continue
		}
		mems, mids := resolve(u.SourceFactIDs)
		if len(mems) == 0 {
			logUnresolvedAction("update", u.SourceFactIDs, u.Text)
			p.Perf.unresolved()
			continue
		}
		model, ok := out.ObservationsByID[u.ObservationID]
		if !ok {
			slog.Warn(fmt.Sprintf("Batch consolidation: rejected update — observation %s not in the recall pool", u.ObservationID))
			continue
		}
		agg, err := aggregate(mems)
		if err != nil {
			return nil, err
		}
		if !anyLive(mids) {
			slog.Debug(fmt.Sprintf("Update skipped: all %d source memories for observation %s were deleted before embedding", len(mids), u.ObservationID))
			continue
		}
		out.Updates = append(out.Updates, &PreparedUpdate{Update: u, Model: model, ModelSourceFactIDs: out.SourceFactIDsByID[u.ObservationID], SourceMems: mems, SourceMemoryIDs: mids,
			SourceFactTags: agg.Tags, SourceBounds: agg.TemporalBounds})
	}

	shownByText := map[string]string{}
	for _, o := range out.Pool {
		shownByText[core.NormObsText(o.Text)] = o.ID
	}
	updateTexts := map[string]bool{}
	for _, u := range out.LLM.Updates {
		if u.Text != "" {
			updateTexts[core.NormObsText(u.Text)] = true
		}
	}
	for _, c := range out.LLM.Creates {
		if pyfmt.Strip(c.Text) == "" {
			slog.Warn("[CONSOLIDATION] discarded observation CREATE: empty text")
			continue
		}
		mems, mids := resolve(c.SourceFactIDs)
		if len(mems) == 0 {
			logUnresolvedAction("create", c.SourceFactIDs, c.Text)
			p.Perf.unresolved()
			continue
		}
		agg, err := aggregate(mems)
		if err != nil {
			return nil, err
		}
		if dup := DuplicateCreateTarget(c.Text, shownByText, updateTexts); dup != "" {
			reason := c.Reason
			if reason == "" {
				reason = "(none given)"
			}
			r, _ := pyfmt.Repr(reason)
			slog.Warn(fmt.Sprintf("[CONSOLIDATION] dropped duplicate observation CREATE — verbatim match of %s; llm_reason=%s", dup, r))
			continue
		}
		if !anyLive(mids) {
			slog.Debug(fmt.Sprintf("Create skipped: all %d source memories were deleted before embedding", len(mids)))
			continue
		}
		out.Creates = append(out.Creates, &PreparedCreate{Text: c.Text, SourceMems: mems, SourceMemoryIDs: mids,
			SourceFactTags: agg.Tags, Agg: agg})
	}

	actionTexts := make([]string, 0, len(out.Updates)+len(out.Creates))
	for _, u := range out.Updates {
		actionTexts = append(actionTexts, u.Update.Text)
	}
	for _, c := range out.Creates {
		actionTexts = append(actionTexts, c.Text)
	}
	vectors, err := p.embedObservationTexts(ctx, actionTexts)
	if err != nil {
		return nil, err
	}
	for _, u := range out.Updates {
		u.Embedding = vectors[u.Update.Text]
	}
	for _, c := range out.Creates {
		c.Embedding = vectors[c.Text]
	}

	if out.DedupEnabled {
		err = gatherOrCancel(ctx, len(out.Updates), prepareConcurrency, func(ctx context.Context, i int) error {
			u := out.Updates[i]
			if u.Embedding == "" {
				return nil
			}
			o, err := dedup.Adjudicate(ctx, u.Update.Text, u.Embedding, u.SourceFactTags, u.Update.ObservationID)
			u.Dedup = &o
			return err
		})
		if err != nil {
			return nil, err
		}
		err = gatherOrCancel(ctx, len(out.Creates), prepareConcurrency, func(ctx context.Context, i int) error {
			c := out.Creates[i]
			o, err := dedup.Adjudicate(ctx, c.Text, c.Embedding, c.SourceFactTags, "")
			c.Dedup = &o
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if err := p.review(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// embedObservationTexts embeds the distinct texts in one call, keyed by text to the vector literal.
func (p *Pass) embedObservationTexts(ctx context.Context, texts []string) (map[string]string, error) {
	seen := map[string]bool{}
	var unique []string
	for _, t := range texts {
		if !seen[t] {
			seen[t] = true
			unique = append(unique, t)
		}
	}
	out := map[string]string{}
	if len(unique) == 0 {
		return out, nil
	}
	start := clock.MonoNow()
	vecs, err := p.Embed.Embed(ctx, unique, embeddings.Document)
	if err != nil {
		return nil, err
	}
	p.Perf.since("embedding", start)
	if len(vecs) != len(unique) {
		return nil, fmt.Errorf("zip() argument 2 is shorter than argument 1")
	}
	for i, t := range unique {
		out[t] = pyfmt.ReprFloatList(vecs[i])
	}
	return out, nil
}

// settleSkips is the fact ids the response's skips settle: a skip of a fact another action cites
// settles nothing. Sorted.
func settleSkips(r *BatchLLMResult) []string {
	cited := map[string]bool{}
	for _, c := range r.Creates {
		for _, f := range c.SourceFactIDs {
			cited[f] = true
		}
	}
	for _, u := range r.Updates {
		for _, f := range u.SourceFactIDs {
			cited[f] = true
		}
	}
	set := map[string]bool{}
	for _, s := range r.Skips {
		if !cited[s.FactID] {
			set[s.FactID] = true
		}
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func logUnresolvedAction(kind string, sourceFactIDs []string, text string) {
	ids, _ := pyfmt.Repr(stringsAny(sourceFactIDs))
	if r := []rune(text); len(r) > 200 {
		text = string(r[:200])
	}
	t, _ := pyfmt.Repr(text)
	upper := map[string]string{"update": "UPDATE", "create": "CREATE"}[kind]
	slog.Warn(fmt.Sprintf("[CONSOLIDATION] discarded observation %s: none of its source_fact_ids %s is a fact in this batch; text=%s",
		upper, ids, t))
}

func stringsAny(xs []string) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// recordOutage counts a provider outage against the batch's single fact and returns the outage
// while the fact is under the bound, so the operation is retried later; past it the fact fails.
func (p *Pass) recordOutage(ctx context.Context, cfg *Config, factID string, outage error) error {
	c, release, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	outages, err := p.Store.RecordConsolidationOutage(ctx, c, p.BankID, factID, p.now(), outageCountInterval)
	release()
	if err != nil {
		return err
	}
	if outages < cfg.MaxOutageRetries {
		slog.ErrorContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s fact %s failed on a provider outage (%d/%d); retrying the operation "+
			"later instead of marking it failed. Last error: %s", p.BankID, factID, outages, cfg.MaxOutageRetries, pyerrors.Str(outage)))
		return outage
	}
	slog.ErrorContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s fact %s failed on a provider outage in %d runs; marking it failed so "+
		"the rest of the bank can move on. Last error: %s", p.BankID, factID, outages, pyerrors.Str(outage)))
	return nil
}
