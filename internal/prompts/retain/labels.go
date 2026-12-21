package retain

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// EntityLabels is a parsed entity_labels value: the label groups in config order.
type EntityLabels struct {
	Attributes []LabelGroup
}

// LabelGroup is one label group (dimension).
type LabelGroup struct {
	Key         string
	Description string
	Type        string
	Optional    bool
	Tag         bool
	Values      []LabelValue
	Fields      []MapField
}

// LabelValue is one allowed value of a group or map field.
type LabelValue struct {
	Value       string
	Description string
}

// MapField is a named field of a map group, in config order; a "map" field nests further fields.
type MapField struct {
	Name        string
	Type        string
	Description string
	Values      []LabelValue
	Fields      []MapField
}

var groupTypes = []string{"value", "multi-values", "text", "multi-text", "map"}

func validationError(format string, args ...any) error {
	return &pyval.Exception{Class: "ValidationError", Msg: fmt.Sprintf(format, args...)}
}

// ParseEntityLabels reads a raw entity_labels value (nil, a list of groups or {"attributes": [...]}):
// nil when it holds no group. Groups without "type" get it from the legacy free_values/multi_value
// keys. A malformed group is a ValidationError.
func ParseEntityLabels(raw any) (*EntityLabels, error) {
	var items []any
	switch x := raw.(type) {
	case []any:
		items = x
	case *pyjson.OrderedMap:
		attrs, ok := x.Get("attributes")
		if !ok || !pyval.Truthy(attrs) {
			return nil, nil
		}
		it, err := pyval.Iter(attrs)
		if err != nil {
			return nil, err
		}
		items = it
	default:
		return nil, nil
	}
	if len(items) == 0 {
		return nil, nil
	}
	cfg := &EntityLabels{}
	for _, it := range items {
		g, err := parseGroup(migrateGroup(it))
		if err != nil {
			return nil, err
		}
		cfg.Attributes = append(cfg.Attributes, g)
	}
	return cfg, nil
}

func migrateGroup(v any) any {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return v
	}
	if _, ok := m.Get("type"); ok {
		return v
	}
	out := pyjson.NewOrderedMap()
	for k, x := range m.All() {
		if k != "free_values" && k != "multi_value" {
			out.Set(k, x)
		}
	}
	fv, _ := m.Get("free_values")
	mv, _ := m.Get("multi_value")
	switch {
	case pyval.Truthy(fv):
		out.Set("type", "text")
	case pyval.Truthy(mv):
		out.Set("type", "multi-values")
	default:
		out.Set("type", "value")
	}
	return out
}

func parseGroup(v any) (LabelGroup, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return LabelGroup{}, validationError("LabelGroup: input should be a valid dictionary, got %s", pyval.TypeName(v))
	}
	g := LabelGroup{Type: "value", Optional: true}
	var err error
	k, ok := m.Get("key")
	if !ok {
		return g, validationError("LabelGroup.key: field required")
	}
	if g.Key, err = str(k, "LabelGroup.key"); err != nil {
		return g, err
	}
	if g.Description, err = optStr(m, "description", "LabelGroup"); err != nil {
		return g, err
	}
	if g.Type, err = literal(m, "type", "value", "LabelGroup"); err != nil {
		return g, err
	}
	if g.Optional, err = optBool(m, "optional", true, "LabelGroup"); err != nil {
		return g, err
	}
	if g.Tag, err = optBool(m, "tag", false, "LabelGroup"); err != nil {
		return g, err
	}
	if g.Values, err = values(m, "LabelGroup"); err != nil {
		return g, err
	}
	g.Fields, err = fields(m, "LabelGroup")
	return g, err
}

func parseMapField(name string, v any) (MapField, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return MapField{}, validationError("MapField: input should be a valid dictionary, got %s", pyval.TypeName(v))
	}
	f := MapField{Name: name, Type: "text"}
	var err error
	if f.Type, err = literal(m, "type", "text", "MapField"); err != nil {
		return f, err
	}
	if f.Description, err = optStr(m, "description", "MapField"); err != nil {
		return f, err
	}
	if f.Values, err = values(m, "MapField"); err != nil {
		return f, err
	}
	f.Fields, err = fields(m, "MapField")
	return f, err
}

func str(v any, loc string) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", validationError("%s: input should be a valid string, got %s", loc, pyval.TypeName(v))
	}
	return s, nil
}

func optStr(m *pyjson.OrderedMap, key, model string) (string, error) {
	v, ok := m.Get(key)
	if !ok {
		return "", nil
	}
	return str(v, model+"."+key)
}

func literal(m *pyjson.OrderedMap, key, def, model string) (string, error) {
	v, ok := m.Get(key)
	if !ok {
		return def, nil
	}
	s, ok := v.(string)
	if ok {
		for _, t := range groupTypes {
			if s == t {
				return s, nil
			}
		}
	}
	return "", validationError("%s.%s: input should be one of %s, got %s", model, key, strings.Join(groupTypes, ", "), pyval.Repr(v))
}

// optBool is pydantic's lax bool: bools, the ints 0/1, floats 0.0/1.0 and the usual strings.
func optBool(m *pyjson.OrderedMap, key string, def bool, model string) (bool, error) {
	v, ok := m.Get(key)
	if !ok {
		return def, nil
	}
	switch x := v.(type) {
	case bool:
		return x, nil
	case int64:
		if x == 0 || x == 1 {
			return x == 1, nil
		}
	case float64:
		if x == 0 || x == 1 {
			return x == 1, nil
		}
	case string:
		switch strings.ToLower(x) {
		case "0", "off", "f", "false", "n", "no":
			return false, nil
		case "1", "on", "t", "true", "y", "yes":
			return true, nil
		}
	}
	return false, validationError("%s.%s: input should be a valid boolean, got %s", model, key, pyval.Repr(v))
}

func values(m *pyjson.OrderedMap, model string) ([]LabelValue, error) {
	v, ok := m.Get("values")
	if !ok {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, validationError("%s.values: input should be a valid list, got %s", model, pyval.TypeName(v))
	}
	out := make([]LabelValue, 0, len(list))
	for _, it := range list {
		vm, ok := it.(*pyjson.OrderedMap)
		if !ok {
			return nil, validationError("LabelValue: input should be a valid dictionary, got %s", pyval.TypeName(it))
		}
		raw, ok := vm.Get("value")
		if !ok {
			return nil, validationError("LabelValue.value: field required")
		}
		val, err := str(raw, "LabelValue.value")
		if err != nil {
			return nil, err
		}
		desc, err := optStr(vm, "description", "LabelValue")
		if err != nil {
			return nil, err
		}
		out = append(out, LabelValue{Value: val, Description: desc})
	}
	return out, nil
}

func fields(m *pyjson.OrderedMap, model string) ([]MapField, error) {
	v, ok := m.Get("fields")
	if !ok {
		return nil, nil
	}
	fm, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, validationError("%s.fields: input should be a valid dictionary, got %s", model, pyval.TypeName(v))
	}
	var out []MapField
	for name, x := range fm.All() {
		f, err := parseMapField(name, x)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func joinValues(vals []LabelValue) string {
	var parts []string
	for _, v := range vals {
		if v.Value != "" {
			parts = append(parts, v.Value)
		}
	}
	return strings.Join(parts, ", ")
}

func appendMapFields(fs []MapField, lines []string, indent int) []string {
	pad := strings.Repeat(" ", indent)
	for _, f := range fs {
		desc := ""
		if f.Description != "" {
			desc = ": " + f.Description
		}
		switch {
		case f.Type == "map" && len(f.Fields) > 0:
			lines = append(lines, pad+"• "+f.Name+" (object)"+desc)
			lines = appendMapFields(f.Fields, lines, indent+4)
		case f.Type == "multi-text":
			lines = append(lines, pad+"• "+f.Name+" (list of free text, [] if none)"+desc)
		case f.Type == "multi-values":
			hint := "multi-values"
			if vals := joinValues(f.Values); vals != "" {
				hint = "multi-values: " + vals
			}
			lines = append(lines, pad+"• "+f.Name+" ("+hint+")"+desc)
		case f.Type == "value" && len(f.Values) > 0:
			lines = append(lines, pad+"• "+f.Name+" (one of: "+joinValues(f.Values)+")"+desc)
		default:
			lines = append(lines, pad+"• "+f.Name+" (text)"+desc)
		}
	}
	return lines
}

// FreeFormEntitiesInstruction is the labels-section line entities_allow_free_form selects.
func FreeFormEntitiesInstruction(freeForm bool) string {
	if freeForm {
		return "Classify each fact using the structured 'labels' field below. " +
			"Continue extracting regular named entities in the 'entities' field."
	}
	return "Classify each fact using the structured 'labels' field below. " +
		"Do NOT add regular named entities — labels-only mode."
}

const rule = "══════════════════════════════════════════════════════════════════════════"

func labelsSection(cfg *EntityLabels, freeForm bool) string {
	if cfg == nil || len(cfg.Attributes) == 0 {
		return ""
	}
	lines := []string{
		"\n\n" + rule,
		"ENTITY LABELS - CLASSIFICATION ATTRIBUTES",
		rule,
		"",
		FreeFormEntitiesInstruction(freeForm),
		"",
		"For each fact, fill the 'labels' object. Each field is a label group:",
		"",
	}
	hasClassification, hasMap, hasText := false, false, false
	for _, a := range cfg.Attributes {
		if a.Type == "map" {
			hasMap = true
			continue
		}
		hasClassification = true
		switch a.Type {
		case "text":
			hasText = true
			lines = append(lines, "- "+a.Key+" (free text or null): "+a.Description)
		case "multi-text":
			hasText = true
			lines = append(lines, "- "+a.Key+" (list of free text, empty list if none): "+a.Description)
		default:
			mode := "single value or null"
			if a.Type == "multi-values" {
				mode = "multi-value (list)"
			}
			lines = append(lines, "- "+a.Key+" ("+mode+"): "+a.Description)
			for _, v := range a.Values {
				desc := ""
				if v.Description != "" {
					desc = " — " + v.Description
				}
				lines = append(lines, `    • "`+v.Value+`"`+desc)
			}
		}
		lines = append(lines, "")
	}
	if hasClassification {
		alsoIn, exampleEnd := "in the fact text", "."
		if freeForm {
			alsoIn, exampleEnd = "in the fact text or in 'entities'", `, while entities can still list "PostgreSQL".`
		}
		lines = append(lines, "Fill a label whenever the content gives a value for it, even when the same words are also "+
			alsoIn+". Leave it null/empty only when the content gives none.")
		if hasText {
			lines = append(lines, `Example: for a group that collects names, the text "we run PostgreSQL, which everyone calls `+
				`Postgres or PG" gives ["PostgreSQL", "Postgres", "PG"] for that group`+exampleEnd)
		}
		lines = append(lines, "")
	}
	if hasMap {
		lines = append(lines, "", rule, "STRUCTURED ENTITY TYPES", rule, "",
			"For each fact, extract structured entities into the corresponding list field in 'labels'.",
			"Each structured entity type has defined fields. Return a list of objects, one per entity found.",
			"")
		for _, a := range cfg.Attributes {
			if a.Type != "map" || len(a.Fields) == 0 {
				continue
			}
			desc := ""
			if a.Description != "" {
				desc = ": " + a.Description
			}
			lines = append(lines, "- "+a.Key+desc)
			lines = appendMapFields(a.Fields, lines, 4)
			lines = append(lines, "")
		}
		lines = append(lines, "Only extract structured entities when clearly present in the text. Leave the list empty if none found.")
	}
	return strings.Join(lines, "\n")
}

// protectedFieldNames are the BaseModel members a field name may not shadow.
var protectedFieldNames = map[string]bool{
	"model_dump": true, "model_dump_json": true, "model_validate": true, "model_validate_json": true,
	"model_validate_strings": true,
}

// modelError is the exception building one response model with these field names raises. A
// name containing NUL cannot name a class.
func modelError(fieldNames []string, nameHasNUL bool) error {
	for _, n := range fieldNames {
		if n == "model_config" {
			return &pyval.Exception{Class: "TypeError", Msg: "'model_config' cannot be used as a name"}
		}
	}
	for _, n := range fieldNames {
		if strings.HasPrefix(n, "_") {
			return &pyval.Exception{Class: "PydanticUserError", Msg: "names must not start with an underscore: " + pyval.Repr(n)}
		}
	}
	if nameHasNUL {
		return pyval.ValueError("type name must not contain null characters")
	}
	for _, n := range fieldNames {
		if protectedFieldNames[n] {
			return pyval.ValueError(pyval.Repr(n) + " cannot be used as a name")
		}
	}
	return nil
}

// labelsModel reports whether the labels config yields a "labels" object with at least one field,
// failing where building its models fails: models are built nested maps first, in config order.
func labelsModel(cfg *EntityLabels) (bool, error) {
	var names []string
	for _, g := range cfg.Attributes {
		if g.Key == "" {
			continue
		}
		switch g.Type {
		case "map":
			ok, err := mapModel(g.Fields, strings.Contains(g.Key, "\x00"))
			if err != nil {
				return false, err
			}
			if ok {
				names = append(names, g.Key)
			}
		case "text", "multi-text":
			names = append(names, g.Key)
		default:
			if joinValues(g.Values) != "" {
				names = append(names, g.Key)
			}
		}
	}
	if len(names) == 0 {
		return false, nil
	}
	return true, modelError(names, false)
}

// CheckEntityLabels reports why extraction could not run with a raw entity_labels value.
func CheckEntityLabels(raw any) error {
	cfg, err := ParseEntityLabels(raw)
	if err != nil || cfg == nil {
		return err
	}
	_, err = labelsModel(cfg)
	return err
}

func mapModel(fs []MapField, nameHasNUL bool) (bool, error) {
	var names []string
	for _, f := range fs {
		if f.Type != "map" {
			names = append(names, f.Name)
			continue
		}
		ok, err := mapModel(f.Fields, nameHasNUL || strings.Contains(f.Name, "\x00"))
		if err != nil {
			return false, err
		}
		if ok {
			names = append(names, f.Name)
		}
	}
	if len(names) == 0 {
		return false, nil
	}
	return true, modelError(names, nameHasNUL)
}
