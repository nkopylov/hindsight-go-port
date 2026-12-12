package binding

import (
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// modelSchemaRef is the model under s and the ref of the outermost node on the way that has one.
func modelSchemaRef(s *Schema) (*Schema, string) {
	ref := ""
	for s != nil {
		if ref == "" {
			ref = s.Ref
		}
		switch s.Type {
		case "model":
			return s, ref
		case "function-after":
			s = s.Schema
		case "nullable", "default", "definitions":
			s = s.Schema
		case "definition-ref":
			s = definition(s.SchemaRef)
		default:
			return nil, ""
		}
	}
	return nil, ""
}

// defaultModel is the default of a model-typed field: the model built from its own field
// defaults, when factory names the model class or repr shows exactly those values; nil otherwise.
func defaultModel(s *Schema, factory, repr string) *Model {
	ms, ref := modelSchemaRef(s)
	if ms == nil || (factory != "" && ref != factory) {
		return nil
	}
	v, errs := (&validator{}).model(ms, pyjson.NewOrderedMap())
	if len(errs) > 0 {
		return nil
	}
	m := v.(*Model)
	if repr != "" && !reprShows(repr, m) {
		return nil
	}
	return m
}

// reprShows reports whether repr, a pydantic model repr "Cls(a=1, b=None)", lists exactly m's
// class and field values (simple literals only).
func reprShows(repr string, m *Model) bool {
	args, ok := strings.CutPrefix(repr, m.Class+"(")
	if !ok || !strings.HasSuffix(args, ")") {
		return false
	}
	args = strings.TrimSuffix(args, ")")
	var parts []string
	if args != "" {
		parts = strings.Split(args, ", ")
	}
	if len(parts) != m.Fields.Len() {
		return false
	}
	dumped := m.Dump()
	for _, p := range parts {
		k, lit, ok := strings.Cut(p, "=")
		if !ok {
			return false
		}
		want, ok := dumped.Get(k)
		if !ok {
			return false
		}
		switch lit {
		case "None":
			lit = "null"
		case "True":
			lit = "true"
		case "False":
			lit = "false"
		}
		got, err := pyjson.LoadsString(lit)
		if err != nil || pyRepr(got) != pyRepr(want) {
			return false
		}
	}
	return true
}
