package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

const recallRoute = "/v1/default/banks/{bank_id}/memories/recall"

func init() {
	register("retain", retainTool)
	register("sync_retain", syncRetainTool)
	register("recall", recallTool)
	register("reflect", reflectTool)
}

func statusError(msg string) *pyjson.OrderedMap { return om("status", "error", "message", msg) }

func retainTool(ctx context.Context, x *call, a *catalog.RetainArgs) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, a.BankID)
	if err != nil {
		return nil, escaped("retain", err)
	}
	if !ok {
		return x.dict(statusError("No bank_id configured"))
	}
	item, msg := args.BuildContentDict(a.Content, a.Context, a.Timestamp, a.Tags, a.Metadata, a.DocumentID, a.Strategy, a.UpdateMode, a.ObservationScopes)
	if msg != "" {
		return x.dict(statusError(msg))
	}
	res, err := x.Engine.SubmitAsyncRetain(ctx, x.rc(), bank, []args.ContentDict{item}, item.Strategy)
	if err != nil {
		x.logRetain("Retain rejected", "Error storing memory", err)
		return x.dict(statusError(err.Error()))
	}
	var opID any
	if res != nil {
		opID, _ = res.Get("operation_id")
	}
	return x.dict(om("status", "accepted", "message", "Memory storage initiated", "operation_id", opID))
}

func syncRetainTool(ctx context.Context, x *call, a *catalog.SyncRetainArgs) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, a.BankID)
	if err != nil {
		return nil, escaped("sync_retain", err)
	}
	if !ok {
		return x.dict(statusError("No bank_id configured"))
	}
	item, msg := args.BuildContentDict(a.Content, a.Context, a.Timestamp, a.Tags, a.Metadata, a.DocumentID, a.Strategy, nil, a.ObservationScopes)
	if msg != "" {
		return x.dict(statusError(msg))
	}
	res, err := x.Engine.RetainBatch(ctx, x.rc(), bank, []args.ContentDict{item}, item.Strategy)
	if err != nil {
		x.logRetain("Sync retain rejected", "Error in sync retain", err)
		return x.dict(statusError(err.Error()))
	}
	ids := []any{}
	for _, batch := range res {
		for _, id := range batch {
			ids = append(ids, id)
		}
	}
	return x.dict(om("status", "completed", "message", "Memory stored successfully", "memory_ids", ids))
}

func (x *call) logRetain(rejected, failed string, err error) {
	var ve *ValidationError
	if errors.As(err, &ve) {
		x.log().Warn(fmt.Sprintf("%s: %s", rejected, err))
		return
	}
	x.log().Error(fmt.Sprintf("%s: %s", failed, err))
}

// budget maps a budget name like the tools' budget_map, def for any other name.
func budget(name string, def Budget) Budget {
	switch b := Budget(pyfmt.Lower(name)); b {
	case BudgetLow, BudgetMid, BudgetHigh:
		return b
	}
	return def
}

func recallTool(ctx context.Context, x *call, a *catalog.RecallArgs) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, a.BankID)
	if err == nil && !ok {
		if x.multi {
			return x.text("Error: No bank_id configured")
		}
		return x.fail("No bank_id configured", "results", []any{})
	}
	var dump any
	if err == nil {
		var p *RecallParams
		if p, err = recallParams(bank, a); err == nil {
			dump, err = x.Engine.Recall(ctx, x.rc(), p)
		}
		var zone string
		if err == nil {
			zone, err = x.Engine.BankTimezone(ctx, x.rc(), bank)
		}
		var tz *time.Location
		if err == nil {
			tz, err = bankZone(zone)
		}
		if err == nil {
			dump = MCPRecall(dump, tz)
		}
	}
	if err != nil {
		var ve *ValidationError
		if errors.As(err, &ve) {
			x.log().Warn(fmt.Sprintf("Recall rejected: %s", err))
		} else if !errors.As(err, new(*valueError)) {
			x.log().Error(fmt.Sprintf("Error searching: %s", err))
		}
		return x.fail(err.Error(), "results", []any{})
	}
	if x.multi {
		b, err := ModelJSON(dump)
		if err != nil {
			return x.fail(err.Error(), "results", []any{})
		}
		return x.text(string(b))
	}
	return x.dict(dump)
}

// valueError is a ValueError the tool raises itself (argument checks the schema does not make).
type valueError struct{ msg string }

func (e *valueError) Error() string { return e.msg }

func recallParams(bank string, a *catalog.RecallArgs) (*RecallParams, error) {
	if a.Tags != nil && a.TagGroups != nil {
		return nil, &valueError{"'tags' and 'tag_groups' are mutually exclusive. Use 'tag_groups' for compound filtering."}
	}
	p := &RecallParams{BankID: bank, Query: a.Query, PreferObservations: a.PreferObservations,
		Budget: budget(a.Budget, BudgetHigh), MaxTokens: a.MaxTokens,
		IncludeChunks: a.IncludeChunks, MaxChunkTokens: a.MaxChunkTokens,
		IncludeEntities: a.IncludeEntities, MaxEntityTokens: a.MaxEntityTokens,
		IncludeSourceFacts: a.IncludeSourceFacts, MaxSourceFacts: a.MaxSourceFactsTokens}
	p.FactTypes = a.Types
	if p.FactTypes == nil {
		p.FactTypes = append([]string{}, recall.DefaultFactTypes...)
	}
	if a.Tags != nil {
		m := tags.Match(a.TagsMatch)
		p.Tags, p.TagsMatch = a.Tags, &m
	}
	if a.TagGroups != nil {
		raw := make([]any, len(a.TagGroups))
		for i, g := range a.TagGroups {
			raw[i] = g
		}
		groups, err := tags.ParseGroups(raw)
		if err != nil {
			return nil, &valueError{err.Error()}
		}
		p.TagGroups = groups
	}
	if a.QueryTimestamp != nil {
		d, err := args.ParseTimestamp(*a.QueryTimestamp)
		if err != nil {
			return nil, &valueError{err.Error()}
		}
		p.QuestionDate = &d
	}
	if a.MinScores != nil {
		var err error
		if p.MinScores, err = minScores(a.MinScores); err != nil {
			return nil, err
		}
	}
	if a.TemporalWindow != nil {
		m, err := bodyModel("temporal_window", "TemporalWindow", a.TemporalWindow)
		if err != nil {
			return nil, err
		}
		p.TemporalWindow = &TemporalWindow{Start: timeField(m, "start"), End: timeField(m, "end")}
	}
	if a.Rerank != nil {
		m, err := bodyModel("rerank", "RerankOptions", a.Rerank)
		if err != nil {
			return nil, err
		}
		p.Rerank, p.Prune, p.Dedup = true, boolField(m, "prune"), boolField(m, "dedup")
	}
	return p, nil
}

// minScores is MinScores.model_validate of a min_scores argument; nil for none.
func minScores(in *pyjson.OrderedMap) (*MinScores, error) {
	if in == nil {
		return nil, nil
	}
	m, err := bodyModel("min_scores", "MinScores", in)
	if err != nil {
		return nil, err
	}
	return &MinScores{Semantic: floatField(m, "semantic"), Keyword: floatField(m, "keyword"),
		Reranker: floatField(m, "reranker"), Final: floatField(m, "final")}, nil
}

// bodyModel is Model.model_validate of a recall request field's model.
func bodyModel(field, model string, in *pyjson.OrderedMap) (*binding.Model, error) {
	v, err := binding.BodyField(recallRoute, field, in)
	if err != nil {
		return nil, &valueError{validationText(model, err)}
	}
	m, ok := v.(*binding.Model)
	if !ok {
		return nil, fmt.Errorf("%s: validated to %T", model, v)
	}
	return m, nil
}

// validationText is the port's str() of a pydantic ValidationError (P5-DV-13): the count, the
// model, and each error's location and message.
func validationText(model string, err error) string {
	var ve *binding.ValidationError
	if !errors.As(err, &ve) {
		return err.Error()
	}
	var b strings.Builder
	noun := "errors"
	if len(ve.Errors) == 1 {
		noun = "error"
	}
	fmt.Fprintf(&b, "%d validation %s for %s", len(ve.Errors), noun, model)
	for _, e := range ve.Errors {
		loc := make([]string, len(e.Loc))
		for i, l := range e.Loc {
			loc[i] = fmt.Sprint(l)
		}
		if len(loc) > 0 {
			fmt.Fprintf(&b, "\n%s", strings.Join(loc, "."))
		}
		fmt.Fprintf(&b, "\n  %s", e.Msg)
	}
	return b.String()
}

func floatField(m *binding.Model, k string) *float64 {
	v, _ := m.Fields.Get(k)
	switch x := v.(type) {
	case float64:
		return &x
	case int64:
		f := float64(x)
		return &f
	case int:
		f := float64(x)
		return &f
	}
	return nil
}

func boolField(m *binding.Model, k string) *bool {
	v, _ := m.Fields.Get(k)
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func timeField(m *binding.Model, k string) time.Time {
	v, _ := m.Fields.Get(k)
	switch x := v.(type) {
	case binding.DateTime:
		if x.Py != nil {
			return x.Py.Time()
		}
		return x.T
	case time.Time:
		return x
	}
	return time.Time{}
}

var traceKeys = []string{"tool_trace", "llm_trace", "directives_applied"}

func reflectTool(ctx context.Context, x *call, a *catalog.ReflectArgs) (*server.Result, error) {
	bank, ok, err := x.resolveBank(ctx, a.BankID)
	if err == nil && !ok {
		if x.multi {
			return x.text("Error: No bank_id configured")
		}
		return x.fail("No bank_id configured", "text", "")
	}
	var res *ReflectResult
	if err == nil {
		p := &ReflectParams{BankID: bank, Query: a.Query, Budget: budget(a.Budget, BudgetLow), Context: a.Context,
			MaxTokens: a.MaxTokens, ApplyAllDirectives: a.ApplyAllDirectives, ResponseSchema: a.ResponseSchema}
		if a.Tags != nil {
			m := tags.Match(a.TagsMatch)
			p.Tags, p.TagsMatch = a.Tags, &m
		}
		res, err = x.Engine.Reflect(ctx, x.rc(), p)
	}
	var drop []string
	var extra []any
	if err == nil {
		if !a.IncludeBasedOn {
			drop = append(drop, "based_on")
		}
		if !a.IncludeTrace {
			drop = append(drop, traceKeys...)
		}
		if a.ResponseSchema != nil {
			extra = []any{"structured_output", res.StructuredOutput}
		}
		if x.multi {
			var text string
			if text, err = ReflectText(res.Dump, drop, extra...); err == nil {
				return x.text(text)
			}
		} else {
			dump := res.Dump
			if dump == nil {
				dump = pyjson.NewOrderedMap()
			}
			out := without(dump, drop...)
			for i := 0; i+1 < len(extra); i += 2 {
				out.Set(extra[i].(string), extra[i+1])
			}
			return x.dict(out)
		}
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		x.log().Warn(fmt.Sprintf("Reflect rejected: %s", err))
		return x.fail(err.Error())
	}
	x.log().Error(fmt.Sprintf("Error reflecting: %s", err))
	return x.fail(err.Error(), "text", "")
}
