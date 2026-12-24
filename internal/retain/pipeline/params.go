// Package pipeline is the retain_batch pipeline: building the contents and retain params of a
// call, the per-document groups, the effective document id, the append merge with the stored
// body, the stale-request check and the forced re-extraction flag.
package pipeline

import (
	"slices"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

// Item is one retain content dict. An event_date is a string or a pyiso.Zoned.
type Item = *pyjson.OrderedMap

// Content is one retain content item ready for chunking and extraction.
type Content struct {
	Content             string
	Context             string
	EventDate           *pyiso.Zoned
	EventDateDefaulted  bool
	Metadata            *pyjson.OrderedMap
	Entities            any
	ResolveEntities     bool
	Tags                []string
	AttachmentFilenames *pyjson.OrderedMap
	ObservationScopes   any
	// The neighbours and the place in the document extraction labels the item with
	// (extract.Content).
	ContextBefore, ContextAfter, EarlierText string
	DocumentChunkIndex, DocumentChunkCount   *int
}

// Extract is the part of c fact extraction reads.
func (c Content) Extract() extract.Content {
	return extract.Content{Content: c.Content, Context: c.Context, EventDate: c.EventDate,
		EventDateDefaulted: c.EventDateDefaulted, Metadata: c.Metadata, Tags: c.Tags, ObservationScopes: c.ObservationScopes, ContextBefore: c.ContextBefore, ContextAfter: c.ContextAfter,
		EarlierText: c.EarlierText, DocumentChunkIndex: c.DocumentChunkIndex, DocumentChunkCount: c.DocumentChunkCount}
}

var notReplayed = map[string]bool{"content": true, "document_id": true, "update_mode": true, "tags": true, "force_reextract": true,
	"append_operation_id": true}

func get(item Item, key string) any {
	v, _ := item.Get(key)
	return v
}

func has(item Item, key string) bool {
	_, ok := item.Get(key)
	return ok
}

func stringsOf(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, _ := e.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

func sortedSet(tags []string) []string {
	out := slices.Clone(tags)
	slices.Sort(out)
	return slices.Compact(out)
}

func truthy(v any) bool {
	switch v.(type) {
	case pyiso.Zoned, *pyiso.Zoned, pyiso.DateTime:
		return true
	}
	return pyval.Truthy(v)
}

// BuildRetainParams is the retain params recorded on the document (the first item without the
// fields a reprocess does not replay, nulls dropped except event_date) and the sorted union of the
// document tags and every item's tags.
func BuildRetainParams(items []Item, documentTags []string) (*pyjson.OrderedMap, []string) {
	all := slices.Clone(documentTags)
	for _, it := range items {
		all = append(all, stringsOf(get(it, "tags"))...)
	}
	params := pyjson.NewOrderedMap()
	if len(items) > 0 {
		for k, v := range items[0].All() {
			if notReplayed[k] || (v == nil && k != "event_date") {
				continue
			}
			if k == "event_date" && v != nil {
				v = isoformatOrStr(v)
			}
			params.Set(k, v)
		}
	}
	return params, sortedSet(all)
}

func isoformatOrStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case pyiso.Zoned:
		return x.Isoformat()
	case *pyiso.Zoned:
		return x.Isoformat()
	case pyiso.DateTime:
		return x.Isoformat()
	}
	return pyval.Repr(v)
}

func dropNullValues(v any) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	m, ok := v.(*pyjson.OrderedMap)
	if !ok || m.Len() == 0 {
		return out
	}
	for k, x := range m.All() {
		if x != nil {
			out.Set(k, x)
		}
	}
	return out
}

// BuildContents turns the items into contents: tags merged with the document tags, an offset-less
// event_date read in tz, a missing or falsy one dated now (read from now per item) in tz, and an
// explicit null kept as undated.
func BuildContents(items []Item, documentTags []string, tz pyiso.TZ, now func() time.Time) ([]Content, error) {
	out := make([]Content, 0, len(items))
	for _, it := range items {
		tags := slices.Concat(stringsOf(get(it, "tags")), documentTags)
		ev, evSet := it.Get("event_date")
		var eventDate *pyiso.Zoned
		switch {
		case evSet && ev == nil:
		case truthy(ev):
			z, err := extract.ParseDatetimeFlexible(ev, tz)
			if err != nil {
				return nil, err
			}
			eventDate = &z
		default:
			z := NowIn(now(), tz)
			eventDate = &z
		}
		c := Content{
			EventDate:          eventDate,
			EventDateDefaulted: !evSet || (ev != nil && !truthy(ev)),
			Metadata:           dropNullValues(get(it, "metadata")),
			Entities:           []any{},
			ResolveEntities:    true,
			Tags:               sortedSet(tags),
			ObservationScopes:  get(it, "observation_scopes"),
		}
		c.Content, _ = get(it, "content").(string)
		c.Context, _ = get(it, "context").(string)
		if has(it, "entities") {
			c.Entities = get(it, "entities")
		}
		if b, ok := get(it, "resolve_entities").(bool); ok {
			c.ResolveEntities = b
		}
		c.AttachmentFilenames = pyjson.NewOrderedMap()
		if m, ok := get(it, "attachment_filenames").(*pyjson.OrderedMap); ok && m.Len() > 0 {
			c.AttachmentFilenames = m
		}
		out = append(out, c)
	}
	return out, nil
}

// NowIn is datetime.now(tz) at the instant t: microseconds truncated, and fold 1 on the second
// pass through a repeated wall time.
func NowIn(t time.Time, tz pyiso.TZ) pyiso.Zoned {
	t = t.Truncate(time.Microsecond)
	var wall time.Time
	var off int64
	if tz.Loc != nil {
		wall = t.In(tz.Loc)
		_, o := wall.Zone()
		off = int64(o) * 1_000_000
	} else {
		wall = t.UTC().Add(time.Duration(tz.OffsetUS) * time.Microsecond)
	}
	z := pyiso.Zoned{DateTime: pyiso.DateTime{Year: wall.Year(), Month: int(wall.Month()), Day: wall.Day(),
		Hour: wall.Hour(), Minute: wall.Minute(), Second: wall.Second(), Microsecond: wall.Nanosecond() / 1000}}
	z = z.Replace(tz)
	if tz.Loc != nil && z.OffsetUS != off {
		z.Fold = 1
		z = z.Replace(tz)
	}
	return z
}
