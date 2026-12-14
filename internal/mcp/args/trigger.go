package args

import (
	"reflect"

	"github.com/nkopylov/hindsight-go-port/internal/maintenance"
	"github.com/nkopylov/hindsight-go-port/internal/mcp/catalog"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// checkTrigger runs the trigger model's validators on a value whose fields passed: both cron
// fields stripped (blank = no schedule) and checked, tag groups validated and replaced by their
// canonical dump, fact_types non-empty, and refresh_after_consolidation exclusive of refresh_cron.
func checkTrigger(v reflect.Value) string {
	t, ok := v.Interface().(*catalog.TriggerInput)
	if !ok {
		return ""
	}
	for _, c := range []struct {
		name string
		p    **string
	}{{"refresh_cron", &t.RefreshCron}, {"full_refresh_cron", &t.FullRefreshCron}} {
		if *c.p == nil {
			continue
		}
		s := pyfmt.Strip(**c.p)
		if s == "" {
			*c.p = nil
			continue
		}
		if !maintenance.IsValid(s) {
			r, _ := pyfmt.Repr(s)
			return "Value error, " + c.name + " is not a valid cron expression: " + r
		}
		*c.p = &s
	}
	if t.TagGroups != nil {
		out := make([]*pyjson.OrderedMap, 0, len(t.TagGroups))
		for _, g := range t.TagGroups {
			d, err := dumpGroup(g)
			if err != nil {
				return "Value error, " + err.Error()
			}
			out = append(out, d)
		}
		t.TagGroups = out
	}
	if t.FactTypes != nil && len(t.FactTypes) == 0 {
		return "Value error, fact_types must not be empty; use null to include all fact types"
	}
	if t.RefreshAfterConsolidation != nil && *t.RefreshAfterConsolidation && t.RefreshCron != nil && *t.RefreshCron != "" {
		return "Value error, refresh_after_consolidation and refresh_cron are mutually exclusive: " +
			"a mental model refreshes either after consolidation or on a cron schedule, not both."
	}
	return ""
}

// dumpGroup validates one tag group and returns dump_python(by_alias=True, exclude_unset=True):
// a leaf keeps tags and the match/resolve keys the caller sent, in field order.
func dumpGroup(v any) (*pyjson.OrderedMap, error) {
	g, err := tags.ParseGroup(v)
	if err != nil {
		return nil, err
	}
	m := v.(*pyjson.OrderedMap)
	out := pyjson.NewOrderedMap()
	switch g.Kind {
	case tags.Leaf:
		list := make([]any, len(g.Tags))
		for i, s := range g.Tags {
			list[i] = s
		}
		out.Set("tags", list)
		if _, ok := m.Get("match"); ok {
			out.Set("match", string(g.Match))
		}
		if _, ok := m.Get("resolve"); ok {
			out.Set("resolve", string(g.Resolve))
		}
	case tags.And, tags.Or:
		alias := "and"
		if g.Kind == tags.Or {
			alias = "or"
		}
		raw, ok := m.Get(alias)
		if !ok {
			raw, _ = m.Get("filters")
		}
		var children []any
		for _, c := range raw.([]any) {
			d, err := dumpGroup(c)
			if err != nil {
				return nil, err
			}
			children = append(children, d)
		}
		if children == nil {
			children = []any{}
		}
		out.Set(alias, children)
	case tags.Not:
		raw, ok := m.Get("not")
		if !ok {
			raw, _ = m.Get("filter")
		}
		d, err := dumpGroup(raw)
		if err != nil {
			return nil, err
		}
		out.Set("not", d)
	}
	return out, nil
}
