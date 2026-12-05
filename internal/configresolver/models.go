package configresolver

import (
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	labelValueModel = &modelV{name: "LabelValue", fields: []field{
		{name: "value", typ: strV{}, required: true},
		{name: "description", typ: strV{}, def: ""},
	}}
	mapFieldModel   = &modelV{name: "MapField"}
	labelGroupModel = &modelV{name: "LabelGroup", fields: []field{
		{name: "key", typ: strV{}, required: true},
		{name: "description", typ: strV{}, def: ""},
		{name: "type", typ: literalV{values: []string{"value", "multi-values", "text", "multi-text", "map"}}, def: "value"},
		{name: "optional", typ: boolV{}, def: true},
		{name: "tag", typ: boolV{}, def: false},
		{name: "values", typ: listV{labelValueModel}},
		{name: "fields", typ: dictV{mapFieldModel}},
	}}

	reflectDefaultOptionsModel = &modelV{name: "ReflectDefaultOptions", fields: []field{
		{name: "reflect_search_observations_max_tokens", typ: optional{intV{ge: ge(1)}}},
		{name: "reflect_search_observations_include_entities", typ: optional{boolV{}}},
		{name: "reflect_search_mental_models_max_tokens", typ: optional{intV{ge: ge(1)}}},
	}}

	strictScopePatternModel = &modelV{name: "StrictConsolidationScopePattern", extraForbid: true, fields: []field{
		{name: "tags", typ: listV{strV{}}},
		{name: "tags_match", typ: optional{strV{}}, after: func(v any) (any, error) {
			if s, ok := v.(string); ok && !slices.Contains(strategyTagsMatch, s) {
				return nil, pyval.ValueError("must be one of " + strings.Join(strategyTagsMatch, ", "))
			}
			return v, nil
		}},
	}}
	strictStrategySpecModel = &modelV{name: "StrictConsolidationStrategySpec", extraForbid: true, fields: []field{
		{name: "scopes", typ: listV{strictScopePatternModel}},
		{name: "observations_mission", typ: optional{strV{}}},
		{name: "max_observations_per_scope", typ: optional{intV{}}},
		{name: "consolidation_source_facts_max_tokens", typ: optional{intV{}}},
		{name: "consolidation_source_facts_max_tokens_per_observation", typ: optional{intV{}}},
	}}

	tagsMatchValues = []string{"any", "all", "any_strict", "all_strict", "exact"}
	tagGroupLeaf    = &modelV{name: "TagGroupLeaf", fields: []field{
		{name: "tags", typ: listV{strV{}}, required: true},
		{name: "match", typ: literalV{values: tagsMatchValues}, def: "any_strict"},
		{name: "resolve", typ: literalV{values: []string{"exact", "fuzzy"}}, def: "exact"},
	}}
	tagGroupAnd = &modelV{name: "TagGroupAnd"}
	tagGroupOr  = &modelV{name: "TagGroupOr"}
	tagGroupNot = &modelV{name: "TagGroupNot"}
	tagGroup    = unionV{members: []*modelV{tagGroupLeaf, tagGroupAnd, tagGroupOr, tagGroupNot}}

	mentalModelTriggerModel = &modelV{name: "MentalModelTrigger", after: triggerExclusivity, fields: []field{
		{name: "budget", typ: optional{literalV{values: []string{"low", "mid", "high"}, enum: true}}},
		{name: "mode", typ: literalV{values: []string{"full", "delta"}}, def: "full"},
		{name: "refresh_after_consolidation", typ: boolV{}, def: false},
		{name: "refresh_cron", typ: optional{strV{}}, after: cronAfter("refresh_cron")},
		{name: "full_refresh_cron", typ: optional{strV{}}, after: cronAfter("full_refresh_cron")},
		{name: "min_refresh_interval_seconds", typ: optional{intV{ge: ge(0)}}},
		{name: "fact_types", typ: optional{listV{literalV{values: []string{"world", "experience", "observation"}}}}, after: func(v any) (any, error) {
			if l, ok := v.([]any); ok && len(l) == 0 {
				return nil, pyval.ValueError("fact_types must not be empty. Use null to include all fact types.")
			}
			return v, nil
		}},
		{name: "exclude_mental_models", typ: boolV{}, def: false},
		{name: "exclude_mental_model_ids", typ: optional{listV{strV{}}}},
		{name: "tags_match", typ: optional{literalV{values: tagsMatchValues}}},
		{name: "tag_groups", typ: optional{listV{tagGroup}}, after: func(v any) (any, error) {
			if l, ok := v.([]any); ok && slices.ContainsFunc(l, needsResolution) {
				return nil, pyval.ValueError("resolve='fuzzy' is not supported in a trigger's tag_groups. A stored scope must " +
					"be exact; use it on a recall or reflect request instead.")
			}
			return v, nil
		}},
		{name: "include_chunks", typ: optional{boolV{}}},
		{name: "recall_max_tokens", typ: optional{intV{}}},
		{name: "recall_chunks_max_tokens", typ: optional{intV{}}},
		{name: "reflect_search_observations_max_tokens", typ: optional{intV{ge: ge(1)}}},
		{name: "reflect_search_observations_include_entities", typ: optional{boolV{}}},
		{name: "response_schema", typ: optional{dictV{}}, after: func(v any) (any, error) {
			if v != nil {
				if err := validateResponseSchema(v); err != nil {
					return nil, err
				}
			}
			return v, nil
		}},
		{name: "keep_trace", typ: boolV{}, def: false},
	}}
)

func init() {
	mapFieldModel.fields = []field{
		{name: "type", typ: literalV{values: []string{"text", "multi-text", "value", "multi-values", "map"}}, def: "text"},
		{name: "description", typ: strV{}, def: ""},
		{name: "values", typ: listV{labelValueModel}},
		{name: "fields", typ: dictV{mapFieldModel}},
	}
	tagGroupAnd.fields = []field{{name: "filters", alias: "and", typ: listV{tagGroup}, required: true}}
	tagGroupOr.fields = []field{{name: "filters", alias: "or", typ: listV{tagGroup}, required: true}}
	tagGroupNot.fields = []field{{name: "filter", alias: "not", typ: tagGroup, required: true}}
}

func needsResolution(g any) bool {
	m := g.(modelVal)
	switch m.name {
	case "TagGroupLeaf":
		return m.vals["resolve"] != "exact"
	case "TagGroupAnd", "TagGroupOr":
		return slices.ContainsFunc(m.vals["filters"].([]any), needsResolution)
	}
	return needsResolution(m.vals["filter"])
}

func cronAfter(name string) func(v any) (any, error) {
	return func(v any) (any, error) {
		s, ok := v.(string)
		if !ok {
			return v, nil
		}
		s = pyfmt.Strip(s)
		if s == "" {
			return nil, nil
		}
		if !cronValid(s) {
			return nil, pyval.ValueError(name + " is not a valid cron expression: " + pyval.Repr(s))
		}
		return s, nil
	}
}

func triggerExclusivity(vals map[string]any) error {
	if vals["refresh_after_consolidation"] == true && pyval.Truthy(vals["refresh_cron"]) {
		return pyval.ValueError("refresh_after_consolidation and refresh_cron are mutually exclusive: " +
			"a mental model refreshes either after consolidation or on a cron schedule, not both.")
	}
	return nil
}

var responseSchemaPropertyTypes = []string{"array", "boolean", "integer", "number", "object", "string"}

func validateResponseSchema(schema any) error {
	m, ok := schema.(*pyjson.OrderedMap)
	if !ok {
		return pyval.ValueError("response_schema must be a JSON object")
	}
	if t, ok := m.Get("type"); ok && t != nil && t != "object" {
		return pyval.ValueError(`response_schema must be an object schema (its "type" must be "object")`)
	}
	propsRaw, _ := m.Get("properties")
	props, ok := propsRaw.(*pyjson.OrderedMap)
	if !ok || props.Len() == 0 {
		return pyval.ValueError("response_schema must define a non-empty 'properties' object")
	}
	for name, prop := range props.All() {
		pm, ok := prop.(*pyjson.OrderedMap)
		if !ok {
			return pyval.ValueError("response_schema property '" + name + "' must be an object")
		}
		if t, ok := pm.Get("type"); ok && t != nil {
			if err := pyval.Hashable(t); err != nil {
				return err
			}
			if s, isStr := t.(string); !isStr || !slices.Contains(responseSchemaPropertyTypes, s) {
				return pyval.ValueError("response_schema property '" + name + "' has unsupported type '" + pyStr(t) + "'; " +
					"expected one of " + pyval.ReprStrings(responseSchemaPropertyTypes))
			}
		}
	}
	if req, ok := m.Get("required"); ok && req != nil {
		l, ok := req.([]any)
		names := make([]string, 0, len(l))
		for _, e := range l {
			s, isStr := e.(string)
			if !isStr {
				ok = false
				break
			}
			names = append(names, s)
		}
		if !ok {
			return pyval.ValueError("response_schema 'required' must be a list of property names")
		}
		var unknown []string
		for _, n := range names {
			if _, found := props.Get(n); !found {
				unknown = append(unknown, n)
			}
		}
		if len(unknown) > 0 {
			return pyval.ValueError("response_schema 'required' references unknown properties: " + pyval.ReprStrings(unknown))
		}
	}
	return nil
}

// pyStr is str(v).
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

// validateAgainstModel rejects unknown keys and values the request model refuses, with the
// message "Invalid <key>: <loc>: <msg>; ...".
func validateAgainstModel(key string, value *pyjson.OrderedMap, model *modelV, noun string) error {
	known := map[string]bool{}
	for _, f := range model.fields {
		known[f.name] = true
	}
	var unknown []string
	for _, k := range value.Keys() {
		if !known[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return pyval.ValueError(key + " has unknown fields: " + strings.Join(unknown, ", "))
	}
	_, errs := model.validate(value, nil)
	if len(errs) == 0 {
		return nil
	}
	problems := make([]string, len(errs))
	for i, e := range errs {
		loc := joinLoc(e.loc)
		if loc == "" {
			loc = noun
		}
		problems[i] = loc + ": " + e.msg
	}
	return pyval.ValueError("Invalid " + key + ": " + strings.Join(problems, "; "))
}
