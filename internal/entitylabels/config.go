package entitylabels

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// Config is a parsed entity_labels value: the label groups in config order.
type Config struct {
	Attributes []Group
}

// Group is one label group (dimension).
type Group struct {
	Key         string
	Description string
	Type        string
	Optional    bool
	Tag         bool
	Values      []string
	Fields      []Field
}

// Field is a field of a map-type group, in config order; a "map" field may nest further fields.
type Field struct {
	Name        string
	Description string
	Type        string
	Values      []string
	Fields      []Field
}

// Parse reads a stored entity_labels value: nil when there is no non-empty group list. Legacy
// free_values/multi_value groups get their type; defaults fill what a group omits. The value was
// validated when it was written, so a malformed one is an error.
func Parse(raw any) (*Config, error) {
	var items []any
	switch x := raw.(type) {
	case []any:
		items = x
	case *pyjson.OrderedMap:
		attrs, ok := x.Get("attributes")
		if !ok {
			return nil, nil
		}
		if !pyval.Truthy(attrs) {
			return nil, nil
		}
		list, ok := attrs.([]any)
		if !ok {
			return nil, fmt.Errorf("entity_labels attributes %s is not a list", pyval.Repr(attrs))
		}
		items = list
	default:
		return nil, nil
	}
	if len(items) == 0 {
		return nil, nil
	}
	cfg := &Config{}
	for _, it := range items {
		g, err := parseGroup(it)
		if err != nil {
			return nil, err
		}
		cfg.Attributes = append(cfg.Attributes, g)
	}
	return cfg, nil
}

func parseGroup(v any) (Group, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return Group{}, fmt.Errorf("entity label group %s is not an object", pyval.Repr(v))
	}
	g := Group{Type: "value"}
	if t, ok := m.Get("type"); ok {
		s, ok := t.(string)
		if !ok {
			return Group{}, fmt.Errorf("entity label group type %s is not a string", pyval.Repr(t))
		}
		g.Type = s
	} else {
		fv, _ := m.Get("free_values")
		mv, _ := m.Get("multi_value")
		switch {
		case pyval.Truthy(fv):
			g.Type = "text"
		case pyval.Truthy(mv):
			g.Type = "multi-values"
		}
	}
	k, _ := m.Get("key")
	key, ok := k.(string)
	if !ok {
		return Group{}, fmt.Errorf("entity label group key %s is not a string", pyval.Repr(k))
	}
	g.Key = key
	var err error
	if g.Description, err = description(m); err != nil {
		return Group{}, err
	}
	g.Optional = true
	if o, ok := m.Get("optional"); ok {
		if g.Optional, err = laxBool(o); err != nil || o == nil {
			return Group{}, fmt.Errorf("entity label group optional %s is not a boolean", pyval.Repr(o))
		}
	}
	t, _ := m.Get("tag")
	if g.Tag, err = laxBool(t); err != nil {
		return Group{}, err
	}
	if g.Values, err = parseValues(m); err != nil {
		return Group{}, err
	}
	if g.Fields, err = parseFields(m); err != nil {
		return Group{}, err
	}
	return g, nil
}

func description(m *pyjson.OrderedMap) (string, error) {
	v, ok := m.Get("description")
	if !ok {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("entity label description %s is not a string", pyval.Repr(v))
	}
	return s, nil
}

func parseValues(m *pyjson.OrderedMap) ([]string, error) {
	raw, ok := m.Get("values")
	if !ok || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("entity label values %s is not a list", pyval.Repr(raw))
	}
	out := make([]string, 0, len(list))
	for _, it := range list {
		lv, ok := it.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("entity label value %s is not an object", pyval.Repr(it))
		}
		v, _ := lv.Get("value")
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("entity label value %s is not a string", pyval.Repr(v))
		}
		out = append(out, s)
	}
	return out, nil
}

func parseFields(m *pyjson.OrderedMap) ([]Field, error) {
	raw, ok := m.Get("fields")
	if !ok || raw == nil {
		return nil, nil
	}
	fm, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return nil, fmt.Errorf("entity label fields %s is not an object", pyval.Repr(raw))
	}
	var out []Field
	for name, v := range fm.All() {
		f, ok := v.(*pyjson.OrderedMap)
		if !ok {
			return nil, fmt.Errorf("entity label field %s is not an object", pyval.Repr(v))
		}
		fld := Field{Name: name, Type: "text"}
		if t, ok := f.Get("type"); ok {
			s, ok := t.(string)
			if !ok {
				return nil, fmt.Errorf("entity label field type %s is not a string", pyval.Repr(t))
			}
			fld.Type = s
		}
		var err error
		if fld.Description, err = description(f); err != nil {
			return nil, err
		}
		if fld.Values, err = parseValues(f); err != nil {
			return nil, err
		}
		if fld.Fields, err = parseFields(f); err != nil {
			return nil, err
		}
		out = append(out, fld)
	}
	return out, nil
}

// Lookup is the set of lowercased "key:value" strings of the closed-vocabulary groups.
func (c *Config) Lookup() map[string]bool {
	out := map[string]bool{}
	for _, g := range c.Attributes {
		if g.Type == "text" || g.Type == "multi-text" || g.Type == "map" {
			continue
		}
		for _, v := range g.Values {
			if g.Key != "" && v != "" {
				out[pyfmt.Lower(g.Key+":"+v)] = true
			}
		}
	}
	return out
}

// IsLabelEntity reports whether an entity text belongs to a configured label group.
func (c *Config) IsLabelEntity(text string, lookup map[string]bool) bool {
	lower := pyfmt.Lower(text)
	if lookup[lower] {
		return true
	}
	for _, g := range c.Attributes {
		if (g.Type == "text" || g.Type == "multi-text") && g.Key != "" && strings.HasPrefix(lower, pyfmt.Lower(g.Key)+":") {
			return true
		}
		if g.Type == "map" && g.Key != "" && len(g.Fields) > 0 && isMapLabelEntity(lower, pyfmt.Lower(g.Key)+":", g.Fields) {
			return true
		}
	}
	return false
}

func isMapLabelEntity(lower, prefix string, fields []Field) bool {
	for _, f := range fields {
		p := prefix + pyfmt.Lower(f.Name) + ":"
		if f.Type == "map" && len(f.Fields) > 0 {
			if isMapLabelEntity(lower, p, f.Fields) {
				return true
			}
		} else if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// TagCandidates is every tag the label groups with tag: true could add to a fact; a group with an open vocabulary
// is "key:*", which only a caller who may write "key:*" passes.
func TagCandidates(raw any) ([]string, error) {
	cfg, err := Parse(raw)
	if err != nil || cfg == nil {
		return nil, err
	}
	var out []string
	for _, g := range cfg.Attributes {
		switch {
		case !g.Tag || g.Key == "":
		case g.Type == "text" || g.Type == "multi-text" || g.Type == "map":
			out = append(out, g.Key+":*")
		default:
			for _, v := range g.Values {
				if v != "" {
					out = append(out, g.Key+":"+v)
				}
			}
		}
	}
	return out, nil
}
