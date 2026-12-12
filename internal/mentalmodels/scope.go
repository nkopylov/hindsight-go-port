// Package mentalmodels stores a bank's mental models: their CRUD, history, staleness and the
// tag scope their refresh reads.
package mentalmodels

import (
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// ValidationError is a stored trigger field that is not a valid tag group or tags match.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// TriggerTypeError is a trigger that decodes to JSON but not to an object.
type TriggerTypeError struct{ Type string }

func (e *TriggerTypeError) Error() string {
	return fmt.Sprintf("'%s' object has no attribute 'get'", e.Type)
}

// RefreshTagFiltering is the tag filter a refresh reads under. TagGroups nil means none; Tags nil
// means no flat tags.
type RefreshTagFiltering struct {
	Tags      []string
	TagsMatch string
	TagGroups []tags.Group
}

// GroupDump is a tag group as a JSON object keyed by the wire (alias) field names.
func GroupDump(g tags.Group) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	switch g.Kind {
	case tags.Leaf:
		list := make([]any, len(g.Tags))
		for i, t := range g.Tags {
			list[i] = t
		}
		m.Set("tags", list)
		m.Set("match", string(g.Match))
		m.Set("resolve", string(g.Resolve))
	case tags.And, tags.Or:
		list := make([]any, len(g.Filters))
		for i, c := range g.Filters {
			list[i] = GroupDump(c)
		}
		key := "and"
		if g.Kind == tags.Or {
			key = "or"
		}
		m.Set(key, list)
	case tags.Not:
		m.Set("not", GroupDump(*g.Filter))
	}
	return m
}

func groupEqual(a, b tags.Group) bool {
	if a.Kind != b.Kind || a.Match != b.Match || a.Resolve != b.Resolve || len(a.Tags) != len(b.Tags) || len(a.Filters) != len(b.Filters) {
		return false
	}
	for i := range a.Tags {
		if a.Tags[i] != b.Tags[i] {
			return false
		}
	}
	for i := range a.Filters {
		if !groupEqual(a.Filters[i], b.Filters[i]) {
			return false
		}
	}
	if (a.Filter == nil) != (b.Filter == nil) {
		return false
	}
	return a.Filter == nil || groupEqual(*a.Filter, *b.Filter)
}

func validateGroups(v any) ([]tags.Group, error) {
	items, ok := v.([]any)
	if !ok {
		if v == nil {
			return nil, &ValidationError{Msg: "'NoneType' object is not iterable"}
		}
		if m, ok := v.(*pyjson.OrderedMap); ok {
			items = make([]any, 0, m.Len())
			for _, k := range m.Keys() {
				items = append(items, k)
			}
		} else {
			return nil, &ValidationError{Msg: "tag groups must be a list"}
		}
	}
	out := make([]tags.Group, 0, len(items))
	for _, it := range items {
		g, err := tags.ParseGroup(it)
		if err != nil {
			return nil, &ValidationError{Msg: err.Error()}
		}
		out = append(out, g)
	}
	return out, nil
}

// truthy reports whether a decoded JSON value is non-empty: false for null, false, 0, "", [] and {}.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *pyjson.OrderedMap:
		return x.Len() > 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	}
	return true
}

func get(m *pyjson.OrderedMap, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

func isMatch(s string) bool {
	for _, m := range tags.Matches {
		if string(m) == s {
			return true
		}
	}
	return false
}

// ResolveRefreshTagFiltering is the tag filter a refresh of a model with these tags and this
// stored trigger reads under: trigger tag_groups replace the flat tags, a tagged model defaults to
// all_strict, and the creator's scope_tag_groups are AND-ed on.
func ResolveRefreshTagFiltering(modelTags []string, trigger *pyjson.OrderedMap) (RefreshTagFiltering, error) {
	var resolved RefreshTagFiltering
	if raw := get(trigger, "tag_groups"); raw != nil {
		groups, err := validateGroups(raw)
		if err != nil {
			return resolved, err
		}
		resolved = RefreshTagFiltering{TagsMatch: string(tags.Any), TagGroups: groups}
	} else {
		match := string(tags.Any)
		if tm := get(trigger, "tags_match"); truthy(tm) {
			s, ok := tm.(string)
			if !ok {
				return resolved, &ValidationError{Msg: "tags_match must be a string"}
			}
			match = s
		} else if len(modelTags) > 0 {
			match = string(tags.AllStrict)
		}
		resolved = RefreshTagFiltering{Tags: modelTags, TagsMatch: match}
	}

	scope := get(trigger, "scope_tag_groups")
	if !truthy(scope) {
		return resolved, nil
	}
	groups := append([]tags.Group{}, resolved.TagGroups...)
	if resolved.TagGroups == nil && (len(resolved.Tags) > 0 || resolved.TagsMatch == string(tags.Exact)) {
		if !isMatch(resolved.TagsMatch) {
			return resolved, &ValidationError{Msg: "invalid tags match " + resolved.TagsMatch}
		}
		leaf := tags.Group{Kind: tags.Leaf, Tags: append([]string{}, resolved.Tags...), Match: tags.Match(resolved.TagsMatch), Resolve: tags.ResolveExact}
		groups = append(groups, leaf)
	}
	extra, err := validateGroups(scope)
	if err != nil {
		return resolved, err
	}
	groups = append(groups, extra...)
	return RefreshTagFiltering{TagsMatch: string(tags.Any), TagGroups: groups}, nil
}

// ScopeTrigger is trigger with the caller's forced tag scope recorded under scope_tag_groups,
// after the groups already there and without repeating any. With no scope it is trigger itself.
func ScopeTrigger(trigger *pyjson.OrderedMap, tagScope []tags.Group) (*pyjson.OrderedMap, error) {
	if len(tagScope) == 0 {
		return trigger, nil
	}
	scoped := pyjson.NewOrderedMap()
	if trigger != nil {
		for k, v := range trigger.All() {
			scoped.Set(k, v)
		}
	}
	var groups []tags.Group
	if raw := get(scoped, "scope_tag_groups"); truthy(raw) {
		var err error
		if groups, err = validateGroups(raw); err != nil {
			return nil, err
		}
	}
	for _, g := range tagScope {
		seen := false
		for _, h := range groups {
			if groupEqual(g, h) {
				seen = true
				break
			}
		}
		if !seen {
			groups = append(groups, g)
		}
	}
	dumps := make([]any, len(groups))
	for i, g := range groups {
		dumps[i] = GroupDump(g)
	}
	scoped.Set("scope_tag_groups", dumps)
	return scoped, nil
}

// StaleScope is one "has this scope been written since?" question: the memories a model's refresh
// reads, with untagged-row visibility dropped, and the watermark to compare against.
type StaleScope struct {
	Key       string
	Since     time.Time
	FactTypes []string
	Tags      []string
	TagsMatch string
	TagGroups []tags.Group
}

var strictMatch = map[string]string{string(tags.Any): string(tags.AnyStrict), string(tags.All): string(tags.AllStrict)}

func strictTagsMatch(m string) string {
	if s, ok := strictMatch[m]; ok {
		return s
	}
	return m
}

func strictTagGroup(g tags.Group) tags.Group {
	switch g.Kind {
	case tags.Leaf:
		g.Match = tags.Match(strictTagsMatch(string(g.Match)))
	case tags.Not:
		f := strictTagGroup(*g.Filter)
		g.Filter = &f
	default:
		fs := make([]tags.Group, len(g.Filters))
		for i, c := range g.Filters {
			fs[i] = strictTagGroup(c)
		}
		g.Filters = fs
	}
	return g
}

// DecodeTrigger is a stored trigger as an object: text is parsed (a parse error reads as none),
// null and every falsy value read as none.
func DecodeTrigger(trigger any) (*pyjson.OrderedMap, error) {
	if s, ok := trigger.(string); ok {
		v, err := pyjson.LoadsString(s)
		if err != nil {
			return nil, nil
		}
		trigger = v
	}
	if !truthy(trigger) {
		return nil, nil
	}
	m, ok := trigger.(*pyjson.OrderedMap)
	if !ok {
		return nil, &TriggerTypeError{Type: pyTypeName(trigger)}
	}
	return m, nil
}

func pyTypeName(v any) string {
	switch v.(type) {
	case []any:
		return "list"
	case string:
		return "str"
	case bool:
		return "bool"
	case int64:
		return "int"
	case float64:
		return "float"
	}
	return "object"
}

// MentalModelStaleScope is the scope a model's staleness is tested against, or nil when it has no
// watermark (never refreshed): such a model is stale without a query. A naive watermark is UTC.
func MentalModelStaleScope(key string, modelTags []string, trigger any, lastMemorySeenAt, lastRefreshedAt *time.Time) (*StaleScope, error) {
	since := lastMemorySeenAt
	if since == nil {
		since = lastRefreshedAt
	}
	if since == nil {
		return nil, nil
	}
	at := *since
	if at.Location() == pyfmt.Naive {
		at = time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), at.Second(), at.Nanosecond(), time.UTC)
	}
	mmTags := []string{}
	if len(modelTags) > 0 {
		mmTags = append(mmTags, modelTags...)
	}
	trig, err := DecodeTrigger(trigger)
	if err != nil {
		return nil, err
	}
	tf, err := ResolveRefreshTagFiltering(mmTags, trig)
	if err != nil {
		return nil, err
	}
	scope := &StaleScope{Key: key, Since: at, FactTypes: []string{}, Tags: tf.Tags, TagsMatch: tf.TagsMatch}
	if ft := get(trig, "fact_types"); truthy(ft) {
		list, ok := ft.([]any)
		if !ok {
			return nil, &ValidationError{Msg: "fact_types must be a list"}
		}
		for _, x := range list {
			s, ok := x.(string)
			if !ok {
				return nil, &ValidationError{Msg: "fact_types must hold strings"}
			}
			scope.FactTypes = append(scope.FactTypes, s)
		}
	}
	if len(tf.Tags) > 0 {
		scope.TagsMatch = strictTagsMatch(tf.TagsMatch)
	}
	if len(tf.TagGroups) > 0 {
		scope.TagGroups = make([]tags.Group, len(tf.TagGroups))
		for i, g := range tf.TagGroups {
			scope.TagGroups[i] = strictTagGroup(g)
		}
	}
	return scope, nil
}

// PageRow is one node of the page tree as the tree query reads it.
type PageRow struct {
	ID       string
	Kind     string
	ParentID *string
	MMTags   []string
}

// PageRowsInTagScope keeps the pages whose model tags satisfy the scope, every folder that holds
// no page or a visible one, and the ancestors of whatever is kept; rows keep their order.
func PageRowsInTagScope(rows []PageRow, scope []tags.Group) []PageRow {
	byID := make(map[string]int, len(rows))
	for i, r := range rows {
		byID[r.ID] = i
	}
	parent := func(id string) (string, bool) {
		i, ok := byID[id]
		if !ok || rows[i].ParentID == nil {
			return "", false
		}
		return *rows[i].ParentID, true
	}
	holdsPages, holdsVisible := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		if r.Kind != "page" {
			continue
		}
		visible := tags.SatisfyGroups(r.MMTags, scope)
		seen := map[string]bool{}
		id, ok := r.ID, true
		for ok {
			if _, in := byID[id]; !in || seen[id] {
				break
			}
			seen[id] = true
			holdsPages[id] = true
			if visible {
				holdsVisible[id] = true
			}
			id, ok = parent(id)
		}
	}
	keep := map[string]bool{}
	var order []string
	for _, r := range rows {
		if (holdsVisible[r.ID] || !holdsPages[r.ID]) && !keep[r.ID] {
			keep[r.ID] = true
			order = append(order, r.ID)
		}
	}
	for _, id := range order {
		anc, ok := parent(id)
		for ok {
			if _, in := byID[anc]; !in || keep[anc] {
				break
			}
			keep[anc] = true
			anc, ok = parent(anc)
		}
	}
	var out []PageRow
	for _, r := range rows {
		if keep[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// PageDefaultTrigger is the trigger a page is created with, before the client's own fields.
func PageDefaultTrigger() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("mode", "delta")
	m.Set("fact_types", []any{"observation"})
	m.Set("exclude_mental_models", true)
	m.Set("refresh_after_consolidation", true)
	return m
}

// TriggerConflictError is a trigger patch that sets both refresh triggers.
type TriggerConflictError struct{}

func (TriggerConflictError) Error() string {
	return "refresh_after_consolidation and refresh_cron are mutually exclusive: " +
		"a mental model refreshes either after consolidation or on a cron schedule, not both."
}

// MergeTrigger layers the supplied fields over base (PageDefaultTrigger when nil). Setting one
// refresh trigger drops the other unless the patch states it too; stating both is refused.
func MergeTrigger(supplied, base *pyjson.OrderedMap) (*pyjson.OrderedMap, error) {
	if truthy(get(supplied, "refresh_after_consolidation")) && truthy(get(supplied, "refresh_cron")) {
		return nil, TriggerConflictError{}
	}
	if base == nil {
		base = PageDefaultTrigger()
	}
	merged := pyjson.NewOrderedMap()
	for k, v := range base.All() {
		merged.Set(k, v)
	}
	if supplied != nil {
		for k, v := range supplied.All() {
			merged.Set(k, v)
		}
	}
	hasRAC, hasCron := false, false
	if supplied != nil {
		_, hasRAC = supplied.Get("refresh_after_consolidation")
		_, hasCron = supplied.Get("refresh_cron")
	}
	if truthy(get(supplied, "refresh_cron")) && !hasRAC {
		merged = without(merged, "refresh_after_consolidation")
	}
	if truthy(get(supplied, "refresh_after_consolidation")) && !hasCron {
		merged = without(merged, "refresh_cron")
	}
	return merged, nil
}

func without(m *pyjson.OrderedMap, key string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		if k != key {
			out.Set(k, v)
		}
	}
	return out
}
