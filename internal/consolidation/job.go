package consolidation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/documents/history"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/worker/stage"
)

const (
	// countLimit floors the count of unconsolidated facts the job reports and gates on.
	countLimit = 100_000
	// fairFetchOverfetch is how many rounds' worth of candidates a fair fetch reads.
	fairFetchOverfetch = 5
	// maxReasks is how often a fact a response left unaddressed is asked again.
	maxReasks = 2
)

var sourceFactTypes = []string{"experience", "world"}

// StatusCompleted, StatusDisabled, StatusBankNotFound and StatusNoNewMemories are the other
// statuses a job ends with.
const (
	StatusCompleted     = "completed"
	StatusDisabled      = "disabled"
	StatusBankNotFound  = "bank_not_found"
	StatusNoNewMemories = "no_new_memories"
)

// Settings are the run-level values a job reads from the bank's resolved configuration.
type Settings struct {
	EnableObservations      bool
	EnableAutoConsolidation bool
	BatchSize               int
	MaxMemoriesPerRound     int
	LLMBatchSize            int
	LLMParallelism          int
}

func resolvedInt(r *configresolver.Resolved, name string) (int, error) {
	switch v := r.Get(name).(type) {
	case int64:
		return int(v), nil
	case int:
		return v, nil
	case *big.Int:
		return int(v.Int64()), nil
	case bool:
		if v {
			return 1, nil
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("consolidation: config %s is a %T", name, v)
	}
}

// SettingsFromResolved reads a bank's run-level settings.
func SettingsFromResolved(r *configresolver.Resolved) (Settings, error) {
	s := Settings{EnableObservations: pyval.Truthy(r.Get("enable_observations")),
		EnableAutoConsolidation: pyval.Truthy(r.Get("enable_auto_consolidation")),
		BatchSize:               r.Static.ConsolidationBatchSize}
	var err error
	if s.MaxMemoriesPerRound, err = resolvedInt(r, "consolidation_max_memories_per_round"); err != nil {
		return s, err
	}
	if s.LLMBatchSize, err = resolvedInt(r, "consolidation_llm_batch_size"); err != nil {
		return s, err
	}
	if s.LLMParallelism, err = resolvedInt(r, "consolidation_llm_parallelism"); err != nil {
		return s, err
	}
	return s, nil
}

// JobStore is the store surface of the job loop.
type JobStore interface {
	CountUnconsolidated(ctx context.Context, c *tx.Conn, bankID string, factTypes []string, scopes [][]string, limit int) (int64, error)
	FindUnconsolidated(ctx context.Context, c *tx.Conn, bankID string, factTypes []string, limit int, scopeTags []string) ([]pg.StoredMemory, error)
	MarkConsolidated(ctx context.Context, c *tx.Conn, bankID string, unitIDs []uuid.UUID, when *time.Time, failed bool) error
	GetMemories(ctx context.Context, c *tx.Conn, bankID string, unitIDs []string) ([]pg.StoredMemory, error)
}

// MentalModelRefreshTrigger queues a refresh of every mental model of the bank that refreshes
// after consolidation and that this run made stale; consolidatedTags nil means only untagged
// facts were consolidated. It returns how many refreshes it queued.
type MentalModelRefreshTrigger func(ctx context.Context, rc *engine.RequestContext, bankID string, consolidatedTags []string) (int, error)

// TraceAttacher maps a finished run's memory ids onto its LLM trace rows.
type TraceAttacher interface {
	AttachMemoryIDs(ctx context.Context, tc *llm.TraceContext, created, source []string)
}

// Request is one consolidation run of a bank.
type Request struct {
	BankID      string
	OperationID string
	RC          *engine.RequestContext
	// ObservationScopes nil is unscoped; otherwise only facts whose tags contain a scope run.
	ObservationScopes [][]string
	// PendingRefreshTags are the tags earlier rounds of this chain consolidated; nil is none.
	PendingRefreshTags []string
	CallerRequested    bool
}

// Runner runs consolidation jobs on an engine.
type Runner struct {
	Engine *engine.Engine
	Store  JobStore
	// NewPass builds the pass the run's batches copy: the bank configuration cfg and the LLMs
	// bound to the run. Each batch runs on a copy with its own Changes and Perf.
	NewPass func(ctx context.Context, bankID string, rc *engine.RequestContext, cfg *Config) (*Pass, error)
	// RefreshMentalModels runs after a drained chain; nil reads the candidate models and queues none.
	RefreshMentalModels MentalModelRefreshTrigger
	// Recorder patches the run's created and consumed memory ids onto its LLM trace; nil skips it.
	Recorder TraceAttacher

	resolve  func(ctx context.Context, bankID string) (*Config, Settings, error)
	requeue  func(ctx context.Context, rc *engine.RequestContext, bankID string, o submit.ConsolidationOptions) error
	opAlive  func(ctx context.Context, operationID string) bool
	fetched  func(rows []jobMemory)
	batchKey func(m jobMemory) ([]string, error)
}

// jobMemory is an unconsolidated fact as the job reads it.
type jobMemory struct {
	Memory
	CreatedAt         *time.Time
	ObservationScopes any
}

func (r *Runner) acquire(ctx context.Context) (*tx.Conn, func(), error) {
	st := &r.Engine.Config.Static
	c, err := r.Engine.Pool.AcquireWithRetry(ctx, time.Duration(st.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return nil, nil, err
	}
	return c.Conn, c.Release, nil
}

func (r *Runner) withConn(ctx context.Context, f func(c *tx.Conn) error) error {
	c, release, err := r.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	return f(c)
}

func (r *Runner) configure(ctx context.Context, bankID string) (*Config, Settings, error) {
	if r.resolve != nil {
		return r.resolve(ctx, bankID)
	}
	resolved, err := r.Engine.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, Settings{}, err
	}
	cfg, err := ConfigFromResolved(resolved)
	if err != nil {
		return nil, Settings{}, err
	}
	s, err := SettingsFromResolved(resolved)
	return cfg, s, err
}

// Run consolidates the bank's unconsolidated facts: rounds of fetched facts, grouped by target
// scope and split into LLM batches, each batch written in its own transaction. Whatever the
// outcome, the observation writes that committed are filed under their documents' history.
func (r *Runner) Run(ctx context.Context, req Request) (*pyjson.OrderedMap, error) {
	cfg, settings, err := r.configure(ctx, req.BankID)
	if err != nil {
		return nil, err
	}
	pass, err := r.NewPass(ctx, req.BankID, req.RC, cfg)
	if err != nil {
		return nil, err
	}
	j := &job{r: r, req: req, cfg: cfg, s: settings, pass: pass, changes: history.NewObservationChanges(), perf: NewPerf(),
		start: clock.MonoNow()}
	defer history.RecordConsolidationEvents(context.WithoutCancel(ctx), r.Engine, req.BankID, req.OperationID, j.changes, j.factDocuments)
	if c, ok := pass.LLM.(*Configured); ok && c.TC != nil {
		ctx = llm.WithTraceContext(ctx, c.TC)
		if r.Recorder != nil {
			defer r.Recorder.AttachMemoryIDs(ctx, c.TC, nil, nil)
		}
	}
	return j.run(ctx)
}

type job struct {
	r       *Runner
	req     Request
	cfg     *Config
	s       Settings
	pass    *Pass
	changes *history.ObservationChanges
	perf    *Perf
	start   time.Time

	mu         sync.Mutex
	totalCount int
	cumulative jobCounters
}

type jobCounters struct {
	processed, created, updated, merged, deleted, failed int
}

func (j *job) factDocuments(ctx context.Context, unitIDs []string) (map[string]string, error) {
	out := map[string]string{}
	err := j.r.withConn(ctx, func(c *tx.Conn) error {
		facts, err := j.r.Store.GetMemories(ctx, c, j.req.BankID, unitIDs)
		for _, m := range facts {
			if m.DocumentID != nil && *m.DocumentID != "" {
				out[m.UnitID] = *m.DocumentID
			}
		}
		return err
	})
	return out, err
}

func (j *job) scopes() [][]string {
	if len(j.req.ObservationScopes) == 0 {
		return [][]string{nil}
	}
	return j.req.ObservationScopes
}

func (j *job) count(ctx context.Context, c *tx.Conn) (int, error) {
	n, err := j.r.Store.CountUnconsolidated(ctx, c, j.req.BankID, sourceFactTypes, j.scopes(), countLimit)
	return int(n), err
}

func (j *job) recount(ctx context.Context) (int, error) {
	var n int
	err := j.r.withConn(ctx, func(c *tx.Conn) error {
		var err error
		n, err = j.count(ctx, c)
		return err
	})
	return n, err
}

func (j *job) progressTotal(ctx context.Context, processed int) (int, error) {
	if processed < j.totalCount {
		return j.totalCount, nil
	}
	n, err := j.recount(ctx)
	return processed + n, err
}

func newStats() *pyjson.OrderedMap {
	s := pyjson.NewOrderedMap()
	for _, k := range []string{"memories_processed", "observations_created", "observations_updated", "observations_merged",
		"observations_deleted", "actions_executed", "skipped", "memories_failed", "llm_batch_failures", "unresolved_actions"} {
		s.Set(k, int64(0))
	}
	return s
}

func statInt(m *pyjson.OrderedMap, k string) int64 {
	v, _ := m.Get(k)
	n, _ := v.(int64)
	return n
}

func withStatus(status, bankID string, stats *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	out.Set("status", status)
	out.Set("bank_id", bankID)
	if stats != nil {
		for k, v := range stats.All() {
			out.Set(k, v)
		}
	}
	return out
}

const bankRowSQL = `
            SELECT bank_id, name
            FROM %s
            WHERE bank_id = $1
            `

func (j *job) run(ctx context.Context) (*pyjson.OrderedMap, error) {
	bankID := j.req.BankID
	llmBatchSize := max(1, j.s.LLMBatchSize)
	if !j.s.EnableObservations {
		slog.DebugContext(ctx, "Consolidation disabled for bank "+bankID)
		return withStatus(StatusDisabled, bankID, nil), nil
	}
	found := false
	err := j.r.withConn(ctx, func(c *tx.Conn) error {
		var id, name *string
		err := c.QueryRow(ctx, fmt.Sprintf(bankRowSQL, j.r.Engine.Names.Table(ctx, "banks")), bankID).Scan(&id, &name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		j.totalCount, err = j.count(ctx, c)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		slog.WarnContext(ctx, fmt.Sprintf("Bank %s not found for consolidation", bankID))
		return withStatus(StatusBankNotFound, bankID, nil), nil
	}
	if j.totalCount == 0 {
		slog.DebugContext(ctx, "No new memories to consolidate for bank "+bankID)
		out := withStatus(StatusNoNewMemories, bankID, nil)
		out.Set("memories_processed", int64(0))
		return out, nil
	}
	slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s total_unconsolidated=%d", bankID, j.totalCount))
	summary := []string{fmt.Sprintf("[1] Found %d pending memories to consolidate", j.totalCount)}

	stage.Set(ctx, "consolidation.consolidating")
	zero := 0
	j.writeProgress(ctx, "consolidating", &zero, &j.totalCount, nil)

	stats := newStats()
	consolidatedTags := map[string]bool{}
	roundLimited := j.s.MaxMemoriesPerRound > 0
	roundRemaining := j.s.MaxMemoriesPerRound
	hitRoundLimit := false
	batchNum := 0
	parallelism := max(1, j.s.LLMParallelism)
	for {
		fetchLimit := j.s.BatchSize
		if roundLimited {
			fetchLimit = min(j.s.BatchSize, roundRemaining)
		}
		var memories []jobMemory
		if err := j.r.withConn(ctx, func(c *tx.Conn) error {
			var err error
			memories, err = j.fetch(ctx, c, fetchLimit, parallelism)
			return err
		}); err != nil {
			return nil, err
		}
		if j.r.fetched != nil {
			j.r.fetched(memories)
		}
		if len(memories) == 0 {
			break
		}

		var groupKeys []string
		groups := map[string][]jobMemory{}
		for _, m := range memories {
			key, err := j.batchKey(m)
			if err != nil {
				return nil, err
			}
			k := strings.Join(key, "\x00")
			if _, ok := groups[k]; !ok {
				groupKeys = append(groupKeys, k)
			}
			groups[k] = append(groups[k], m)
		}
		var numbered [][]numberedBatch
		var groupScopes [][][]string
		for _, k := range groupKeys {
			group := groups[k]
			var batches []numberedBatch
			scopeSet := map[string][]string{}
			for i := 0; i < len(group); i += llmBatchSize {
				batchNum++
				batches = append(batches, numberedBatch{memories: group[i:min(i+llmBatchSize, len(group))], num: batchNum})
			}
			for _, m := range group {
				ws, err := core.ResolveWriteScopes(m.Tags, m.ObservationScopes)
				if err != nil {
					return nil, err
				}
				for _, s := range ws {
					scopeSet[strings.Join(core.ScopeSortKey(s), "\x00")] = core.ScopeSortKey(s)
				}
			}
			scopes := make([][]string, 0, len(scopeSet))
			for _, s := range scopeSet {
				scopes = append(scopes, s)
			}
			slices.SortFunc(scopes, slices.Compare)
			numbered = append(numbered, batches)
			groupScopes = append(groupScopes, scopes)
		}

		results, cancelled, err := j.dispatch(ctx, numbered, groupScopes, parallelism)
		if err != nil {
			return nil, err
		}
		for _, d := range results {
			for _, k := range localStatKeys {
				stats.Set(k, statInt(stats, k)+d.stats[k])
			}
			for _, t := range d.tags {
				consolidatedTags[t] = true
			}
		}
		if cancelled {
			return withStatus(StatusCancelled, bankID, stats), nil
		}
		if roundLimited {
			roundRemaining -= len(memories)
			if roundRemaining <= 0 {
				hitRoundLimit = true
				break
			}
		}
	}

	allRefresh := map[string]bool{}
	for _, t := range j.req.PendingRefreshTags {
		allRefresh[t] = true
	}
	for t := range consolidatedTags {
		allRefresh[t] = true
	}
	if j.req.OperationID != "" {
		tags, err := j.readPendingRefreshTags(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range tags {
			allRefresh[t] = true
		}
	}
	refreshTags := make([]string, 0, len(allRefresh))
	for t := range allRefresh {
		refreshTags = append(refreshTags, t)
	}
	sort.Strings(refreshTags)
	var refreshArg []string
	if len(refreshTags) > 0 {
		refreshArg = refreshTags
	}

	switch {
	case hitRoundLimit && !j.req.CallerRequested && !j.s.EnableAutoConsolidation:
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s hit round limit but auto-consolidation is disabled; not re-queuing.", bankID))
	case hitRoundLimit:
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s hit round limit of %d memories, ~%d remaining. Re-queuing consolidation.",
			bankID, j.s.MaxMemoriesPerRound, int64(j.totalCount)-statInt(stats, "memories_processed")))
		if err := j.requeue(ctx, submit.ConsolidationOptions{ObservationScopes: j.req.ObservationScopes,
			PendingRefreshTags: refreshArg, CallerRequested: j.req.CallerRequested}); err != nil {
			return nil, err
		}
	}

	summary = append(summary, fmt.Sprintf("[3] Results: %d memories -> %d actions (%d created, %d updated, %d merged, %d skipped)",
		statInt(stats, "memories_processed"), statInt(stats, "actions_executed"), statInt(stats, "observations_created"),
		statInt(stats, "observations_updated"), statInt(stats, "observations_merged"), statInt(stats, "skipped")))
	if parts := j.perf.summaryTimings(); len(parts) > 0 {
		summary = append(summary, "[4] Timing breakdown: "+strings.Join(parts, ", "))
	}
	stats.Set("llm_batch_failures", int64(j.perf.LLMBatchFailures))
	if j.perf.LLMBatchFailures > 0 {
		summary = append(summary, fmt.Sprintf("[5] WARNING: %d LLM batch attempt(s) failed and their responses were "+
			"discarded (creates, updates AND deletes alike). Facts the retry/bisection path rescued are NOT "+
			"reflected in failed_consolidation; see hindsight.consolidation.batch_failures for the "+
			"per-class breakdown.", j.perf.LLMBatchFailures))
	}
	stats.Set("unresolved_actions", int64(j.perf.Unresolved))
	if j.perf.Unresolved > 0 {
		summary = append(summary, fmt.Sprintf("[6] WARNING: %d observation create/update action(s) cited no fact id from "+
			"their batch and were discarded; their facts are counted as skipped.", j.perf.Unresolved))
	}

	if hitRoundLimit {
		stats.Set("mental_models_refreshed", int64(0))
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s deferring mental model refresh to the final round "+
			"(round limit hit; carrying %d tags forward)", bankID, len(allRefresh)))
	} else {
		stage.Set(ctx, "consolidation.refreshing_mental_models")
		processed := int(statInt(stats, "memories_processed"))
		total, err := j.progressTotal(ctx, processed)
		if err != nil {
			return nil, err
		}
		j.writeProgress(ctx, "refreshing_mental_models", &processed, &total, nil)
		trigger := j.r.RefreshMentalModels
		if trigger == nil {
			trigger = j.r.candidateModelsOnly
		}
		n, err := trigger(ctx, j.req.RC, bankID, refreshArg)
		if err != nil {
			return nil, err
		}
		stats.Set("mental_models_refreshed", int64(n))
	}
	rule := strings.Repeat("=", 60)
	slog.InfoContext(ctx, fmt.Sprintf("\n%s\nCONSOLIDATION for bank %s\n%s\n%s\nCONSOLIDATION COMPLETE: %.3fs total\n%s", rule, bankID,
		strings.Join(summary, "\n"), rule, clock.Since(j.start).Seconds(), rule))
	return withStatus(StatusCompleted, bankID, stats), nil
}

func (j *job) batchKey(m jobMemory) ([]string, error) {
	if j.r.batchKey != nil {
		return j.r.batchKey(m)
	}
	return core.BatchKey(m.Tags, m.ObservationScopes)
}

func (j *job) requeue(ctx context.Context, o submit.ConsolidationOptions) error {
	if j.r.requeue != nil {
		return j.r.requeue(ctx, j.req.RC, j.req.BankID, o)
	}
	_, err := submit.Consolidation(ctx, j.r.Engine, j.req.RC, j.req.BankID, o)
	return err
}

// fetch reads the round's candidates: per scope (or unscoped) oldest first, merged by id, then
// fair across batch keys when batches run in parallel.
func (j *job) fetch(ctx context.Context, c *tx.Conn, limit, parallelism int) ([]jobMemory, error) {
	fair := parallelism > 1
	readLimit := limit
	if fair {
		readLimit = limit * fairFetchOverfetch
	}
	var rows []pg.StoredMemory
	seen := map[string]bool{}
	for _, scope := range j.scopes() {
		got, err := j.r.Store.FindUnconsolidated(ctx, c, j.req.BankID, sourceFactTypes, readLimit, scope)
		if err != nil {
			return nil, err
		}
		for _, m := range got {
			if !seen[m.UnitID] {
				seen[m.UnitID] = true
				rows = append(rows, m)
			}
		}
	}
	sort.SliceStable(rows, func(a, b int) bool {
		x, y := rows[a].CreatedAt, rows[b].CreatedAt
		if (x == nil) != (y == nil) {
			return y == nil
		}
		return x != nil && x.Before(*y)
	})
	if fair {
		quota := int(math.Ceil(float64(limit) / float64(parallelism)))
		var err error
		rows, err = core.FairGroupSlice(rows, func(m pg.StoredMemory) ([]string, any) {
			tags := m.Tags
			if tags == nil {
				tags = []string{}
			}
			return tags, m.ObservationScopes
		}, limit, quota)
		if err != nil {
			return nil, err
		}
	} else if len(rows) > limit {
		rows = rows[:limit]
	}
	out := make([]jobMemory, len(rows))
	for i, m := range rows {
		tags := m.Tags
		if tags == nil {
			tags = []string{}
		}
		out[i] = jobMemory{Memory: Memory{ID: m.UnitID, Text: m.Text, Tags: tags, EventDate: m.EventDate,
			OccurredStart: m.OccurredStart, OccurredEnd: m.OccurredEnd, MentionedAt: m.MentionedAt, UpdatedAt: m.UpdatedAt},
			CreatedAt: m.CreatedAt, ObservationScopes: m.ObservationScopes}
	}
	return out, nil
}

type numberedBatch struct {
	memories []jobMemory
	num      int
}

// batchDeltas is what one LLM batch adds to the job.
type batchDeltas struct {
	stats     map[string]int64
	tags      []string
	cancelled bool
}

var localStatKeys = []string{"memories_processed", "observations_created", "observations_updated", "observations_merged",
	"observations_deleted", "actions_executed", "skipped", "memories_failed"}

// dispatch runs the round's groups: in parallel (bounded, each holding its write-scope locks in
// sorted order, the first error cancelling the rest) when there is more than one group and the
// parallelism allows, else one after another. A group's batches run in order and stop after a
// cancelled one.
func (j *job) dispatch(ctx context.Context, groups [][]numberedBatch, groupScopes [][][]string, parallelism int) ([]batchDeltas, bool, error) {
	runGroup := func(ctx context.Context, g []numberedBatch) ([]batchDeltas, error) {
		var out []batchDeltas
		for _, b := range g {
			d, err := j.processLLMBatch(ctx, b)
			if err != nil {
				return out, err
			}
			out = append(out, d)
			if d.cancelled {
				break
			}
		}
		return out, nil
	}
	var all []batchDeltas
	if parallelism > 1 && len(groups) > 1 {
		sem := make(chan struct{}, parallelism)
		locks := map[string]chan struct{}{}
		for _, scopes := range groupScopes {
			for _, s := range scopes {
				k := strings.Join(s, "\x00")
				if locks[k] == nil {
					locks[k] = make(chan struct{}, 1)
				}
			}
		}
		take := func(ctx context.Context, ch chan struct{}) error {
			select {
			case ch <- struct{}{}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		perGroup := make([][]batchDeltas, len(groups))
		err := gatherOrCancel(ctx, len(groups), 0, func(ctx context.Context, i int) error {
			if err := take(ctx, sem); err != nil {
				return err
			}
			defer func() { <-sem }()
			for _, s := range groupScopes[i] {
				l := locks[strings.Join(s, "\x00")]
				if err := take(ctx, l); err != nil {
					return err
				}
				defer func() { <-l }()
			}
			d, err := runGroup(ctx, groups[i])
			perGroup[i] = d
			return err
		})
		if err != nil {
			return nil, false, err
		}
		cancelled := false
		for _, g := range perGroup {
			for _, d := range g {
				all = append(all, d)
				cancelled = cancelled || d.cancelled
			}
		}
		return all, cancelled, nil
	}
	for _, g := range groups {
		d, err := runGroup(ctx, g)
		if err != nil {
			return nil, false, err
		}
		all = append(all, d...)
		if slices.ContainsFunc(d, func(x batchDeltas) bool { return x.cancelled }) {
			return all, true, nil
		}
	}
	return all, false, nil
}

// factOutcome is a fact's result as the batch loop merges it across scope passes.
type factOutcome struct {
	action, reason                  string
	created, updated, merged, total int64
	counted                         bool
}

func outcomeOf(r FactResult) factOutcome {
	o := factOutcome{action: r.Action, reason: r.Reason}
	if r.Action == "multiple" {
		o.created, o.updated, o.total, o.counted = 1, 1, 2, true
	}
	return o
}

func (o factOutcome) createdCount() int64 {
	if o.counted {
		return o.created
	}
	if o.action == "created" {
		return 1
	}
	return 0
}

func (o factOutcome) updatedCount() int64 {
	if o.counted {
		return o.updated
	}
	if o.action == "updated" {
		return 1
	}
	return 0
}

// tupleRepr is repr() of a Python tuple whose items repr as parts.
func tupleRepr(parts []string) string {
	if len(parts) == 1 {
		return "(" + parts[0] + ",)"
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// signatureRepr is repr() of a batch scope signature, a tuple of tag tuples.
func signatureRepr(sig [][]string) string {
	scopes := make([]string, len(sig))
	for i, s := range sig {
		tags := make([]string, len(s))
		for k, t := range s {
			tags[k] = pyval.Repr(t)
		}
		scopes[i] = tupleRepr(tags)
	}
	return tupleRepr(scopes)
}

func memoriesOf(ms []jobMemory) []Memory {
	out := make([]Memory, len(ms))
	for i, m := range ms {
		out[i] = m.Memory
	}
	return out
}

func idsOf(ms []jobMemory) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

// passFor is the job's pass with the batch's own change and timing collectors.
func (j *job) passFor(perf *Perf) (*Pass, *history.ObservationChanges) {
	p := *j.pass
	changes := history.NewObservationChanges()
	p.Changes, p.Perf = changes, perf
	return &p, changes
}

// runSubBatch runs a scope-homogeneous sub-batch: one pass per resolved scope (the stamps on the
// last), or the combined pass over the first fact's tags.
func (j *job) runSubBatch(ctx context.Context, perf *Perf, sub []jobMemory) ([]factOutcome, int, bool, error) {
	pass, changes := j.passFor(perf)
	defer func() {
		j.mu.Lock()
		j.changes.Merge(changes)
		j.mu.Unlock()
	}()
	mems, ids := memoriesOf(sub), idsOf(sub)
	scopes, err := core.ResolveObsTagsList(sub[0].Tags, sub[0].ObservationScopes)
	if err != nil {
		return nil, 0, false, err
	}
	if len(scopes) == 0 {
		out, err := pass.Process(ctx, mems, nil, ids)
		if err != nil {
			return nil, 0, false, err
		}
		res := make([]factOutcome, len(out.Results))
		for i, r := range out.Results {
			res[i] = outcomeOf(r)
		}
		return res, out.Deleted, out.Failed, nil
	}
	var results []factOutcome
	deleted := 0
	for i, scope := range scopes {
		var stamp []string
		if i == len(scopes)-1 {
			stamp = ids
		}
		if scope == nil {
			scope = []string{}
		}
		out, err := pass.Process(ctx, mems, scope, stamp)
		if err != nil {
			return nil, 0, false, err
		}
		deleted += out.Deleted
		if out.Failed {
			return nil, deleted, true, nil
		}
		if results == nil {
			results = make([]factOutcome, len(out.Results))
			for k, r := range out.Results {
				results[k] = outcomeOf(r)
			}
			continue
		}
		for k, r := range out.Results {
			existing, next := results[k], outcomeOf(r)
			switch {
			case existing.action == "skipped" && next.action != "skipped":
				results[k] = next
			case existing.action != "skipped" && next.action != "skipped":
				c := existing.createdCount() + next.createdCount()
				u := existing.updatedCount() + next.updatedCount()
				results[k] = factOutcome{action: "multiple", created: c, updated: u, total: c + u, counted: true}
			}
		}
	}
	return results, deleted, false, nil
}

// processLLMBatch runs one LLM batch: sub-batches split by scope when mixed, bisected on LLM
// failure down to single facts (then marked failed), and facts a response left unaddressed asked
// again; then the failed stamps, the refresh tags, the cancellation checkpoint and the progress.
func (j *job) processLLMBatch(ctx context.Context, b numberedBatch) (batchDeltas, error) {
	start := clock.MonoNow()
	bankID := j.req.BankID
	perf := NewPerf()
	batch := b.memories
	tagSet := map[string]bool{}
	var tags []string
	for _, m := range batch {
		for _, t := range m.Tags {
			if !tagSet[t] {
				tagSet[t] = true
				tags = append(tags, t)
			}
		}
	}

	var all []factOutcome
	allDeleted := 0
	var succeeded, failedIDs []string
	pending := [][]jobMemory{batch}
	reasked := map[string]int{}
	for len(pending) > 0 {
		sub := pending[0]
		pending = pending[1:]
		if len(sub) > 1 {
			var order []string
			bySig := map[string][]jobMemory{}
			sigs := map[string][][]string{}
			for _, m := range sub {
				sig, err := core.BatchScopeSignature(m.Tags, m.ObservationScopes)
				if err != nil {
					return batchDeltas{}, err
				}
				k := signatureRepr(sig)
				if _, ok := bySig[k]; !ok {
					order = append(order, k)
					sigs[k] = sig
				}
				bySig[k] = append(bySig[k], m)
			}
			if len(order) > 1 {
				sorted := slices.Clone(order)
				slices.SortFunc(sorted, func(a, b string) int {
					return slices.CompareFunc(sigs[a], sigs[b], slices.Compare)
				})
				slog.ErrorContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s sub-batch of %d memories mixes %d observation scopes [%s] — "+
					"splitting it. LLM batches must be scope-homogeneous; this is a grouping bug.", bankID, len(sub), len(order),
					strings.Join(sorted, ", ")))
				split := make([][]jobMemory, 0, len(order)+len(pending))
				for _, k := range order {
					split = append(split, bySig[k])
				}
				pending = append(split, pending...)
				continue
			}
		}

		results, deleted, failed, err := j.runSubBatch(ctx, perf, sub)
		if err != nil {
			return batchDeltas{}, err
		}
		allDeleted += deleted
		switch {
		case failed && len(sub) > 1:
			mid := len(sub) / 2
			slog.WarnContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s LLM failed for sub-batch of %d, splitting into %d/%d",
				bankID, len(sub), mid, len(sub)-mid))
			pending = append([][]jobMemory{sub[:mid], sub[mid:]}, pending...)
		case failed:
			failedIDs = append(failedIDs, sub[0].ID)
			all = append(all, factOutcome{action: "failed"})
			slog.WarnContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s LLM failed for single memory %s, marking consolidation_failed_at",
				bankID, sub[0].ID))
		default:
			ignored := map[string]bool{}
			var ignoredMems []jobMemory
			if len(sub) > 1 {
				for k, m := range sub {
					if results[k].reason == "no_durable_knowledge" && reasked[m.ID] < maxReasks {
						ignored[m.ID] = true
						ignoredMems = append(ignoredMems, m)
					}
				}
			}
			for k, m := range sub {
				if !ignored[m.ID] {
					succeeded = append(succeeded, m.ID)
					all = append(all, results[k])
				}
			}
			if len(ignoredMems) > 0 {
				slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s response left %d/%d facts unaddressed; re-asking them",
					bankID, len(ignoredMems), len(sub)))
				var first []jobMemory
				var again [][]jobMemory
				for _, m := range ignoredMems {
					if _, ok := reasked[m.ID]; ok {
						again = append(again, []jobMemory{m})
					} else {
						first = append(first, m)
					}
				}
				for _, m := range ignoredMems {
					reasked[m.ID]++
				}
				front := again
				if len(first) > 0 {
					front = append([][]jobMemory{first}, again...)
				}
				pending = append(front, pending...)
			}
		}
	}

	if err := j.finishBatch(ctx, batch, succeeded, failedIDs); err != nil {
		return batchDeltas{}, err
	}
	cancelled := j.req.OperationID != "" && j.cancelled(ctx)

	local := map[string]int64{"observations_deleted": int64(allDeleted)}
	for _, r := range all {
		local["memories_processed"]++
		switch r.action {
		case "created":
			local["observations_created"]++
			local["actions_executed"]++
		case "updated":
			local["observations_updated"]++
			local["actions_executed"]++
		case "merged":
			local["observations_merged"]++
			local["actions_executed"]++
		case "multiple":
			local["observations_created"] += r.created
			local["observations_updated"] += r.updated
			local["observations_merged"] += r.merged
			local["actions_executed"] += r.total
		case "skipped":
			local["skipped"]++
		case "failed":
			local["memories_failed"]++
		}
	}

	j.mu.Lock()
	j.cumulative.processed += int(local["memories_processed"])
	j.cumulative.created += int(local["observations_created"])
	j.cumulative.updated += int(local["observations_updated"])
	j.cumulative.merged += int(local["observations_merged"])
	j.cumulative.deleted += int(local["observations_deleted"])
	j.cumulative.failed += int(local["memories_failed"])
	snap := j.cumulative
	j.mu.Unlock()

	failedPart := ""
	if local["memories_failed"] > 0 {
		failedPart = fmt.Sprintf(" failed=%d", local["memories_failed"])
	}
	elapsed := clock.Since(start).Seconds()
	slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s llm_batch #%d (%d memories, %d llm calls) | processed=%d/%d | %s | "+
		"created=%d updated=%d skipped=%d%s | input_tokens=~%d | avg=%.3fs/memory",
		bankID, b.num, len(batch), perf.LLMCalls, snap.processed, j.totalCount, perf.batchTimings(),
		local["observations_created"], local["observations_updated"], local["skipped"], failedPart,
		perf.PromptChars/4, elapsed/float64(max(1, len(batch)))))

	stage.Set(ctx, fmt.Sprintf("consolidation.llm_batch.%d", b.num))
	total, err := j.progressTotal(ctx, snap.processed)
	if err != nil {
		return batchDeltas{}, err
	}
	detail := pyjson.NewOrderedMap()
	detail.Set("observations_created", int64(snap.created))
	detail.Set("observations_updated", int64(snap.updated))
	detail.Set("observations_merged", int64(snap.merged))
	detail.Set("observations_deleted", int64(snap.deleted))
	detail.Set("memories_failed", int64(snap.failed))
	j.writeProgress(ctx, "consolidating", &snap.processed, &total, detail)
	j.perf.MergeFrom(perf)
	return batchDeltas{stats: local, tags: tags, cancelled: cancelled}, nil
}

func (j *job) cancelled(ctx context.Context) bool {
	if j.r.opAlive != nil {
		if j.r.opAlive(ctx, j.req.OperationID) {
			return false
		}
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s operation %s cancelled, stopping early", j.req.BankID, j.req.OperationID))
		return true
	}
	return Cancelled(ctx, j.r.Engine, j.req.BankID, j.req.OperationID)
}

// finishBatch stamps the facts that failed alone, then, in one transaction, adds the tags of the
// succeeded facts to the operation's pending_refresh_tags.
func (j *job) finishBatch(ctx context.Context, batch []jobMemory, succeeded, failedIDs []string) error {
	return j.r.withConn(ctx, func(c *tx.Conn) error {
		now := j.pass.now()
		if len(failedIDs) > 0 {
			uids := make([]uuid.UUID, len(failedIDs))
			for i, s := range failedIDs {
				id, err := uuid.Parse(s)
				if err != nil {
					return &pg.ValueError{Msg: "badly formed hexadecimal UUID string"}
				}
				uids[i] = id
			}
			if err := j.r.Store.MarkConsolidated(ctx, c, j.req.BankID, uids, &now, true); err != nil {
				return err
			}
		}
		return c.Transaction(ctx, func(ctx context.Context) error {
			if j.req.OperationID == "" || len(succeeded) == 0 {
				return nil
			}
			ok := map[string]bool{}
			for _, id := range succeeded {
				ok[id] = true
			}
			set := map[string]bool{}
			for _, m := range batch {
				if ok[m.ID] {
					for _, t := range m.Tags {
						set[t] = true
					}
				}
			}
			if len(set) == 0 {
				return nil
			}
			return j.persistPendingRefreshTags(ctx, c, set)
		})
	})
}

func operationUUID(operationID string) (uuid.UUID, error) {
	id, ok := operations.ParseUUID(operationID)
	if !ok {
		return uuid.UUID{}, pyval.ValueError("badly formed hexadecimal UUID string")
	}
	return id, nil
}

func payloadRefreshTags(raw *string) (*pyjson.OrderedMap, []string, error) {
	payload := pyjson.NewOrderedMap()
	if raw != nil {
		v, err := pyjson.LoadsString(*raw)
		if err != nil {
			return nil, nil, err
		}
		m, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, nil, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
		}
		payload = m
	}
	var tags []string
	if v, _ := payload.Get("pending_refresh_tags"); pyval.Truthy(v) {
		items, err := pyval.Iter(v)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range items {
			s, ok := t.(string)
			if !ok {
				return nil, nil, fmt.Errorf("a pending refresh tag is a %T", t)
			}
			tags = append(tags, s)
		}
	}
	return payload, tags, nil
}

func (j *job) persistPendingRefreshTags(ctx context.Context, c *tx.Conn, newTags map[string]bool) error {
	op, err := operationUUID(j.req.OperationID)
	if err != nil {
		return err
	}
	table := j.r.Engine.Names.Table(ctx, "async_operations")
	var raw *string
	err = c.QueryRow(ctx, "SELECT task_payload FROM "+table+" WHERE operation_id = $1 FOR UPDATE", op.String()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	payload, existing, err := payloadRefreshTags(raw)
	if err != nil {
		return err
	}
	merged := map[string]bool{}
	for _, t := range existing {
		merged[t] = true
	}
	before := len(merged)
	for t := range newTags {
		merged[t] = true
	}
	if len(merged) == before {
		return nil
	}
	sortedTags := make([]string, 0, len(merged))
	for t := range merged {
		sortedTags = append(sortedTags, t)
	}
	sort.Strings(sortedTags)
	list := make([]any, len(sortedTags))
	for i, t := range sortedTags {
		list[i] = t
	}
	payload.Set("pending_refresh_tags", list)
	text, err := pyjson.Dumps(payload, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, "UPDATE "+table+" SET task_payload = $1::jsonb, updated_at = now() WHERE operation_id = $2", text, op.String())
	return err
}

func (j *job) readPendingRefreshTags(ctx context.Context) ([]string, error) {
	op, err := operationUUID(j.req.OperationID)
	if err != nil {
		return nil, err
	}
	var raw *string
	found := true
	err = j.r.withConn(ctx, func(c *tx.Conn) error {
		err := c.QueryRow(ctx, "SELECT task_payload FROM "+j.r.Engine.Names.Table(ctx, "async_operations")+" WHERE operation_id = $1",
			op.String()).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			found = false
			return nil
		}
		return err
	})
	if err != nil || !found {
		return nil, err
	}
	_, tags, err := payloadRefreshTags(raw)
	return tags, err
}

// writeProgress merges the progress snapshot into the operation's result_metadata; best-effort.
func (j *job) writeProgress(ctx context.Context, stageName string, processed, total *int, detail *pyjson.OrderedMap) {
	if j.req.OperationID == "" {
		return
	}
	snap := pyjson.NewOrderedMap()
	snap.Set("stage", stageName)
	snap.Set("at", pyfmt.Isoformat(j.pass.now()))
	if processed != nil {
		snap.Set("processed", int64(*processed))
	}
	if total != nil {
		snap.Set("total", int64(*total))
	}
	if detail != nil && detail.Len() > 0 {
		snap.Set("detail", detail)
	}
	err := func() error {
		op, err := operationUUID(j.req.OperationID)
		if err != nil {
			return err
		}
		body := pyjson.NewOrderedMap()
		body.Set("progress", snap)
		text, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		return j.r.withConn(ctx, func(c *tx.Conn) error {
			_, err := c.Exec(ctx, "UPDATE "+j.r.Engine.Names.Table(ctx, "async_operations")+" "+
				"SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb, "+
				"updated_at = now() WHERE operation_id = $1", op.String(), text)
			return err
		})
	}()
	if err != nil {
		slog.DebugContext(ctx, fmt.Sprintf("Failed to write operation progress for %s: %v", j.req.OperationID, err))
	}
}

const mmScopeReachesUntagged = "((tags IS NULL OR tags = '{}') OR trigger ? 'tag_groups')"

// candidateModelsOnly reads the mental models a drained chain would refresh and queues none:
// the staleness check and the refresh submit are the mental-model refresh trigger's.
func (r *Runner) candidateModelsOnly(ctx context.Context, _ *engine.RequestContext, bankID string, consolidatedTags []string) (int, error) {
	table := r.Engine.Names.Table(ctx, "mental_models")
	var sql string
	args := []any{bankID}
	if len(consolidatedTags) > 0 {
		sql = `
                SELECT id, name, tags, last_refreshed_at, last_memory_seen_at, trigger
                FROM ` + table + `
                WHERE bank_id = $1
                  AND (trigger->>'refresh_after_consolidation')::boolean = true
                  AND (
                    (tags IS NOT NULL AND tags != '{}' AND tags && $2::varchar[])
                    OR ` + mmScopeReachesUntagged + `
                  )
                `
		args = append(args, consolidatedTags)
	} else {
		sql = `
                SELECT id, name, tags, last_refreshed_at, last_memory_seen_at, trigger
                FROM ` + table + `
                WHERE bank_id = $1
                  AND (trigger->>'refresh_after_consolidation')::boolean = true
                  AND ` + mmScopeReachesUntagged + `
                `
	}
	var ids []string
	err := r.withConn(ctx, func(c *tx.Conn) error {
		rows, err := c.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			vals, err := rows.Values()
			if err != nil {
				return err
			}
			ids = append(ids, fmt.Sprint(vals[0]))
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		slog.WarnContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s %d mental model(s) refresh after consolidation; "+
			"their refresh is not queued by this server", bankID, len(ids)))
	}
	return 0, nil
}
