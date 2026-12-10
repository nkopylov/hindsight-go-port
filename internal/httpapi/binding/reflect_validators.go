package binding

import (
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func init() {
	functions["hindsight_api.api.http.ReflectRequest.validate_reflect_fact_types"] = triggerFactTypes
	functions["hindsight_api.api.http.ReflectRequest.validate_reflect_response_schema"] = reflectResponseSchema
	functions["hindsight_api.api.http.ReflectRequest.validate_query_not_blank"] = reflectQueryNotBlank
	functions["hindsight_api.api.http.ReflectRequest.validate_tags_exclusive"] = recallTagsExclusive
}

func reflectQueryNotBlank(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*Model)
	if !ok {
		return in, nil
	}
	q, _ := m.Fields.Get("query")
	c, _ := m.Fields.Get("context")
	qs, _ := q.(string)
	cs, _ := c.(string)
	if pyfmt.Strip(qs) == "" && pyfmt.Strip(cs) == "" {
		return nil, valueError(in, "'query' must not be empty or whitespace-only.")
	}
	return in, nil
}

// reflectResponseSchema panics (the plain 500 of an uncaught TypeError) when the first property
// that is not rejected first has a list or object "type": the membership test cannot hash it.
func reflectResponseSchema(f *Function, in any) (any, []ErrorDetail) {
	if m, ok := in.(*pyjson.OrderedMap); ok && ResponseSchemaProblem(in) != "" {
		if t, ok := m.Get("type"); !ok || t == nil || t == "object" {
			propsV, _ := m.Get("properties")
			if props, ok := propsV.(*pyjson.OrderedMap); ok {
				for _, prop := range props.All() {
					pm, ok := prop.(*pyjson.OrderedMap)
					if !ok {
						break
					}
					pt, _ := pm.Get("type")
					switch pt.(type) {
					case []any, *pyjson.OrderedMap:
						panic("TypeError: unhashable type in response_schema property type")
					case nil:
						continue
					}
					if s, isStr := pt.(string); !isStr || !responseSchemaPropertyTypes[s] {
						break
					}
				}
			}
		}
	}
	return triggerResponseSchema(f, in)
}
