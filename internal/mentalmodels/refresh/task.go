package refresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

const (
	automaticKey = "_automatic"
	modeKey      = "_mode"
)

// Refreshed is the mental_model.refreshed payload of a refresh task that finished; Name and
// Outcome are nil when unknown.
type Refreshed struct {
	MentalModelID string
	Name          *string
	Outcome       *string
}

// EventData is the event's data with null fields left out.
func (r Refreshed) EventData() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("mental_model_id", r.MentalModelID)
	if r.Name != nil {
		m.Set("name", *r.Name)
	}
	if r.Outcome != nil {
		m.Set("outcome", *r.Outcome)
	}
	return m
}

func payloadString(p *pyjson.OrderedMap, key string) string {
	s, _ := get(p, key).(string)
	return s
}

// HandleTask runs a claimed refresh_mental_model task. An automatic refresh within the model's
// minimum interval is deferred (a *tasks.DeferOperation) before any work; a failed refresh writes
// its outcome to the operation and, unless it was cancelled, rate limited or deferred, records the
// failure in the model's history before the error is returned.
func (s *Service) HandleTask(ctx context.Context, payload *pyjson.OrderedMap, opID string) (*Refreshed, error) {
	bankID, id := payloadString(payload, "bank_id"), payloadString(payload, "mental_model_id")
	if bankID == "" || id == "" {
		return nil, &pyerrors.Error{Class: "ValueError", Msg: "bank_id and mental_model_id are required for refresh_mental_model task"}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[REFRESH_MENTAL_MODEL_TASK] Starting for bank_id=%s, mental_model_id=%s", bankID, id))
	rc := &engine.RequestContext{Internal: true}
	if pyval.Truthy(get(payload, automaticKey)) {
		if err := s.deferWithinMinInterval(ctx, bankID, id); err != nil {
			return nil, err
		}
	}
	mode, _ := get(payload, modeKey).(string)
	row, err := s.Refresh(ctx, rc, bankID, id, refreshtypes.RefreshMode(mode))
	if err != nil {
		var refusal *tasks.MentalModelRefreshError
		var rateLimit *llm.RateLimitResetError
		var deferred *tasks.DeferOperation
		switch {
		case errors.As(err, &refusal):
			s.writeFailureMetadata(ctx, opID, refusal.Outcome, refusal.Reason)
		case ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.As(err, &rateLimit) || errors.As(err, &deferred):
		default:
			s.writeFailureMetadata(ctx, opID, string(refreshtypes.OutcomeRefreshFailedError), string(refreshtypes.FailureUnexpectedError))
			s.RecordFailure(ctx, bankID, id, refreshtypes.OutcomeRefreshFailedError, refreshtypes.FailureUnexpectedError,
				typeAndMessage(err))
		}
		return nil, err
	}
	if row == nil {
		return nil, &pyerrors.Error{Class: "ValueError", Msg: fmt.Sprintf("Mental model %s not found in bank %s", id, bankID)}
	}
	rr := decodeObject(row.ReflectResponse)
	s.writeOutcomeMetadata(ctx, opID, row, rr)
	slog.InfoContext(ctx, fmt.Sprintf("[REFRESH_MENTAL_MODEL_TASK] Completed for bank_id=%s, mental_model_id=%s", bankID, id))
	s.tellRefreshed(ctx, bankID, row, rr)
	name := row.Name
	out := &Refreshed{MentalModelID: id, Name: &name}
	if o, ok := get(rr, "outcome").(string); ok {
		out.Outcome = &o
	}
	return out, nil
}

func (s *Service) tellRefreshed(ctx context.Context, bankID string, row *mentalmodels.Row, rr *pyjson.OrderedMap) {
	if s.Engine.Validator == nil {
		return
	}
	facts, models := 0, 0
	if basedOn, ok := get(rr, "based_on").(*pyjson.OrderedMap); ok {
		for k, v := range basedOn.All() {
			if k == "mental_models" || k == "mental-models" {
				models += int(pyLen(v))
			} else {
				facts += int(pyLen(v))
			}
		}
	}
	content := ""
	if row.Content != nil {
		content = *row.Content
	}
	query := ""
	if row.SourceQuery != nil {
		query = *row.SourceQuery
	}
	by := engine.Actor(ctx, &engine.RequestContext{Internal: true})
	s.Engine.Tell(ctx, "mental_model_refresh", func(v plugin.OperationValidator) error {
		return v.OnMentalModelRefreshComplete(ctx, &plugin.MentalModelRefresh{By: by, Bank: bankID, Model: row.ID,
			QueryTokens: s.Models.CountTokens(query), OutputTokens: s.Models.CountTokens(content),
			FactsUsed: facts, MentalModelsUsed: models})
	})
}

func (s *Service) deferWithinMinInterval(ctx context.Context, bankID, id string) error {
	e := s.Engine
	bankConfig, err := e.Resolver.BankConfig(ctx, bankID, true)
	if err != nil {
		return err
	}
	var last *time.Time
	var trigger *string
	err = func() error {
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		return c.QueryRow(ctx, `
                SELECT last_refreshed_at, trigger
                FROM `+e.Names.Table(ctx, "mental_models")+`
                WHERE bank_id = $1 AND id = $2
                `, bankID, id).Scan(&last, &trigger)
	}()
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var trig any
	if trigger != nil {
		trig = *trigger
	}
	interval, err := ResolveMinRefreshInterval(trig, bankConfig)
	if pe := (*pyval.Exception)(nil); errors.As(err, &pe) {
		return &pyerrors.Error{Class: pe.Class, Msg: pe.Msg}
	}
	if err != nil || interval <= 0 || last == nil {
		return err
	}
	due, err := refreshDueAt(last.UTC(), interval)
	if err != nil {
		return err
	}
	if !e.Clock.Now().Before(due) {
		return nil
	}
	return &tasks.DeferOperation{At: due, Reason: fmt.Sprintf("min_refresh_interval_seconds=%d for mental model %s: "+
		"last refreshed at %s, next refresh due at %s", interval, id, pyfmt.Isoformat(last.UTC()), pyfmt.Isoformat(due))}
}

// refreshDueAt is last + timedelta(seconds=interval) for interval > 0, with the OverflowError
// texts of timedelta construction and of datetime addition.
func refreshDueAt(last time.Time, interval int64) (time.Time, error) {
	const maxDeltaDays = 999999999
	days := interval / 86400
	if days > math.MaxInt32 {
		return time.Time{}, &pyerrors.Error{Class: "OverflowError", Msg: "Python int too large to convert to C int"}
	}
	if days > maxDeltaDays {
		return time.Time{}, &pyerrors.Error{Class: "OverflowError", Msg: fmt.Sprintf("days=%d; must have magnitude <= %d", days, maxDeltaDays)}
	}
	due := time.Unix(last.Unix()+interval, int64(last.Nanosecond())).In(last.Location())
	if due.Year() > 9999 {
		return time.Time{}, &pyerrors.Error{Class: "OverflowError", Msg: "date value out of range"}
	}
	return due, nil
}

func (s *Service) mergeOperationMetadata(ctx context.Context, opID string, md *pyjson.OrderedMap, what string) {
	if opID == "" {
		return
	}
	err := func() error {
		op, err := uuid.Parse(opID)
		if err != nil {
			return err
		}
		text, err := pyjson.Dumps(md, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return err
		}
		c, err := s.acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		_, err = c.Exec(ctx, `
                    UPDATE `+s.Engine.Names.Table(ctx, "async_operations")+`
                    SET result_metadata = COALESCE(result_metadata, '{}'::jsonb) || $2::jsonb,
                        updated_at = now()
                    WHERE operation_id = $1
                    `, op.String(), text)
		return err
	}()
	if err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to write refresh %s metadata for %s: %v", what, opID, err))
	}
}

func (s *Service) writeFailureMetadata(ctx context.Context, opID, outcome, reason string) {
	s.mergeOperationMetadata(ctx, opID, operations.RefreshMentalModelFailureMetadata{Outcome: outcome, FailureReason: reason}.ToMap(), "failure")
}

func pyLen(v any) int64 {
	switch x := v.(type) {
	case []any:
		return int64(len(x))
	case *pyjson.OrderedMap:
		return int64(x.Len())
	case string:
		return int64(utf8.RuneCountInString(x))
	}
	return 0
}

func (s *Service) writeOutcomeMetadata(ctx context.Context, opID string, row *mentalmodels.Row, rr *pyjson.OrderedMap) {
	content := ""
	if row.Content != nil {
		content = *row.Content
	}
	stripped := pyfmt.Strip(content)
	counts := pyjson.NewOrderedMap()
	if basedOn, ok := get(rr, "based_on").(*pyjson.OrderedMap); ok {
		for k, v := range basedOn.All() {
			counts.Set(k, pyLen(v))
		}
	}
	md := operations.RefreshMentalModelOutcomeMetadata{ContentLen: int64(utf8.RuneCountInString(content)),
		PopulatedContent: stripped != "" && stripped != LegacyPendingPlaceholder, BasedOnCounts: counts,
		DeltaOpsApplied: pyLen(get(rr, "delta_operations_applied")), DeltaOpsSkipped: pyLen(get(rr, "delta_operations_skipped"))}
	if o, ok := get(rr, "outcome").(string); ok {
		md.Outcome = &o
	}
	s.mergeOperationMetadata(ctx, opID, md.ToMap(), "outcome")
}
