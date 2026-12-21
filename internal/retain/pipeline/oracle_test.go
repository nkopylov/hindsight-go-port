//go:build oracle

package pipeline

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/split"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

type raised struct{ class, msg string }

type classed interface{ PyClass() string }

func asRaised(err error) raised {
	var pe *pyval.Exception
	if errors.As(err, &pe) {
		return raised{pe.Class, pe.Msg}
	}
	var c classed
	if errors.As(err, &c) {
		return raised{c.PyClass(), err.Error()}
	}
	panic(fmt.Sprintf("unclassed error %T: %v", err, err))
}

func canon(t testing.TB, v any) string {
	if r, ok := v.(raised); ok {
		return "raised " + r.class + ": " + r.msg
	}
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatalf("dumps: %v", err)
	}
	return s
}

func pythonCanon(t testing.TB, res oracle.Result) string {
	if res.Err != nil {
		return "raised " + res.Err.Class + ": " + res.Err.Msg
	}
	v, err := pyjson.Loads(res.Raw)
	if err != nil {
		t.Fatalf("oracle result %s: %v", res.Raw, err)
	}
	return canon(t, v)
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func tzOf(spec any) (pyiso.TZ, bool) {
	s, ok := spec.(string)
	switch {
	case !ok:
		return pyiso.TZ{}, false
	case s == "utc":
		return pyiso.UTC, true
	case strings.HasPrefix(s, "fixed:"):
		var h, m int
		sign := int64(1)
		if s[6] == '-' {
			sign = -1
		}
		if _, err := fmt.Sscanf(s[7:], "%02d:%02d", &h, &m); err != nil {
			panic(err)
		}
		return pyiso.TZ{OffsetUS: sign * int64(h*3600+m*60) * 1_000_000}, true
	case strings.HasPrefix(s, "zone:"):
		tz, err := pyiso.LoadZone(s[5:])
		if err != nil {
			panic(err)
		}
		return tz, true
	}
	panic("bad tz " + s)
}

func intOf(m *pyjson.OrderedMap, k string, def int) int {
	v, ok := m.Get(k)
	if !ok {
		return def
	}
	return int(v.(int64))
}

func dtOf(v any) pyiso.Zoned {
	if s, ok := v.(string); ok {
		d, err := pyiso.FromISOFormat(s)
		if err != nil {
			panic(err)
		}
		return pyiso.Zoned{DateTime: d}
	}
	m := v.(*pyjson.OrderedMap)
	z := pyiso.Zoned{DateTime: pyiso.DateTime{Year: intOf(m, "y", 0), Month: intOf(m, "mo", 1), Day: intOf(m, "d", 1),
		Hour: intOf(m, "h", 0), Minute: intOf(m, "mi", 0), Second: intOf(m, "s", 0), Microsecond: intOf(m, "us", 0)},
		Fold: intOf(m, "fold", 0)}
	tzSpec, _ := m.Get("tz")
	if tz, ok := tzOf(tzSpec); ok {
		z = z.Replace(tz)
	}
	return z
}

func itemsOf(v any) []Item {
	var out []Item
	for _, x := range v.([]any) {
		src := x.(*pyjson.OrderedMap)
		it := pyjson.NewOrderedMap()
		for k, val := range src.All() {
			if d, ok := val.(*pyjson.OrderedMap); ok && k == "event_date" && d.Len() == 1 {
				if dv, isDT := d.Get("$datetime"); isDT {
					val = dtOf(dv)
				}
			}
			it.Set(k, val)
		}
		out = append(out, it)
	}
	return out
}

func strsOf(v any) []string {
	if v == nil {
		return nil
	}
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func strPtr(a *pyjson.OrderedMap, k string) *string {
	v, _ := a.Get(k)
	if v == nil {
		return nil
	}
	s := v.(string)
	return &s
}

func dtOut(z *pyiso.Zoned) any {
	if z == nil {
		return nil
	}
	off, name := any(nil), any(nil)
	if z.Aware {
		off = float64(z.OffsetUS) / 1e6
		if z.Zone != nil {
			name = z.Zone.String()
		} else {
			name = z.TZName()
		}
	}
	return om("y", z.Year, "mo", z.Month, "d", z.Day, "h", z.Hour, "mi", z.Minute, "s", z.Second, "us", z.Microsecond,
		"utcoffset_s", off, "tzname", name, "iso", z.Isoformat())
}

func contentJSON(c Content) any {
	tags := make([]any, len(c.Tags))
	for i, s := range c.Tags {
		tags[i] = s
	}
	return om("content", c.Content, "context", c.Context, "event_date", dtOut(c.EventDate), "metadata", c.Metadata,
		"entities", c.Entities, "resolve_entities", c.ResolveEntities, "tags", tags,
		"attachment_filenames", c.AttachmentFilenames, "observation_scopes", c.ObservationScopes,
		"event_date_defaulted", c.EventDateDefaulted, "context_before", c.ContextBefore, "context_after", c.ContextAfter, "earlier_text", c.EarlierText,
		"document_chunk_index", optInt(c.DocumentChunkIndex), "document_chunk_count", optInt(c.DocumentChunkCount))
}

func optInt(p *int) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}

func nowOf(a *pyjson.OrderedMap) time.Time {
	v, ok := a.Get("now")
	if !ok {
		return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	return dtOf(v).Time()
}

// ---- generators ---------------------------------------------------------------------------

var words = []string{"a", "Alice", "met", "Bob", "in", "Berlin", "Привет", "日本", "İstanbul", "ß", "🧠", "naïve", "{x}",
	"\"q\"", "\\", "\t", "\n", "\x01", "\x7f", "  ", "ü", ",", "[", "]", "{", "}", ":"}

func genText(r *rand.Rand, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(words[r.IntN(len(words))])
		if r.IntN(3) == 0 {
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func genScalar(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return int64(r.IntN(5))
	case 3:
		return float64(r.IntN(5))
	case 4:
		return float64(r.IntN(100)) / 8
	case 5:
		return int64(1) << 62
	default:
		return genText(r, 3)
	}
}

func genValue(r *rand.Rand, depth int) any {
	if depth <= 0 || r.IntN(3) > 0 {
		return genScalar(r)
	}
	if r.IntN(2) == 0 {
		l := []any{}
		for range r.IntN(3) {
			l = append(l, genValue(r, depth-1))
		}
		return l
	}
	return genObject(r, depth-1)
}

var keys = []string{"a", "b", "role", "content", "k", "ü", "z", "1"}

func genObject(r *rand.Rand, depth int) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		m.Set(keys[r.IntN(len(keys))], genValue(r, depth))
	}
	return m
}

func genTags(r *rand.Rand) []any {
	tags := []any{}
	for range r.IntN(4) {
		tags = append(tags, []string{"a", "b", "user:x", "Z", "é", "日本", "a"}[r.IntN(7)])
	}
	return tags
}

var isoDates = []string{"2024-06-05", "2024-06-05T10:00:00", "2024-06-05T10:00:00Z", "2024-06-05T10:00:00.5+05:30",
	"2024-06-05 10:00", "20240605T100000", "0001-01-01T00:00:00", "9999-12-31T23:59:59Z", "nope", "2024-13-01",
	"2025-10-26T02:30:00", "2025-03-30T02:30:00", "2025-11-02T01:30:00", "2024-06-05T10:00:00+01:00:30",
	"2024-06-05TZ", "2024-W23-3", "2024-06-05T10:00:00.123456-03:00", "2024-02-29T00:00:00Z", "Z"}

var tzSpecs = []any{nil, "utc", "fixed:+05:30", "fixed:-03:00", "zone:Europe/Berlin", "zone:America/New_York"}

func genDT(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return []string{"2024-06-05T10:00:00", "2024-06-05T10:00:00+02:00", "2025-10-26T02:30:00"}[r.IntN(3)]
	}
	day := [][3]int{{2024, 6, 5}, {2025, 10, 26}, {2025, 3, 30}, {2025, 11, 2}, {1, 1, 1}, {9999, 12, 31}}[r.IntN(6)]
	m := om("y", day[0], "mo", day[1], "d", day[2], "h", r.IntN(24), "mi", 30*r.IntN(2), "us", r.IntN(2)*500000)
	m.Set("tz", tzSpecs[r.IntN(len(tzSpecs))])
	if r.IntN(3) == 0 {
		m.Set("fold", 1)
	}
	return m
}

func genEventDate(r *rand.Rand) (any, bool) {
	switch r.IntN(12) {
	case 0:
		return nil, false
	case 1:
		return nil, true
	case 2:
		return "", true
	case 3:
		return om("$datetime", genDT(r)), true
	case 4:
		return []any{int64(0), false, int64(5), true, 1.5}[r.IntN(5)], true
	case 5:
		return genText(r, 2), true
	default:
		return isoDates[r.IntN(len(isoDates))], true
	}
}

func genItem(r *rand.Rand) *pyjson.OrderedMap {
	it := om("content", genText(r, 6))
	if r.IntN(2) == 0 {
		it.Set("context", genText(r, 3))
	}
	if ev, ok := genEventDate(r); ok {
		it.Set("event_date", ev)
	}
	switch r.IntN(4) {
	case 0:
		it.Set("metadata", genObject(r, 2))
	case 1:
		it.Set("metadata", nil)
	}
	switch r.IntN(4) {
	case 0:
		it.Set("tags", genTags(r))
	case 1:
		it.Set("tags", nil)
	}
	if r.IntN(3) == 0 {
		it.Set("document_id", []any{"d1", "d2", "", nil}[r.IntN(4)])
	}
	switch r.IntN(4) {
	case 0:
		it.Set("entities", []any{om("text", genText(r, 2), "type", "PERSON")})
		it.Set("resolve_entities", r.IntN(2) == 0)
	case 1:
		it.Set("entities", nil)
	}
	switch r.IntN(4) {
	case 0:
		it.Set("attachment_filenames", om("ab12", "x.pdf"))
	case 1:
		it.Set("attachment_filenames", nil)
	}
	if r.IntN(3) == 0 {
		it.Set("observation_scopes", []any{nil, "shared", "per_tag", []any{[]any{"a", "b"}}}[r.IntN(4)])
	}
	if r.IntN(4) == 0 {
		it.Set("update_mode", []any{"append", "replace", nil}[r.IntN(3)])
	}
	if r.IntN(5) == 0 {
		it.Set("strategy", []any{"fast", nil}[r.IntN(2)])
	}
	if r.IntN(6) == 0 {
		it.Set("force_reextract", r.IntN(2) == 0)
	}
	return it
}

func genItems(r *rand.Rand, max int) []any {
	out := []any{}
	for range r.IntN(max + 1) {
		out = append(out, genItem(r))
	}
	return out
}

func genDocTags(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return nil
	}
	return genTags(r)
}

func genJSONArray(r *rand.Rand) string {
	l := []any{}
	for range r.IntN(4) {
		if r.IntN(8) == 0 {
			l = append(l, genScalar(r))
		} else {
			l = append(l, genObject(r, 2))
		}
	}
	o := pyjson.Options{EnsureASCII: r.IntN(2) == 0}
	if r.IntN(3) == 0 {
		o.Separators = &[2]string{",", ":"}
	}
	s, err := pyjson.Dumps(l, o)
	if err != nil {
		panic(err)
	}
	return s
}

func genBody(r *rand.Rand) string {
	switch r.IntN(8) {
	case 0, 1, 2:
		return genJSONArray(r)
	case 3:
		return []string{`[{"a": 1, "a": 2}]`, `[{"a": -0.0}]`, `[{"x": {"y": 1, "y": 1}}]`, "[]", "[1]", "{}", `[{"a": 1e400}]`, " [ {} ] ", `[{"a": NaN}]`, `[{"a": Infinity}, {"b": -Infinity}]`}[r.IntN(10)]
	default:
		return genText(r, 8)
	}
}

func genTexts(r *rand.Rand) []any {
	out := []any{}
	for range r.IntN(4) {
		out = append(out, genBody(r))
	}
	return out
}

func mutateBody(r *rand.Rand, stored string) string {
	switch r.IntN(9) {
	case 0:
		return split.JoinDocumentParts([]string{stored, genBody(r)})
	case 1:
		return stored + genText(r, 3)
	case 2:
		return stored + "\x01" + genText(r, 2)
	case 3:
		if n := len([]rune(stored)); n > 0 {
			return string([]rune(stored)[:r.IntN(n)])
		}
		return ""
	case 4:
		return strings.Replace(split.JoinDocumentParts([]string{stored, genJSONArray(r)}), "1", "true", 1)
	case 5:
		return strings.ReplaceAll(split.JoinDocumentParts([]string{stored, genJSONArray(r)}), ", ", ",")
	case 6:
		return stored
	default:
		return genBody(r)
	}
}

func cloneItem(it *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range it.All() {
		out.Set(k, v)
	}
	return out
}

func genSameFields(r *rand.Rand) []any {
	base := genItem(r)
	out := []any{base}
	for range r.IntN(3) {
		c := cloneItem(base)
		c.Set("content", genText(r, 3))
		switch r.IntN(8) {
		case 0:
			c.Set("attachment_filenames", om("k", "f"))
		case 1:
			c.Set(keys[r.IntN(len(keys))], genScalar(r))
		case 2:
			c.Set("metadata", genObject(r, 1))
		case 3:
			if v, ok := c.Get("metadata"); ok {
				if m, isMap := v.(*pyjson.OrderedMap); isMap {
					flipped := pyjson.NewOrderedMap()
					ks := m.Keys()
					for i := len(ks) - 1; i >= 0; i-- {
						x, _ := m.Get(ks[i])
						if f, isF := x.(int64); isF && r.IntN(2) == 0 {
							x = float64(f)
						}
						flipped.Set(ks[i], x)
					}
					c.Set("metadata", flipped)
				}
			}
		case 4:
			if ev, ok := genEventDate(r); ok {
				c.Set("event_date", ev)
			}
		case 5:
			c.Set("tags", genTags(r))
		case 6:
			c.Set("metadata", om("n", []any{int64(1), 1.0, true, false, int64(0)}[r.IntN(5)]))
		}
		out = append(out, c)
	}
	return out
}

// ---- targets ------------------------------------------------------------------------------

type target struct {
	fn    string
	gen   func(r *rand.Rand) *pyjson.OrderedMap
	local func(a *pyjson.OrderedMap) any
}

func arg(a *pyjson.OrderedMap, k string) any {
	v, _ := a.Get(k)
	return v
}

var targets = []target{
	{
		fn: "retain.build_retain_params",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			return om("contents", genItems(r, 3), "document_tags", genDocTags(r))
		},
		local: func(a *pyjson.OrderedMap) any {
			items := itemsOf(arg(a, "contents"))
			if dc, ok := a.Get("doc_contents"); ok && dc != nil {
				var l []any
				for _, p := range dc.([]any) {
					l = append(l, p.([]any)[1])
				}
				items = itemsOf(l)
			}
			params, tags := BuildRetainParams(items, strsOf(arg(a, "document_tags")))
			lt := make([]any, len(tags))
			for i, s := range tags {
				lt[i] = s
			}
			return om("retain_params", params, "merged_tags", lt)
		},
	},
	{
		fn: "retain.build_contents",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			now := om("y", 2025, "mo", []int{3, 10, 11, 6}[r.IntN(4)], "d", []int{30, 26, 2, 5}[r.IntN(4)], "h", r.IntN(24),
				"mi", r.IntN(60), "s", r.IntN(60), "us", r.IntN(1_000_000), "tz", "utc")
			return om("contents", genItems(r, 3), "document_tags", genDocTags(r),
				"default_tz", tzSpecs[1+r.IntN(len(tzSpecs)-1)], "now", now)
		},
		local: func(a *pyjson.OrderedMap) any {
			tz, ok := tzOf(arg(a, "default_tz"))
			if !ok {
				tz = pyiso.UTC
			}
			now := nowOf(a)
			cs, err := BuildContents(itemsOf(arg(a, "contents")), strsOf(arg(a, "document_tags")), tz, func() time.Time { return now })
			if err != nil {
				return asRaised(err)
			}
			out := []any{}
			for _, c := range cs {
				out = append(out, contentJSON(c))
			}
			return out
		},
	},
	{
		fn:  "retain.join_document_parts",
		gen: func(r *rand.Rand) *pyjson.OrderedMap { return om("texts", genTexts(r)) },
		local: func(a *pyjson.OrderedMap) any {
			return split.JoinDocumentParts(strsOf(arg(a, "texts")))
		},
	},
	{
		fn:  "retain.merge_json_array_parts",
		gen: func(r *rand.Rand) *pyjson.OrderedMap { return om("texts", genTexts(r)) },
		local: func(a *pyjson.OrderedMap) any {
			if s, ok := split.MergeJSONArrayParts(strsOf(arg(a, "texts"))); ok {
				return s
			}
			return nil
		},
	},
	{
		fn: "retain.assert_append_extends_stored_body",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			stored := genBody(r)
			a := om("stored_original_text", stored, "new_body", mutateBody(r, stored), "document_id", []string{"d", "doc-ü"}[r.IntN(2)])
			if r.IntN(10) == 0 {
				a.Set("stored_original_text", nil)
			}
			return a
		},
		local: func(a *pyjson.OrderedMap) any {
			doc, ok := arg(a, "document_id").(string)
			if !ok {
				doc = "d"
			}
			if err := AssertAppendExtendsStoredBody(strPtr(a, "stored_original_text"), arg(a, "new_body").(string), doc); err != nil {
				return asRaised(err)
			}
			return nil
		},
	},
	{
		fn: "retain.is_strict_append_of_stored_document",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			stored := genBody(r)
			a := om("stored_original_text", stored, "full_document_body", mutateBody(r, stored))
			if r.IntN(10) == 0 {
				a.Set([]string{"stored_original_text", "full_document_body"}[r.IntN(2)], nil)
			}
			return a
		},
		local: func(a *pyjson.OrderedMap) any {
			return IsStrictAppendOfStoredDocument(strPtr(a, "stored_original_text"), strPtr(a, "full_document_body"))
		},
	},
	{
		fn: "retain.delta_batches",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			return om("indices", anyInts(genIndices(r)), "batch_size", int64(r.IntN(7)-1))
		},
		local: func(a *pyjson.OrderedMap) any {
			out := []any{}
			for _, b := range DeltaBatches(intsOf(arg(a, "indices")), int(arg(a, "batch_size").(int64))) {
				out = append(out, anyInts(b))
			}
			return out
		},
	},
	{
		fn: "retain.chunks_moved_since_plan",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			return om("stored", genHashPairs(r), "planned", genHashPairs(r), "written", genHashPairs(r))
		},
		local: func(a *pyjson.OrderedMap) any {
			written := map[int]string{}
			for k, v := range hashMap(arg(a, "written")) {
				if v != nil {
					written[k] = *v
				}
			}
			return anyInts(ChunksMovedSincePlan(hashMap(arg(a, "stored")), hashMap(arg(a, "planned")), written))
		},
	},
	{
		fn: "retain.classify_chunk_diff",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			var hashes []any
			for range r.IntN(7) {
				hashes = append(hashes, []string{"a", "b", "c", "d"}[r.IntN(4)])
			}
			return om("stored", genHashPairs(r), "new_hashes", hashes)
		},
		local: func(a *pyjson.OrderedMap) any {
			var stored []pg.ExistingChunk
			for k, v := range hashMap(arg(a, "stored")) {
				stored = append(stored, pg.ExistingChunk{ChunkIndex: k, ContentHash: v})
			}
			slices.SortFunc(stored, func(x, y pg.ExistingChunk) int { return x.ChunkIndex - y.ChunkIndex })
			var hashes []string
			for _, h := range arg(a, "new_hashes").([]any) {
				hashes = append(hashes, h.(string))
			}
			d := ClassifyChunkDiff(stored, hashes)
			return []any{anyInts(d.Unchanged), anyInts(d.Changed), anyInts(d.New), anyInts(d.Removed)}
		},
	},
	{
		fn: "retain.build_delta_contents",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			var contents, chunks []any
			for i := range r.IntN(3) {
				contents = append(contents, []any{fmt.Sprintf("content %d", i), []string{"", "ctx", "другой"}[r.IntN(3)]})
			}
			for i := range r.IntN(6) {
				chunks = append(chunks, []string{"", fmt.Sprintf("chunk %d", i)}[min(r.IntN(4), 1)])
			}
			return om("contents", contents, "chunks", chunks, "to_process", anyInts(genIndices(r)))
		},
		local: func(a *pyjson.OrderedMap) any {
			var contents []Content
			for _, c := range listOf(arg(a, "contents")) {
				p := c.([]any)
				contents = append(contents, Content{Content: p[0].(string), Context: p[1].(string)})
			}
			var chunks []string
			for _, c := range listOf(arg(a, "chunks")) {
				chunks = append(chunks, c.(string))
			}
			out, m := BuildDeltaContents(contents, chunks, intsOf(arg(a, "to_process")), nil, "")
			items := []any{}
			for _, c := range out {
				items = append(items, []any{c.Content, c.Context, c.ContextBefore, c.ContextAfter,
					int64(*c.DocumentChunkIndex), int64(*c.DocumentChunkCount)})
			}
			pairs := []any{}
			for i := range len(out) {
				pairs = append(pairs, []any{int64(i), int64(m[i])})
			}
			return []any{items, pairs}
		},
	},
	{
		fn:  "retain.chunk_ends_body",
		gen: genChunkEndsBody,
		local: func(a *pyjson.OrderedMap) any {
			var prev *string
			if v, ok := a.Get("previous"); ok && v != nil {
				s := v.(string)
				prev = &s
			}
			return ChunkEndsBody(arg(a, "body").(string), arg(a, "chunk").(string), prev)
		},
	},
	{
		fn:  "retain.same_fields_but_content",
		gen: func(r *rand.Rand) *pyjson.OrderedMap { return om("contents", genSameFields(r)) },
		local: func(a *pyjson.OrderedMap) any {
			return SameFieldsButContent(itemsOf(arg(a, "contents")))
		},
	},
}

func encodeArgs(t testing.TB, a *pyjson.OrderedMap) json.RawMessage {
	s, err := pyjson.Dumps(a, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(s)
}

func seedArgs(t testing.TB, fn string) []json.RawMessage {
	f, err := os.Open("../../../testdata/oracle/seeds/retain.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []json.RawMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var s struct {
			Fn   string          `json:"fn"`
			Args json.RawMessage `json:"args"`
		}
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		if s.Fn == fn {
			out = append(out, s.Args)
		}
	}
	return out
}

func outcome(want string) string {
	switch {
	case strings.HasPrefix(want, "raised "):
		return strings.SplitN(want, ":", 2)[0]
	case want == "true", want == "false", want == "null":
		return want
	}
	return "value"
}

func compare(t testing.TB, tg target, raw json.RawMessage, res oracle.Result, tally map[string]int) bool {
	t.Helper()
	if res.Err != nil && (res.Err.Class == "OracleArgError" || res.Err.Class == "KeyError") {
		t.Errorf("%s: oracle rejected %s: %s", tg.fn, raw, res.Err.Msg)
		return false
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := pythonCanon(t, res)
	if tally != nil {
		tally[outcome(want)]++
	}
	got := canon(t, tg.local(v.(*pyjson.OrderedMap)))
	if got != want {
		t.Errorf("%s(%s):\n go     %s\n python %s", tg.fn, raw, got, want)
		return false
	}
	return true
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			seeds := seedArgs(t, tg.fn)
			total, mismatches, tally := 0, 0, map[string]int{}
			const batch = 5000
			for done := 0; done < n+len(seeds); {
				var args []json.RawMessage
				for ; done < n+len(seeds) && len(args) < batch; done++ {
					if done < len(seeds) {
						args = append(args, seeds[done])
					} else {
						args = append(args, encodeArgs(t, tg.gen(r)))
					}
				}
				calls := make([]oracle.BatchCall, len(args))
				for i, a := range args {
					calls[i] = oracle.BatchCall{Fn: tg.fn, Args: a}
				}
				res, err := pool.CallMany(context.Background(), calls, 200)
				if err != nil {
					t.Fatal(err)
				}
				for i := range res {
					total++
					if !compare(t, tg, args[i], res[i], tally) {
						if mismatches++; mismatches >= 10 {
							t.Fatal("stopping after 10 mismatches")
						}
					}
				}
			}
			t.Logf("target %s: %d cases (%d seeds), %d mismatches, outcomes %v", tg.fn, total, len(seeds), mismatches, tally)
		})
	}
}

func fuzzBySeed(f *testing.F, fn string) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	var tg target
	for _, x := range targets {
		if x.fn == fn {
			tg = x
		}
	}
	for s := range uint64(8) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		raw := encodeArgs(t, tg.gen(rand.New(rand.NewPCG(seed, seed))))
		res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{{Fn: tg.fn, Args: raw}})
		if err != nil {
			t.Fatal(err)
		}
		compare(t, tg, raw, res[0], nil)
	})
}

func FuzzDiffBuildRetainParams(f *testing.F) { fuzzBySeed(f, "retain.build_retain_params") }
func FuzzDiffBuildContents(f *testing.F)     { fuzzBySeed(f, "retain.build_contents") }
func FuzzDiffAssertAppendExtends(f *testing.F) {
	fuzzBySeed(f, "retain.assert_append_extends_stored_body")
}
func FuzzDiffSameFieldsButContent(f *testing.F) { fuzzBySeed(f, "retain.same_fields_but_content") }
func FuzzDiffDeltaBatches(f *testing.F)         { fuzzBySeed(f, "retain.delta_batches") }
func FuzzDiffChunksMovedSincePlan(f *testing.F) { fuzzBySeed(f, "retain.chunks_moved_since_plan") }

func anyInts(l []int) []any {
	out := []any{}
	for _, x := range l {
		out = append(out, int64(x))
	}
	return out
}

func listOf(v any) []any {
	l, _ := v.([]any)
	return l
}

func intsOf(v any) []int {
	out := []int{}
	for _, x := range listOf(v) {
		out = append(out, int(x.(int64)))
	}
	return out
}

func genIndices(r *rand.Rand) []int {
	out := []int{}
	for range r.IntN(8) {
		out = append(out, r.IntN(9)-1)
	}
	return out
}

// genHashPairs are [index, hash or null] pairs with distinct indices.
func genHashPairs(r *rand.Rand) []any {
	out := []any{}
	for _, i := range r.Perm(7)[:r.IntN(6)] {
		var h any = []string{"a", "b", "c"}[r.IntN(3)]
		if r.IntN(5) == 0 {
			h = nil
		}
		out = append(out, []any{int64(i), h})
	}
	return out
}

func hashMap(v any) map[int]*string {
	out := map[int]*string{}
	for _, p := range listOf(v) {
		pair := p.([]any)
		var h *string
		if s, ok := pair[1].(string); ok {
			h = &s
		}
		out[int(pair[0].(int64))] = h
	}
	return out
}

func genChunkEndsBody(r *rand.Rand) *pyjson.OrderedMap {
	words := []string{"continue", "hi", "Grüße", "日本", "ok", "the end", "x"}
	n := 1 + r.IntN(5)
	entries := make([]any, n)
	for i := range entries {
		text := ""
		for range 1 + r.IntN(4) {
			text += words[r.IntN(len(words))] + " "
		}
		entries[i] = om("role", []string{"user", "assistant"}[i%2], "content", text)
	}
	dump := func(v []any) string {
		if r.IntN(3) == 0 {
			lines := []string{}
			for _, e := range v {
				s, _ := pyjson.Dumps(e, pyjson.Options{})
				lines = append(lines, s)
			}
			return strings.Join(lines, "\n")
		}
		s, _ := pyjson.Dumps(v, pyjson.Options{EnsureASCII: r.IntN(2) == 0})
		return s
	}
	body := dump(entries)
	if r.IntN(5) == 0 {
		body = "prose " + strings.Repeat(words[r.IntN(len(words))]+" ", 1+r.IntN(6))
	}
	lo := r.IntN(n)
	hi := lo + 1 + r.IntN(n-lo)
	chunk := dump(entries[lo:hi])
	switch r.IntN(5) {
	case 0:
		rs := []rune(body)
		chunk = string(rs[r.IntN(len(rs)):])
	case 1:
		cut := om("role", "user", "content", "cut "+words[r.IntN(len(words))])
		chunk = dump([]any{cut})
	}
	a := om("body", body, "chunk", chunk)
	if lo > 0 && r.IntN(2) == 0 {
		a.Set("previous", dump(entries[r.IntN(lo):lo]))
	}
	return a
}
