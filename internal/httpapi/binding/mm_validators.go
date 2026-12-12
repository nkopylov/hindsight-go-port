package binding

import (
	"fmt"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/configresolver"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func init() {
	functions["hindsight_api.api.http.CreateMentalModelRequest.validate_id"] = mentalModelID
	functions["hindsight_api.engine.response_models.MentalModelTrigger.validate_fact_types"] = triggerFactTypes
	functions["hindsight_api.engine.response_models.MentalModelTrigger.validate_refresh_cron"] = triggerCron
	functions["hindsight_api.engine.response_models.MentalModelTrigger.validate_refresh_exclusivity"] = triggerExclusive
	functions["hindsight_api.engine.response_models.MentalModelTrigger.validate_tag_groups_are_exact"] = triggerGroupsExact
	functions["hindsight_api.engine.response_models.MentalModelTrigger.validate_trigger_response_schema"] = triggerResponseSchema
}

func mentalModelID(_ *Function, in any) (any, []ErrorDetail) {
	s, ok := in.(string)
	if !ok || s == "" {
		return in, nil
	}
	if p := banks.IDProblem(s, "Mental model id"); p != "" {
		return nil, valueError(in, p)
	}
	return in, nil
}

func triggerFactTypes(_ *Function, in any) (any, []ErrorDetail) {
	if l, ok := in.([]any); ok && len(l) == 0 {
		return nil, valueError(in, "fact_types must not be empty. Use null to include all fact types.")
	}
	return in, nil
}

func triggerCron(f *Function, in any) (any, []ErrorDetail) {
	s, ok := in.(string)
	if !ok {
		return in, nil
	}
	s = pyfmt.Strip(s)
	if s == "" {
		return nil, nil
	}
	if !configresolver.CronValid(s) {
		r, _ := pyfmt.Repr(s)
		return nil, valueError(in, fmt.Sprintf("%s is not a valid cron expression: %s", f.FieldName, r))
	}
	return s, nil
}

func triggerExclusive(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	rac, _ := m.Fields.Get("refresh_after_consolidation")
	cron, _ := m.Fields.Get("refresh_cron")
	if b, _ := rac.(bool); b {
		if s, _ := cron.(string); s != "" {
			return nil, valueError(in, "refresh_after_consolidation and refresh_cron are mutually exclusive: "+
				"a mental model refreshes either after consolidation or on a cron schedule, not both.")
		}
	}
	return in, nil
}

func groupNeedsResolution(v any) bool {
	m, ok := v.(*Model)
	if !ok {
		return false
	}
	if r, ok := m.Fields.Get("resolve"); ok {
		return r != "exact"
	}
	if fs, ok := m.Fields.Get("filters"); ok {
		l, _ := fs.([]any)
		for _, c := range l {
			if groupNeedsResolution(c) {
				return true
			}
		}
		return false
	}
	if f, ok := m.Fields.Get("filter"); ok {
		return groupNeedsResolution(f)
	}
	return false
}

func triggerGroupsExact(_ *Function, in any) (any, []ErrorDetail) {
	l, ok := in.([]any)
	if !ok {
		return in, nil
	}
	for _, g := range l {
		if groupNeedsResolution(g) {
			return nil, valueError(in, "resolve='fuzzy' is not supported in a trigger's tag_groups. A stored scope must "+
				"be exact; use it on a recall or reflect request instead.")
		}
	}
	return in, nil
}

var responseSchemaPropertyTypes = map[string]bool{"string": true, "number": true, "integer": true, "boolean": true, "array": true, "object": true}

// ResponseSchemaProblem is why schema cannot drive structured output, or "".
func ResponseSchemaProblem(schema any) string {
	m, ok := schema.(*pyjson.OrderedMap)
	if !ok {
		return "response_schema must be a JSON object"
	}
	if t, ok := m.Get("type"); ok && t != nil && t != "object" {
		return `response_schema must be an object schema (its "type" must be "object")`
	}
	propsV, _ := m.Get("properties")
	props, ok := propsV.(*pyjson.OrderedMap)
	if !ok || props.Len() == 0 {
		return "response_schema must define a non-empty 'properties' object"
	}
	for name, prop := range props.All() {
		pm, ok := prop.(*pyjson.OrderedMap)
		if !ok {
			return fmt.Sprintf("response_schema property '%s' must be an object", name)
		}
		pt, ok := pm.Get("type")
		if !ok || pt == nil {
			continue
		}
		if s, isStr := pt.(string); !isStr || !responseSchemaPropertyTypes[s] {
			str := s
			if !isStr {
				str = pyval.Repr(pt)
			}
			return fmt.Sprintf("response_schema property '%s' has unsupported type '%s'; expected one of "+
				"['array', 'boolean', 'integer', 'number', 'object', 'string']", name, str)
		}
	}
	reqV, ok := m.Get("required")
	if !ok || reqV == nil {
		return ""
	}
	req, ok := reqV.([]any)
	if !ok {
		return "response_schema 'required' must be a list of property names"
	}
	var unknown []string
	for _, it := range req {
		s, ok := it.(string)
		if !ok {
			return "response_schema 'required' must be a list of property names"
		}
		if _, ok := props.Get(s); !ok {
			unknown = append(unknown, s)
		}
	}
	if len(unknown) > 0 {
		return "response_schema 'required' references unknown properties: " + pyval.ReprStrings(unknown)
	}
	return ""
}

func triggerResponseSchema(_ *Function, in any) (any, []ErrorDetail) {
	if in == nil {
		return in, nil
	}
	if p := ResponseSchemaProblem(in); p != "" {
		return nil, valueError(in, p)
	}
	return in, nil
}
