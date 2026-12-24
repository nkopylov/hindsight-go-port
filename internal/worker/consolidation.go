package worker

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/operations/submit"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

func payloadStrings(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("want a list, got %T", v)
	}
	out := make([]string, len(list))
	for i, x := range list {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("want a string, got %T", x)
		}
		out[i] = s
	}
	return out, nil
}

// consolidationRequest reads a consolidation task's payload.
func consolidationRequest(t *Task, opID string) (consolidation.Request, error) {
	req := consolidation.Request{BankID: payloadString(t, "bank_id"), OperationID: opID, RC: &engine.RequestContext{Internal: true}}
	if v, _ := t.Payload.Get("observation_scopes"); v != nil {
		list, ok := v.([]any)
		if !ok {
			return req, fmt.Errorf("observation_scopes is a %T", v)
		}
		req.ObservationScopes = make([][]string, len(list))
		for i, s := range list {
			scope, err := payloadStrings(s)
			if err != nil {
				return req, fmt.Errorf("observation_scopes[%d]: %w", i, err)
			}
			req.ObservationScopes[i] = scope
		}
	}
	if v, _ := t.Payload.Get("pending_refresh_tags"); v != nil {
		tags, err := payloadStrings(v)
		if err != nil {
			return req, fmt.Errorf("pending_refresh_tags: %w", err)
		}
		req.PendingRefreshTags = tags
	}
	v, _ := t.Payload.Get("caller_requested")
	req.CallerRequested = pyval.Truthy(v)
	return req, nil
}

// consolidation runs a consolidation task and returns the job's result; with LLM provider "none"
// it skips the job. A run that went through queues a vector-index reconcile for the
// observations it may have added.
func (x *Executor) consolidation(ctx context.Context, t *Task) (*pyjson.OrderedMap, error) {
	opID := payloadString(t, "operation_id")
	req, err := consolidationRequest(t, opID)
	if err != nil {
		return nil, err
	}
	if req.BankID == "" {
		return nil, pyval.ValueError("bank_id is required for consolidation task")
	}
	if x.Engine.Config.Static.LLMProvider == "none" {
		slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] Skipping consolidation for bank %s: LLM provider is 'none'", req.BankID))
		out := pyjson.NewOrderedMap()
		out.Set("memories_processed", int64(0))
		out.Set("skipped", true)
		return out, nil
	}
	spanCtx, span := tracing.StartOperation(ctx, "consolidation", req.BankID)
	result, err := x.Consolidation.Run(spanCtx, req)
	span.Finish(err)
	if err != nil {
		return nil, err
	}
	processed, ok := result.Get("memories_processed")
	if !ok {
		processed = int64(0)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[CONSOLIDATION] bank=%s completed: %v processed", req.BankID, processed))
	if _, err := submit.VectorIndexMaintenance(ctx, x.Engine, req.RC, req.BankID, true); err != nil {
		slog.WarnContext(ctx, fmt.Sprintf("Failed to submit vector index maintenance after consolidation for bank %s: %v", req.BankID, err))
	}
	return result, nil
}
