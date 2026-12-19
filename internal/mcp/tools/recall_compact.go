package tools

import (
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var factDateKeys = []string{"occurred_start", "occurred_end", "mentioned_at"}

// bankZone is bank_timezone: the zone named by default_timezone, UTC when unset.
func bankZone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	return time.LoadLocation(name)
}

// MCPRecall is McpRecallResult.from_recall of a RecallResult dump: each distinct context goes once
// into a trailing "contexts" map and a fact names its own by "context_ref"; the fact dates are
// shown in tz. HTTP recall keeps the plain dump.
func MCPRecall(dump any, tz *time.Location) any {
	m, ok := dump.(*pyjson.OrderedMap)
	if !ok || m == nil {
		return dump
	}
	refs := map[string]string{}
	contexts := pyjson.NewOrderedMap()
	compact := func(v any) any {
		fact, ok := v.(*pyjson.OrderedMap)
		if !ok || fact == nil {
			return v
		}
		var ref any
		if c, _ := fact.Get("context"); c != nil {
			if s, ok := c.(string); ok && s != "" {
				r, seen := refs[s]
				if !seen {
					r = fmt.Sprintf("c%d", len(refs)+1)
					refs[s] = r
					contexts.Set(r, s)
				}
				ref = r
			}
		}
		out := pyjson.NewOrderedMap()
		for k, x := range fact.All() {
			if k == "context" {
				continue
			}
			for _, d := range factDateKeys {
				if k == d {
					x = inZone(x, tz)
				}
			}
			out.Set(k, x)
		}
		out.Set("context_ref", ref)
		return out
	}
	out := pyjson.NewOrderedMap()
	for k, v := range m.All() {
		switch k {
		case "results":
			if l, ok := v.([]any); ok {
				facts := make([]any, len(l))
				for i, f := range l {
					facts[i] = compact(f)
				}
				v = facts
			}
		case "source_facts":
			if sf, ok := v.(*pyjson.OrderedMap); ok && sf != nil {
				facts := pyjson.NewOrderedMap()
				for id, f := range sf.All() {
					facts.Set(id, compact(f))
				}
				v = facts
			}
		}
		out.Set(k, v)
	}
	out.Set("contexts", contexts)
	return out
}

// inZone is _in_zone: an ISO date shown in tz; a value that does not parse, or a placeholder,
// stays as it is.
func inZone(v any, tz *time.Location) any {
	s, ok := v.(string)
	if !ok || s == "" {
		return v
	}
	d, err := pyiso.FromISOFormat(s)
	if err != nil || pyiso.IsPlaceholderDate(d) {
		return v
	}
	t := d.Time()
	if !d.Aware {
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
	}
	return pyfmt.Isoformat(t.In(tz))
}
