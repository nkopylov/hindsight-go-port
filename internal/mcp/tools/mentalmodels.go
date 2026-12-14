package tools

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/nkopylov/hindsight-go-port/internal/mcp/args"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/server"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func init() {
	register("list_mental_models", listMentalModelsTool)
	register("get_mental_model", getMentalModelTool)
	register("create_mental_model", createMentalModelTool)
	register("update_mental_model", updateMentalModelTool)
	register("delete_mental_model", deleteMentalModelTool)
	register("refresh_mental_model", refreshMentalModelTool)
	register("clear_mental_model", clearMentalModelTool)
	register("list_directives", listDirectivesTool)
	register("create_directive", createDirectiveTool)
	register("delete_directive", deleteDirectiveTool)
}

const exclusiveRefresh = "refresh_after_consolidation and refresh_cron are mutually exclusive: " +
	"a mental model refreshes either after consolidation or on a cron schedule, not both."

// TriggerPatch is the trigger patch sent to the engine: the trigger fields the caller set, then the
// legacy flat shorthands (tagsMatch, refreshAfterConsolidation) folded in. A shorthand that
// disagrees with the same trigger field is refused. nil when nothing was set.
func TriggerPatch(t *catalog.TriggerInput, tagsMatch *string, refreshAfterConsolidation *bool) (*pyjson.OrderedMap, error) {
	patch := triggerDump(t)
	for _, l := range []struct {
		field, param string
		value        any
	}{
		{"tags_match", "tags_match", optString(tagsMatch)},
		{"refresh_after_consolidation", "trigger_refresh_after_consolidation", optBool(refreshAfterConsolidation)},
	} {
		if l.value == nil {
			continue
		}
		if cur, ok := patch.Get(l.field); ok && cur != l.value {
			a, _ := pyfmt.Repr(cur)
			b, _ := pyfmt.Repr(l.value)
			return nil, &valueError{fmt.Sprintf("trigger.%s=%s conflicts with %s=%s; set it in one place", l.field, a, l.param, b)}
		}
		patch.Set(l.field, l.value)
	}
	rac, _ := patch.Get("refresh_after_consolidation")
	cron, _ := patch.Get("refresh_cron")
	if truthy(rac) && truthy(cron) {
		return nil, &valueError{exclusiveRefresh}
	}
	if patch.Len() == 0 {
		return nil, nil
	}
	return patch, nil
}

// triggerDump is model_dump(exclude_unset=True) of the trigger input, in field order.
func triggerDump(t *catalog.TriggerInput) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	if t == nil {
		return out
	}
	set := map[string]bool{}
	for _, k := range t.Set {
		set[k] = true
	}
	v := reflect.ValueOf(t).Elem()
	for i := range v.NumField() {
		name := v.Type().Field(i).Tag.Get("json")
		if !set[name] {
			continue
		}
		out.Set(name, plainValue(v.Field(i)))
	}
	return out
}

func plainValue(f reflect.Value) any {
	switch f.Kind() {
	case reflect.Pointer:
		if f.IsNil() {
			return nil
		}
		if m, ok := f.Interface().(*pyjson.OrderedMap); ok {
			return m
		}
		return plainValue(f.Elem())
	case reflect.Slice:
		if f.IsNil() {
			return nil
		}
		out := make([]any, f.Len())
		for i := range out {
			out[i] = plainValue(f.Index(i))
		}
		return out
	case reflect.String:
		return f.String()
	case reflect.Bool:
		return f.Bool()
	case reflect.Int:
		return int(f.Int())
	}
	return f.Interface()
}

func optString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optBool(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

// truthy is Python's bool() of a decoded value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x != nil && x.Len() > 0
	}
	return true
}

// item is obj[key] on an engine dict, with Python's TypeError and KeyError texts.
func item(m *pyjson.OrderedMap, key string) (any, error) {
	if m == nil {
		return nil, errors.New("'NoneType' object is not subscriptable")
	}
	v, ok := m.Get(key)
	if !ok {
		r, _ := pyfmt.Repr(key)
		return nil, errors.New(r)
	}
	return v, nil
}

func mmNotFound(id, bank string) error {
	return notFound("Mental model '%s' not found in bank '%s'", id, bank)
}

func listMentalModelsTool(ctx context.Context, x *call, a *catalog.ListMentalModelsArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing mental models", extra: []any{"items", []any{}}}, func(bank string) (any, error) {
		page, err := x.Engine.ListMentalModels(ctx, x.rc(), bank, a.Tags, a.Limit, a.Offset)
		if err != nil {
			return nil, err
		}
		return om("items", page.Items, "total", page.Total), nil
	})
}

func getMentalModelTool(ctx context.Context, x *call, a *catalog.GetMentalModelArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "getting mental model"}, func(bank string) (any, error) {
		m, err := x.Engine.GetMentalModel(ctx, x.rc(), bank, a.MentalModelID, a.Detail)
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, mmNotFound(a.MentalModelID, bank)
		}
		return m, nil
	})
}

func createMentalModelTool(ctx context.Context, x *call, a *catalog.CreateMentalModelArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, compact: true, action: "creating mental model", policy: expected}
	return x.run(ctx, s, func(bank string) (any, error) {
		if msg := args.ValidateMentalModelInputs(&a.Name, &a.SourceQuery, &a.MaxTokens, a.TagsMatch); msg != "" {
			return nil, notFound("%s", msg)
		}
		trigger, err := TriggerPatch(a.Trigger, a.TagsMatch, a.TriggerRefreshAfterConsolidation)
		if err != nil {
			return nil, err
		}
		if trigger == nil && a.Trigger == nil {
			trigger = om("refresh_after_consolidation", false)
		}
		model, err := x.Engine.CreateMentalModel(ctx, x.rc(), &MentalModelCreate{BankID: bank, Name: a.Name,
			SourceQuery: a.SourceQuery, MentalModelID: a.MentalModelID, Tags: a.Tags, MaxTokens: a.MaxTokens, Trigger: trigger})
		if err != nil {
			return nil, err
		}
		id, err := item(model, "id")
		if err != nil {
			return nil, err
		}
		res, err := x.Engine.SubmitAsyncRefreshMentalModel(ctx, x.rc(), bank, fmt.Sprint(id))
		if err != nil {
			return nil, err
		}
		opID, err := item(res, "operation_id")
		if err != nil {
			return nil, err
		}
		return om("mental_model_id", id, "operation_id", opID, "status", "created",
			"message", fmt.Sprintf("Mental model '%s' created. Content is being generated asynchronously.", a.Name)), nil
	})
}

func updateMentalModelTool(ctx context.Context, x *call, a *catalog.UpdateMentalModelArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "updating mental model"}, func(bank string) (any, error) {
		if msg := args.ValidateMentalModelInputs(a.Name, a.SourceQuery, a.MaxTokens, a.TagsMatch); msg != "" {
			return nil, notFound("%s", msg)
		}
		trigger, err := TriggerPatch(a.Trigger, a.TagsMatch, a.TriggerRefreshAfterConsolidation)
		if err != nil {
			return nil, err
		}
		m, err := x.Engine.UpdateMentalModel(ctx, x.rc(), &MentalModelUpdate{BankID: bank, MentalModelID: a.MentalModelID,
			Name: a.Name, SourceQuery: a.SourceQuery, MaxTokens: a.MaxTokens, Tags: a.Tags, Trigger: trigger})
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, mmNotFound(a.MentalModelID, bank)
		}
		return m, nil
	})
}

func deleteMentalModelTool(ctx context.Context, x *call, a *catalog.DeleteMentalModelArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "deleting mental model"}, func(bank string) (any, error) {
		deleted, err := x.Engine.DeleteMentalModel(ctx, x.rc(), bank, a.MentalModelID)
		if err != nil {
			return nil, err
		}
		if !deleted {
			return nil, mmNotFound(a.MentalModelID, bank)
		}
		return om("status", "deleted", "mental_model_id", a.MentalModelID), nil
	})
}

func refreshMentalModelTool(ctx context.Context, x *call, a *catalog.RefreshMentalModelArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, compact: true, action: "refreshing mental model", policy: expected}
	return x.run(ctx, s, func(bank string) (any, error) {
		res, err := x.Engine.SubmitAsyncRefreshMentalModel(ctx, x.rc(), bank, a.MentalModelID)
		if err != nil {
			return nil, err
		}
		opID, err := item(res, "operation_id")
		if err != nil {
			return nil, err
		}
		return om("operation_id", opID, "status", "queued",
			"message", fmt.Sprintf("Refresh queued for mental model '%s'.", a.MentalModelID)), nil
	})
}

func clearMentalModelTool(ctx context.Context, x *call, a *catalog.ClearMentalModelArgs) (*server.Result, error) {
	s := spec{bankID: a.BankID, compact: true, action: "clearing mental model", policy: expected}
	return x.run(ctx, s, func(bank string) (any, error) {
		res, err := x.Engine.ClearMentalModel(ctx, x.rc(), bank, a.MentalModelID)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return nil, notFound("Mental model '%s' not found", a.MentalModelID)
		}
		id, err := item(res, "id")
		if err != nil {
			return nil, err
		}
		return om("mental_model_id", id, "status", "cleared",
			"message", fmt.Sprintf("Mental model '%s' content cleared. Call refresh_mental_model to rebuild.", a.MentalModelID)), nil
	})
}

func listDirectivesTool(ctx context.Context, x *call, a *catalog.ListDirectivesArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "listing directives", extra: []any{"items", []any{}}}, func(bank string) (any, error) {
		page, err := x.Engine.ListDirectives(ctx, x.rc(), bank, a.Tags, a.ActiveOnly, a.Limit, a.Offset)
		if err != nil {
			return nil, err
		}
		return om("items", page.Items, "total", page.Total), nil
	})
}

func createDirectiveTool(ctx context.Context, x *call, a *catalog.CreateDirectiveArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, action: "creating directive"}, func(bank string) (any, error) {
		return x.Engine.CreateDirective(ctx, x.rc(), &DirectiveCreate{BankID: bank, Name: a.Name, Content: a.Content,
			Priority: a.Priority, IsActive: a.IsActive, Tags: a.Tags})
	})
}

func deleteDirectiveTool(ctx context.Context, x *call, a *catalog.DeleteDirectiveArgs) (*server.Result, error) {
	return x.run(ctx, spec{bankID: a.BankID, compact: true, action: "deleting directive"}, func(bank string) (any, error) {
		deleted, err := x.Engine.DeleteDirective(ctx, x.rc(), bank, a.DirectiveID)
		if err != nil {
			return nil, err
		}
		if !deleted {
			return nil, notFound("Directive '%s' not found", a.DirectiveID)
		}
		return om("status", "deleted", "directive_id", a.DirectiveID), nil
	})
}
