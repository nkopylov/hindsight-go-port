package tags

import (
	"encoding/json"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// GroupKind says which member of the tag group union a Group is.
type GroupKind int

const (
	Leaf GroupKind = iota + 1
	And
	Or
	Not
)

// Resolution is how a leaf's tags are matched: literally or by trigram similarity.
type Resolution string

const (
	ResolveExact Resolution = "exact"
	ResolveFuzzy Resolution = "fuzzy"
)

// Group is one node of a tag group expression. A leaf uses Tags, Match and Resolve; and/or use
// Filters; not uses Filter.
type Group struct {
	Kind    GroupKind
	Tags    []string
	Match   Match
	Resolve Resolution
	Filters []Group
	Filter  *Group
}

// GroupError is a value that is not a tag group: the request validator answers it with 422.
type GroupError struct{ Msg string }

func (e *GroupError) Error() string { return e.Msg }

func invalid(msg string) error { return &GroupError{Msg: msg} }

// ParseGroups validates a decoded JSON list (internal/pyjson values) as list[TagGroup].
func ParseGroups(v any) ([]Group, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, invalid("tag groups must be a list")
	}
	out := make([]Group, 0, len(items))
	for _, it := range items {
		g, err := ParseGroup(it)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// ParseGroup validates a decoded JSON value as one TagGroup: the first of leaf, and, or, not
// that accepts it wins. Unknown keys are ignored.
func ParseGroup(v any) (Group, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return Group{}, invalid("tag group must be an object")
	}
	if g, ok := parseLeaf(m); ok {
		return g, nil
	}
	for _, k := range []struct {
		kind        GroupKind
		alias, name string
	}{{And, "and", "filters"}, {Or, "or", "filters"}, {Not, "not", "filter"}} {
		raw, ok := field(m, k.alias, k.name)
		if !ok {
			continue
		}
		if k.kind == Not {
			child, err := ParseGroup(raw)
			if err == nil {
				return Group{Kind: Not, Filter: &child}, nil
			}
			continue
		}
		if children, err := ParseGroups(raw); err == nil {
			return Group{Kind: k.kind, Filters: children}, nil
		}
	}
	return Group{}, invalid("value is not a valid tag group")
}

func field(m *pyjson.OrderedMap, alias, name string) (any, bool) {
	if v, ok := m.Get(alias); ok {
		return v, true
	}
	return m.Get(name)
}

func parseLeaf(m *pyjson.OrderedMap) (Group, bool) {
	raw, ok := m.Get("tags")
	if !ok {
		return Group{}, false
	}
	list, ok := raw.([]any)
	if !ok {
		return Group{}, false
	}
	g := Group{Kind: Leaf, Tags: make([]string, 0, len(list)), Match: AnyStrict, Resolve: ResolveExact}
	for _, t := range list {
		s, ok := t.(string)
		if !ok {
			return Group{}, false
		}
		g.Tags = append(g.Tags, s)
	}
	if v, ok := m.Get("match"); ok {
		s, _ := v.(string)
		if !isMatch(s) {
			return Group{}, false
		}
		g.Match = Match(s)
	}
	if v, ok := m.Get("resolve"); ok {
		s, _ := v.(string)
		if s != string(ResolveExact) && s != string(ResolveFuzzy) {
			return Group{}, false
		}
		g.Resolve = Resolution(s)
	}
	return g, true
}

func isMatch(s string) bool {
	for _, m := range Matches {
		if string(m) == s {
			return true
		}
	}
	return false
}

// MarshalJSON is the group's model_dump(by_alias=True) shape.
func (g Group) MarshalJSON() ([]byte, error) {
	switch g.Kind {
	case Leaf:
		return json.Marshal(struct {
			Tags    []string   `json:"tags"`
			Match   Match      `json:"match"`
			Resolve Resolution `json:"resolve"`
		}{g.Tags, g.Match, g.Resolve})
	case And:
		return json.Marshal(struct {
			F []Group `json:"and"`
		}{g.Filters})
	case Or:
		return json.Marshal(struct {
			F []Group `json:"or"`
		}{g.Filters})
	case Not:
		return json.Marshal(struct {
			F *Group `json:"not"`
		}{g.Filter})
	}
	return []byte("null"), nil
}
