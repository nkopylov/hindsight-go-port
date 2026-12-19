// Package refresh is the mental model refresh pipeline: one pass over a model that resolves its
// scope, chooses full or delta, runs reflect under a database-time snapshot, applies structured
// delta operations, and reports what it produced without writing anything.
package refresh

import (
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/reflect/tools"
)

// pyStr is Python's str() of a decoded JSON value.
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

func get(m *pyjson.OrderedMap, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

// Watermark is what one newest-memory reading over a model's scope answers: newest, unclamped,
// says whether there is anything to read; the watermark is newest kept strictly below
// openWritesFloor, then raised to the model's current one so it never moves backwards. Both are nil
// when the scope holds nothing.
func Watermark(newest, current, openWritesFloor *time.Time) (newestInScope, watermark *time.Time) {
	if newest == nil {
		return nil, nil
	}
	w := capBelowOpenWrites(*newest, openWritesFloor)
	if current != nil && current.After(w) {
		return newest, current
	}
	return newest, &w
}

// capBelowOpenWrites is newestSeen, or one microsecond (Postgres' resolution) below floor when an
// open write started at or before it.
func capBelowOpenWrites(newestSeen time.Time, floor *time.Time) time.Time {
	if floor == nil || floor.After(newestSeen) {
		return newestSeen
	}
	return floor.Add(-time.Microsecond)
}

type factKey struct{ factType, id string }

// CountRetrievedFacts counts what a refresh's tool calls returned, by fact type in first-seen
// order: recall and expand memories, search_observations observations, search_mental_models
// models. An item with an id is counted once per fact type.
func CountRetrievedFacts(trace []reflect.ToolCall) (*pyjson.OrderedMap, error) {
	counts := pyjson.NewOrderedMap()
	seen := map[factKey]bool{}
	tally := func(factType string, id any) {
		if id != nil {
			k := factKey{factType, pyStr(id)}
			if seen[k] {
				return
			}
			seen[k] = true
		}
		n, _ := counts.Get(factType)
		c, _ := n.(int64)
		counts.Set(factType, c+1)
	}
	for _, tc := range trace {
		output := tc.Output
		if output == nil {
			output = pyjson.NewOrderedMap()
		}
		memories, err := tools.ReturnedMemories(tc.Tool, output)
		if err != nil {
			return nil, &pyval.Exception{Class: "ValidationError", Msg: err.Error()}
		}
		for _, m := range memories {
			tally(m.FactType, m.ID)
		}
		var key, factType string
		switch tc.Tool {
		case "search_observations":
			key, factType = "observations", "observation"
		case "search_mental_models":
			key, factType = "mental_models", "mental-models"
		default:
			continue
		}
		items, err := pyval.Iter(orEmptyList(get(output, key)))
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			m, ok := it.(*pyjson.OrderedMap)
			if !ok {
				return nil, &pyval.Exception{Class: "AttributeError",
					Msg: "'" + pyval.TypeName(it) + "' object has no attribute 'get'"}
			}
			tally(factType, get(m, "id"))
		}
	}
	return counts, nil
}

// orEmptyList is Python's `v or []`.
func orEmptyList(v any) any {
	if !pyval.Truthy(v) {
		return []any{}
	}
	return v
}

var windowBoundedTools = map[string]bool{"recall": true, "search_observations": true}

// SummarizeToolCalls converts reflect's tool trace into the refresh trace's shape. The window
// bound is recorded on the tools that apply it.
func SummarizeToolCalls(trace []reflect.ToolCall, createdAfter *time.Time) []refreshtypes.TraceToolCall {
	out := make([]refreshtypes.TraceToolCall, 0, len(trace))
	for _, tc := range trace {
		var count *int64
		for _, key := range []string{"memories", "observations", "mental_models", "chunks", "results"} {
			if l, ok := get(tc.Output, key).([]any); ok {
				n := int64(len(l))
				count = &n
				break
			}
		}
		var output *pyjson.OrderedMap
		if tc.Output != nil && tc.Output.Len() > 0 {
			output = tc.Output
		}
		var updatedAt *time.Time
		if windowBoundedTools[tc.Tool] {
			updatedAt = createdAfter
		}
		out = append(out, refreshtypes.TraceToolCall{
			Tool: tc.Tool, Reason: tc.Reason, Input: tc.Input, Output: output, UpdatedAt: updatedAt,
			ResultCount: count, DurationMs: tc.DurationMS, Iteration: int64(tc.Iteration), StartedAtMs: tc.StartedAtMS,
		})
	}
	return out
}

// OperationDetails is the typed outcome of a finished refresh_mental_model operation, dumped;
// nil for another type, an unfinished refresh or values this build has no name for.
func OperationDetails(operationType string, resultMetadata *pyjson.OrderedMap) *pyjson.OrderedMap {
	d := operations.OperationDetails(operationType, resultMetadata)
	if d == nil {
		return nil
	}
	out := refreshtypes.OperationDetails{Outcome: refreshtypes.RefreshOutcome(d.Outcome)}
	if d.FailureReason != nil {
		r := refreshtypes.RefreshFailureReason(*d.FailureReason)
		out.FailureReason = &r
	}
	return out.ModelDump()
}

// DeltaFailureReason narrows a delta run's fallback reason to the failure vocabulary.
func DeltaFailureReason(fallback *refreshtypes.ModeFallbackReason) refreshtypes.RefreshFailureReason {
	if fallback != nil {
		switch *fallback {
		case refreshtypes.FallbackStructuredDocUnreadable, refreshtypes.FallbackDeltaOpsFailed,
			refreshtypes.FallbackDeltaOpsAllSkipped:
			return refreshtypes.RefreshFailureReason(*fallback)
		}
	}
	return refreshtypes.FailureDeltaNotApplied
}
