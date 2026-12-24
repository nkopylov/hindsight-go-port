package submit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const (
	refreshAutomaticKey = "_automatic"
	refreshModeKey      = "_mode"
	refreshPausedSQL    = "last_refresh_failed_at IS NOT NULL AND (last_refreshed_at IS NULL OR last_refresh_failed_at > last_refreshed_at)"
)

// memoryBackedFactTypes are the based_on groups whose ids name memories.
var memoryBackedFactTypes = map[string]bool{"world": true, "experience": true, "observation": true}

// ConsolidationOptions are the optional parts of a consolidation submit. A nil slice is absent;
// an empty one is present.
type ConsolidationOptions struct {
	ObservationScopes  [][]string
	PendingRefreshTags []string
	CallerRequested    bool
}

// Consolidation queues a consolidation run for the bank. Unscoped runs reuse a pending
// unscoped one; a scoped run always gets its own row.
func Consolidation(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID string, o ConsolidationOptions) (*Result, error) {
	if o.CallerRequested {
		if _, err := e.BankWide(ctx, rc, "run consolidation on the bank", bankID, engine.OwnHook); err != nil {
			return nil, err
		}
	}
	ctx, _, err := e.Scoped(ctx, rc, bankID, plugin.SubmitAsyncConsolidation)
	if err != nil {
		return nil, err
	}
	payload := pyjson.NewOrderedMap()
	if o.ObservationScopes != nil {
		scopes := make([]any, len(o.ObservationScopes))
		for i, s := range o.ObservationScopes {
			scopes[i] = anyStrings(s)
		}
		payload.Set("observation_scopes", scopes)
	}
	if o.PendingRefreshTags != nil {
		payload.Set("pending_refresh_tags", anyStrings(o.PendingRefreshTags))
	}
	if o.CallerRequested {
		payload.Set("caller_requested", true)
	}
	return Submit(ctx, e, Request{BankID: bankID, OperationType: "consolidation", TaskType: "consolidation",
		TaskPayload: payload, DedupeByBank: o.ObservationScopes == nil})
}

// GraphMaintenance queues a drain of the bank's graph and entity maintenance queues: no work
// when both are empty (unless forceSweep), else one operation per bank, pending or running.
func GraphMaintenance(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID string, dedupeExcludesOperationID *string, forceSweep bool) (*Result, error) {
	ctx, _, err := e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	if !forceSweep {
		hasWork, err := withConn(ctx, e, func(c *pool.Conn) (bool, error) {
			var one int
			err := c.QueryRow(ctx, `
                    SELECT 1 WHERE
                        EXISTS (SELECT 1 FROM `+e.Names.Table(ctx, "graph_maintenance_queue")+` WHERE bank_id = $1)
                        OR EXISTS (SELECT 1 FROM `+e.Names.Table(ctx, "entity_maintenance_queue")+` WHERE bank_id = $1)
                    `, bankID).Scan(&one)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		})
		if err != nil {
			return nil, err
		}
		if !hasWork {
			return &Result{NoWork: true}, nil
		}
	}
	if err := e.AskBank(ctx, rc, bankID, plugin.SubmitAsyncGraphMaintenance); err != nil {
		return nil, err
	}
	return Submit(ctx, e, Request{BankID: bankID, OperationType: "graph_maintenance", TaskType: "graph_maintenance",
		DedupeByBank: true, DedupeByBankIncludesProcessing: true, DedupeExcludesOperationID: dedupeExcludesOperationID})
}

// VectorIndexMaintenance queues a reconcile of the bank's per-bank vector indexes after a write
// that grew (or shrank) it. Eager indexes need no plan; otherwise the plan reads the catalog and
// the capped partition counts, and only a non-empty plan outside the cooldown queues an operation.
func VectorIndexMaintenance(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID string, grew bool) (*Result, error) {
	ctx, _, err := e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	minRows := e.Config.Static.VectorIndexMinRows
	if schema.PerBankIndexesEager(minRows) {
		return &Result{NoWork: true}, nil
	}
	trigger := schema.CoverageShrank
	if grew {
		trigger = schema.CoverageGrew
	}
	plan, err := withConn(ctx, e, func(c *pool.Conn) (*schema.BankIndexPlan, error) {
		return schema.PlanBankVectorIndexes(ctx, c.Conn, e.Names, bankID, minRows, trigger)
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Vector index planning failed for bank %s: %v", bankID, err))
		return &Result{NoWork: true}, nil
	}
	if plan.IsEmpty() {
		return &Result{NoWork: true}, nil
	}
	interval := e.Config.Static.VectorIndexMaintenanceMinIntervalSeconds
	since := e.Clock.Now().UTC().Add(-time.Duration(interval) * time.Second)
	recent, err := withConn(ctx, e, func(c *pool.Conn) (bool, error) {
		var one int
		err := c.QueryRow(ctx, `
                        SELECT 1 FROM `+e.Names.Table(ctx, "async_operations")+`
                        WHERE bank_id = $1 AND operation_type = 'vector_index_maintenance'
                          AND created_at > $2
                        LIMIT 1
                        `, bankID, since).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Vector index cooldown check failed for bank %s: %v", bankID, err))
	}
	if recent {
		slog.DebugContext(ctx, fmt.Sprintf("Vector index maintenance for bank %s deferred: reconciled within the last %ds", bankID, interval))
		return &Result{NoWork: true}, nil
	}
	if err := e.AskBank(ctx, rc, bankID, plugin.SubmitAsyncVectorIndexMaintenance); err != nil {
		return nil, err
	}
	return Submit(ctx, e, Request{BankID: bankID, OperationType: "vector_index_maintenance", TaskType: "vector_index_maintenance",
		DedupeByBank: true, DedupeByBankIncludesProcessing: true})
}

// RefreshOptions are the options of a mental model refresh submit; Mode is "" or "full".
type RefreshOptions struct {
	SkipIfInFlight bool
	Automatic      bool
	Mode           string
}

// LLMNotAvailableError refuses refresh work when the LLM provider is "none".
type LLMNotAvailableError struct{}

func (LLMNotAvailableError) Error() string {
	return "Mental model refresh requires an LLM provider. Current provider is set to 'none'. " +
		"Set HINDSIGHT_API_LLM_PROVIDER to a real provider (e.g., openai, anthropic, gemini)."
}

// RefreshMentalModel queues a refresh of the mental model, at most one pending per model (with
// SkipIfInFlight, also none beside a running one) and serialised per model at claim time.
func RefreshMentalModel(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID, mentalModelID string, o RefreshOptions) (*Result, error) {
	if e.Config.Static.LLMProvider == "none" {
		return nil, LLMNotAvailableError{}
	}
	ctx, scope, err := e.Scoped(ctx, rc, bankID, engine.OwnHook)
	if err != nil {
		return nil, err
	}
	mm := e.Names.Table(ctx, "mental_models")
	if o.Automatic {
		paused, err := withConn(ctx, e, func(c *pool.Conn) (bool, error) {
			var one int
			err := c.QueryRow(ctx, "SELECT 1 FROM "+mm+" WHERE bank_id = $1 AND id = $2 AND "+refreshPausedSQL,
				bankID, mentalModelID).Scan(&one)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		})
		if err != nil {
			return nil, err
		}
		if paused {
			return &Result{Paused: true}, nil
		}
	}
	if err := e.AskModelRefresh(ctx, rc, bankID, mentalModelID); err != nil {
		return nil, err
	}
	name, err := withConn(ctx, e, func(c *pool.Conn) (*string, error) {
		var name string
		var tags []string
		err := c.QueryRow(ctx, "SELECT name, tags FROM "+mm+" WHERE bank_id = $1 AND id = $2", bankID, mentalModelID).Scan(&name, &tags)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !scope.Reads(tags) {
			return nil, nil
		}
		return &name, scope.CheckWrite(tags, "mental model '"+mentalModelID+"'")
	})
	if err != nil {
		return nil, err
	}
	if name == nil {
		return nil, &engine.ErrValue{Msg: fmt.Sprintf("Mental model %s not found in bank %s", mentalModelID, bankID)}
	}
	payload := pyjson.NewOrderedMap()
	payload.Set("mental_model_id", mentalModelID)
	if o.Automatic {
		payload.Set(refreshAutomaticKey, true)
	}
	if o.Mode == "full" {
		payload.Set(refreshModeKey, "full")
	}
	md := pyjson.NewOrderedMap()
	md.Set("mental_model_id", mentalModelID)
	md.Set("name", *name)
	key, serial := "mental_model_id", "mental_model:"+mentalModelID
	res, err := Submit(ctx, e, Request{BankID: bankID, OperationType: "refresh_mental_model", TaskType: "refresh_mental_model",
		TaskPayload: payload, ResultMetadata: md, DedupeInFlightPayloadKey: &key, DedupeInFlightPendingOnly: !o.SkipIfInFlight,
		SerializationKey: &serial})
	if err != nil {
		return nil, err
	}
	// Upgrade before releasing the park: once released, a worker can claim the row before the upgrade.
	if o.Mode == "full" && res.Deduplicated {
		if err := upgradeQueuedRefreshToFull(ctx, e, res.OperationID, bankID); err != nil {
			return nil, err
		}
	}
	if !o.Automatic && res.Deduplicated {
		if err := clearRefreshPark(ctx, e, res.OperationID, bankID); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// clearRefreshPark makes a pending refresh claimable now and drops its automatic flag.
func clearRefreshPark(ctx context.Context, e *engine.Engine, operationID, bankID string) error {
	return rewritePendingPayload(ctx, e, operationID, bankID, "next_retry_at", func(p *pyjson.OrderedMap, parked bool) (*pyjson.OrderedMap, bool) {
		v, _ := p.Get(refreshAutomaticKey)
		out := pyjson.NewOrderedMap()
		for k, x := range p.All() {
			if k != refreshAutomaticKey {
				out.Set(k, x)
			}
		}
		return out, v != nil || parked
	}, func(ctx context.Context) {
		slog.InfoContext(ctx, fmt.Sprintf("Released the min-interval park on queued refresh %s (bank_id=%s) for an explicit refresh",
			operationID, bankID))
	})
}

// upgradeQueuedRefreshToFull makes a pending refresh run in full mode.
func upgradeQueuedRefreshToFull(ctx context.Context, e *engine.Engine, operationID, bankID string) error {
	return rewritePendingPayload(ctx, e, operationID, bankID, "", func(p *pyjson.OrderedMap, _ bool) (*pyjson.OrderedMap, bool) {
		if v, _ := p.Get(refreshModeKey); v == "full" {
			return p, false
		}
		p.Set(refreshModeKey, "full")
		return p, true
	}, nil)
}

// rewritePendingPayload reads a pending operation's task_payload and writes back edit's payload
// when edit says so; with clearColumn set, edit also sees whether that column is non-NULL, and
// the write sets it NULL.
func rewritePendingPayload(ctx context.Context, e *engine.Engine, operationID, bankID, clearColumn string,
	edit func(p *pyjson.OrderedMap, columnSet bool) (*pyjson.OrderedMap, bool), after func(ctx context.Context)) error {
	opID, err := uuid.Parse(operationID)
	if err != nil {
		return err
	}
	table := e.Names.Table(ctx, "async_operations")
	_, err = withConn(ctx, e, func(c *pool.Conn) (struct{}, error) {
		var raw *string
		var set bool
		sel := "SELECT task_payload, false"
		if clearColumn != "" {
			sel = "SELECT task_payload, " + clearColumn + " IS NOT NULL"
		}
		err := c.QueryRow(ctx, sel+" FROM "+table+" WHERE operation_id = $1 AND bank_id = $2 AND status = 'pending'",
			opID, bankID).Scan(&raw, &set)
		if errors.Is(err, pgx.ErrNoRows) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		payload := pyjson.NewOrderedMap()
		if raw != nil {
			v, err := pyjson.LoadsString(*raw)
			if err != nil {
				return struct{}{}, err
			}
			if pyval.Truthy(v) {
				m, ok := v.(*pyjson.OrderedMap)
				if !ok {
					return struct{}{}, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'get'", pyval.TypeName(v))}
				}
				payload = m
			}
		}
		payload, write := edit(payload, set)
		if !write {
			return struct{}{}, nil
		}
		text, err := pyjson.Dumps(payload, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return struct{}{}, err
		}
		set2 := ""
		if clearColumn != "" {
			set2 = clearColumn + " = NULL,\n                    "
		}
		_, err = c.Exec(ctx, `
                UPDATE `+table+`
                SET `+set2+`task_payload = $1::jsonb,
                    updated_at = now()
                WHERE operation_id = $2 AND bank_id = $3 AND status = 'pending'
                `, text, opID, bankID)
		if err == nil && after != nil {
			after(ctx)
		}
		return struct{}{}, err
	})
	return err
}

// RefreshesForRetractedGrounding queues a refresh (in flight counts as covered) of every
// self-refreshing mental model of the bank whose stored grounding cites memories that no longer
// exist; nothing while consolidation is pending on a bank with observations, or without an LLM.
// Best-effort: failures are logged. It returns the number of refreshes submitted.
func RefreshesForRetractedGrounding(ctx context.Context, e *engine.Engine, rc *engine.RequestContext, bankID string) int {
	if e.Config.Static.LLMProvider == "none" {
		return 0
	}
	affected, err := retractedModels(ctx, e, bankID)
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Could not scan %s for retracted grounding: %v", bankID, err))
		return 0
	}
	submitted := 0
	for _, id := range affected {
		if _, err := RefreshMentalModel(ctx, e, rc, bankID, id, RefreshOptions{SkipIfInFlight: true}); err != nil {
			slog.WarnContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Failed to schedule retraction refresh for %s in bank %s: %v", id, bankID, err))
			continue
		}
		submitted++
	}
	if submitted > 0 {
		slog.InfoContext(ctx, fmt.Sprintf("[MENTAL_MODELS] Scheduled %d refresh(es) in bank %s: their grounding cites memories that no longer exist",
			submitted, bankID))
	}
	return submitted
}

func retractedModels(ctx context.Context, e *engine.Engine, bankID string) ([]string, error) {
	cfg, err := e.Resolver.Resolve(ctx, bankID, true)
	if err != nil {
		return nil, err
	}
	store := pg.New(e.Names)
	return withConn(ctx, e, func(c *pool.Conn) ([]string, error) {
		if pyval.Truthy(cfg.Get("enable_observations")) {
			pending, err := store.HasPendingConsolidation(ctx, c.Conn, bankID)
			if err != nil || pending {
				return nil, err
			}
		}
		mm := e.Names.Table(ctx, "mental_models")
		rows, err := c.Query(ctx, `
                    SELECT id FROM `+mm+`
                    WHERE bank_id = $1
                      AND (("trigger"->>'refresh_after_consolidation')::boolean = true
                           OR COALESCE("trigger"->>'refresh_cron', '') <> '')
                    `, bankID)
		if err != nil {
			return nil, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		var affected []string
		for _, id := range ids {
			gone, err := HasRetractedGrounding(ctx, e, c.Conn, bankID, id)
			if err != nil {
				return nil, err
			}
			if gone {
				affected = append(affected, id)
			}
		}
		return affected, nil
	})
}

// HasRetractedGrounding reports whether the mental model's stored grounding cites memories that
// no longer exist.
func HasRetractedGrounding(ctx context.Context, e *engine.Engine, c *tx.Conn, bankID, mentalModelID string) (bool, error) {
	var raw *string
	err := c.QueryRow(ctx, "SELECT reflect_response FROM "+e.Names.Table(ctx, "mental_models")+" WHERE bank_id = $1 AND id = $2",
		bankID, mentalModelID).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	cited, err := citedFactIDs(raw)
	if err != nil || len(cited) == 0 {
		return false, err
	}
	var parsed []uuid.UUID
	for _, s := range cited {
		if u, ok := operations.ParseUUID(s); ok {
			parsed = append(parsed, u)
		}
	}
	live, err := pg.New(e.Names).LiveMemoryIDs(ctx, c, bankID, parsed)
	if err != nil {
		return false, err
	}
	return len(live) < len(cited), nil
}

// citedFactIDs are the memory ids a stored reflect_response's based_on cites, first occurrence
// order; malformed entries are skipped, a non-object response or based_on is an error.
func citedFactIDs(raw *string) ([]string, error) {
	var rr any
	if raw != nil {
		v, err := pyjson.LoadsString(*raw)
		if err != nil {
			return nil, nil
		}
		rr = v
	}
	if !pyval.Truthy(rr) {
		rr = pyjson.NewOrderedMap()
	}
	basedOn, err := pyval.Get(rr, "based_on", nil)
	if err != nil {
		return nil, err
	}
	if !pyval.Truthy(basedOn) {
		return nil, nil
	}
	groups, ok := basedOn.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyval.Exception{Class: "AttributeError", Msg: fmt.Sprintf("'%s' object has no attribute 'items'", pyval.TypeName(basedOn))}
	}
	var ids []string
	seen := map[string]bool{}
	for factType, facts := range groups.All() {
		list, ok := facts.([]any)
		if !memoryBackedFactTypes[factType] || !ok {
			continue
		}
		for _, f := range list {
			fact, ok := f.(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			id, _ := fact.Get("id")
			if !pyval.Truthy(id) {
				continue
			}
			s, isStr := id.(string)
			if !isStr {
				s = pyval.Repr(id)
			}
			if !seen[s] {
				seen[s] = true
				ids = append(ids, s)
			}
		}
	}
	return ids, nil
}

func withConn[T any](ctx context.Context, e *engine.Engine, f func(c *pool.Conn) (T, error)) (T, error) {
	var zero T
	c, err := e.Pool.AcquireWithRetry(ctx, time.Duration(e.Config.Static.DBPoolSlowAcquireThresholdSeconds*float64(time.Second)))
	if err != nil {
		return zero, err
	}
	defer c.Release()
	return f(c)
}

func anyStrings(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}
