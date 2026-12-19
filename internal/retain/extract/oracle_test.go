//go:build oracle

package extract

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func dumps(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatalf("dumps %#v: %v", v, err)
	}
	return s
}

func loads(t testing.TB, raw []byte) any {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatalf("loads %s: %v", raw, err)
	}
	return v
}

func strs(l []string) any {
	if l == nil {
		return nil
	}
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func errText(err error) string {
	if e, ok := err.(*pyval.Exception); ok {
		return "error " + e.Class + ": " + e.Msg
	}
	return "error go: " + err.Error()
}

// ---- generators ----------------------------------------------------------------------------

var words = []string{
	"Alice", "met", "Bob", "yesterday", "last night", "Today", "TONIGHT", "tonite", "tonit", "this morning",
	"next week", "last month", "this Month", "tomorrow", "N/A", "n/a", "N/a", "", " ", "none", "null", "İ", "ß",
	"Привет", "東京", "🧠", "é", "_x", "x_", "9", "-", ":", "lastnight", "yesterday's", "éyesterday", "\t", "\n",
	"topic:empathy", "Focus", "  pad  ", " ", "nexT weeK", "THIS WEEK",
}

func genText(r *rand.Rand) string {
	var b strings.Builder
	for i := range r.IntN(5) {
		if i > 0 && r.IntN(3) > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(pick(r, words...))
	}
	return b.String()
}

func bigInt() *big.Int {
	b, _ := new(big.Int).SetString("123456789012345678901234567890", 10)
	return b
}

func genScalar(r *rand.Rand) any {
	switch r.IntN(9) {
	case 0:
		return nil
	case 1:
		return pick[any](r, true, false)
	case 2:
		return int64(r.IntN(7) - 2)
	case 3:
		return pick[any](r, 0.0, 1.5, -0.0, 2.0, 1e20, 0.1, 3.0)
	case 4:
		return bigInt()
	default:
		return genText(r)
	}
}

func genValue(r *rand.Rand, depth int) any {
	k := r.IntN(10)
	if depth > 2 {
		k = r.IntN(6)
	}
	switch {
	case k < 6:
		return genScalar(r)
	case k < 8:
		l := []any{}
		for range r.IntN(4) {
			l = append(l, genValue(r, depth+1))
		}
		return l
	default:
		m := pyjson.NewOrderedMap()
		for range r.IntN(4) {
			m.Set(pick(r, "text", "facts", "a", "what", genText(r)), genValue(r, depth+1))
		}
		return m
	}
}

type dtSpec struct {
	arg any
	z   *pyiso.Zoned
}

var zones = []string{"Europe/Berlin", "America/New_York", "Australia/Lord_Howe", "Asia/Kolkata", "UTC", "America/Sao_Paulo", "Pacific/Apia"}

func genWall(r *rand.Rand) pyiso.DateTime {
	d := pyiso.DateTime{Year: pick(r, 2024, 2023, 1999, 2099, 2150, 1, 9999, 1900, 1880), Month: r.IntN(12) + 1,
		Day: r.IntN(28) + 1, Hour: r.IntN(24), Minute: r.IntN(60), Second: r.IntN(60)}
	if r.IntN(4) == 0 {
		d.Year = r.IntN(9997) + 2
	}
	if r.IntN(3) == 0 {
		d.Month, d.Day, d.Hour = pick(r, 3, 10, 11, 4, 9), r.IntN(10)+22, r.IntN(5)
		if d.Day > 30 {
			d.Day = 30
		}
	}
	if r.IntN(3) == 0 {
		d.Microsecond = r.IntN(1000000)
	}
	if d.Year == 9999 && r.IntN(2) == 0 {
		d.Month, d.Day, d.Hour = 12, 31, 23
	}
	return d
}

func genTZ(r *rand.Rand) (string, pyiso.TZ) {
	switch r.IntN(4) {
	case 0:
		return "utc", pyiso.UTC
	case 1:
		h, m := r.IntN(14), pick(r, 0, 30, 45)
		sign, mult := pick(r, "+", "-"), int64(1)
		if sign == "-" {
			mult = -1
		}
		return fmt.Sprintf("fixed:%s%02d:%02d", sign, h, m), pyiso.TZ{OffsetUS: mult * int64(h*3600+m*60) * 1e6}
	default:
		name := pick(r, zones...)
		tz, err := pyiso.LoadZone(name)
		if err != nil {
			panic(err)
		}
		return "zone:" + name, tz
	}
}

func genDate(r *rand.Rand, allowNone bool) dtSpec {
	k := r.IntN(4)
	if allowNone && r.IntN(5) == 0 {
		return dtSpec{}
	}
	w := genWall(r)
	switch k {
	case 0:
		z := pyiso.Zoned{DateTime: w}
		return dtSpec{arg: w.Isoformat(), z: &z}
	case 1:
		w.Aware, w.OffsetUS = true, int64(r.IntN(28*4)-14*4)*15*60*1e6
		z := pyiso.Zoned{DateTime: w}
		return dtSpec{arg: w.Isoformat(), z: &z}
	default:
		spec, tz := genTZ(r)
		fold := 0
		if r.IntN(3) == 0 {
			fold = 1
		}
		z := pyiso.Zoned{DateTime: w, Fold: fold}.Replace(tz)
		return dtSpec{arg: map[string]any{"y": w.Year, "mo": w.Month, "d": w.Day, "h": w.Hour, "mi": w.Minute, "s": w.Second,
			"us": w.Microsecond, "tz": spec, "fold": fold}, z: &z}
	}
}

func genISOString(r *rand.Rand) string {
	w := genWall(r)
	var b strings.Builder
	sep := pick(r, "-", "-", "")
	fmt.Fprintf(&b, "%04d", w.Year)
	switch r.IntN(8) {
	case 0:
		fmt.Fprintf(&b, "%sW%02d", sep, r.IntN(55))
		if r.IntN(2) == 0 {
			fmt.Fprintf(&b, "%s%d", sep, r.IntN(9))
		}
	case 1:
		fmt.Fprintf(&b, "%s%03d", sep, r.IntN(368))
	case 2:
		fmt.Fprintf(&b, "-%02d", w.Month)
	default:
		fmt.Fprintf(&b, "%s%02d%s%02d", sep, w.Month, sep, w.Day)
	}
	if r.IntN(5) > 0 {
		b.WriteString(pick(r, "T", "T", " ", "x", "t"))
		tsep := pick(r, ":", ":", "")
		h := w.Hour
		if r.IntN(10) == 0 {
			h = 24
		}
		fmt.Fprintf(&b, "%02d", h)
		if r.IntN(6) > 0 {
			fmt.Fprintf(&b, "%s%02d", tsep, w.Minute)
			if r.IntN(3) > 0 {
				fmt.Fprintf(&b, "%s%02d", tsep, w.Second)
				if r.IntN(2) == 0 {
					fmt.Fprintf(&b, "%s%s", pick(r, ".", ","), fmt.Sprintf("%08d", r.IntN(100000000))[:1+r.IntN(8)])
				}
			}
		}
		switch r.IntN(6) {
		case 0:
			b.WriteString(pick(r, "Z", "z"))
		case 1:
			fmt.Fprintf(&b, "%s%02d", pick(r, "+", "-"), r.IntN(26))
		case 2:
			fmt.Fprintf(&b, "%s%02d%s%02d", pick(r, "+", "-"), r.IntN(26), pick(r, ":", ""), r.IntN(62))
		}
	}
	s := []rune(b.String())
	for range r.IntN(3) {
		if len(s) == 0 {
			break
		}
		i := r.IntN(len(s))
		c := []rune(pick(r, "0", "9", "-", ":", "T", " ", "+", "_", ".", ",", "W", "Z", "\t", "é", ""))
		switch r.IntN(3) {
		case 0:
			s = append(append(append([]rune{}, s[:i]...), c...), s[i:]...)
		case 1:
			s = append(append(append([]rune{}, s[:i]...), c...), s[i+1:]...)
		default:
			s = append(append([]rune{}, s[:i]...), s[i+1:]...)
		}
	}
	return string(s)
}

// ---- parse_facts --------------------------------------------------------------------------

var labelConfigs = []string{
	`null`,
	`[]`,
	`{"attributes": []}`,
	`[{"key": "topic", "type": "value", "tag": true, "values": [{"value": "empathy"}, {"value": "Focus"}]}, {"key": "mood", "type": "text"}]`,
	`{"attributes": [{"key": "topic", "values": [{"value": "empathy", "description": "d"}]}, {"key": "mood", "free_values": true, "tag": true}, {"key": "skills", "multi_value": true, "values": [{"value": "go"}, {"value": "py"}]}]}`,
	`[{"key": "person", "type": "map", "tag": true, "fields": {"name": {"type": "text"}, "address": {"type": "map", "fields": {"city": {}}}, "skills": {"type": "multi-values"}, "langs": {"type": "multi-text"}, "empty": {"type": "map"}}}, {"key": "Topic", "type": "multi-values", "values": [{"value": "Empathy"}]}, {"key": "x", "type": "map"}]`,
}

func genLabelsValue(r *rand.Rand) any {
	switch r.IntN(6) {
	case 0:
		return genValue(r, 1)
	case 1:
		return pick[any](r, nil, "topic", []any{"topic"})
	}
	m := pyjson.NewOrderedMap()
	for range r.IntN(5) {
		key := pick(r, "topic", "mood", "skills", "person", "Topic", "x", "other")
		var v any
		switch r.IntN(5) {
		case 0:
			v = pick[any](r, "empathy", "Focus", "focus", " Empathy ", "bogus", "none", "N/A", "", "go", "py", "Calm")
		case 1:
			l := []any{}
			for range r.IntN(4) {
				l = append(l, pick[any](r, "empathy", "Focus", "go", "x", 5, nil, " ", "NULL", "calm"))
			}
			v = l
		case 2:
			v = genPerson(r, 0)
		case 3:
			v = []any{genPerson(r, 0), "x", genPerson(r, 0)}
		default:
			v = genValue(r, 1)
		}
		m.Set(key, v)
	}
	return m
}

func genPerson(r *rand.Rand, depth int) any {
	m := pyjson.NewOrderedMap()
	for range r.IntN(5) {
		key := pick(r, "name", "address", "skills", "langs", "empty", "city", "zzz")
		var v any
		switch r.IntN(5) {
		case 0:
			v = pick[any](r, "Bob", " Ann ", "", "none", nil, 7, "Rome")
		case 1:
			v = []any{pick[any](r, "a", "N/A", 3), pick[any](r, "b", " ", "c")}
		case 2:
			if depth < 2 {
				v = genPerson(r, depth+1)
			}
		case 3:
			if depth < 2 {
				v = []any{genPerson(r, depth+1), "x"}
			}
		default:
			v = genScalar(r)
		}
		m.Set(key, v)
	}
	return m
}

func genTextValue(r *rand.Rand) any {
	if r.IntN(12) == 0 {
		return genValue(r, 1)
	}
	if r.IntN(10) == 0 {
		return pick[any](r, nil, "", "N/A", "n/a")
	}
	return genText(r) + pick(r, "", " fact")
}

func genEntities(r *rand.Rand) any {
	if r.IntN(8) == 0 {
		return genValue(r, 1)
	}
	l := []any{}
	for range r.IntN(5) {
		switch r.IntN(6) {
		case 0:
			l = append(l, om("text", pick[any](r, "Bob", 3, nil, "topic:empathy")))
		case 1:
			l = append(l, genScalar(r))
		default:
			l = append(l, pick[any](r, "Alice", "topic:empathy", "TOPIC:Focus", "mood:calm", "person:name:Bob", "  ", "a\u0000", "\u0007 "))
		}
	}
	return l
}

func genCausal(r *rand.Rand) any {
	if r.IntN(15) == 0 {
		return genValue(r, 1)
	}
	l := []any{}
	for range r.IntN(4) {
		if r.IntN(8) == 0 {
			l = append(l, genScalar(r))
			continue
		}
		rel := pyjson.NewOrderedMap()
		if r.IntN(10) > 0 {
			var t any = int64(r.IntN(6) - 1)
			if r.IntN(10) == 0 {
				t = pick[any](r, true, false, 1.0, 0.5, -0.0, 2.0, bigInt(), nil, "0", []any{})
			}
			rel.Set("target_index", t)
		}
		if r.IntN(10) > 0 {
			rel.Set("relation_type", pick[any](r, "caused_by", "caused_by", "causes", nil, 1, "Caused_by"))
		}
		l = append(l, rel)
	}
	return l
}

func genAttach(r *rand.Rand) any {
	if r.IntN(10) == 0 {
		return genValue(r, 1)
	}
	l := []any{}
	for range r.IntN(4) {
		l = append(l, pick[any](r, int64(1), int64(2), int64(0), int64(-1), true, false, "2", 1.0, bigInt()))
	}
	return l
}

func genRawFact(r *rand.Rand) any {
	if r.IntN(12) == 0 {
		return genScalar(r)
	}
	m := pyjson.NewOrderedMap()
	keys := []string{"what", "when", "where", "who", "why", "factual_core", "text", "fact_kind", "fact_type",
		"occurred_start", "occurred_end", "entities", "causal_relations", "from_attachments", "labels", "junk"}
	for _, k := range keys {
		p := 2
		if k == "what" {
			p = 8
		}
		if r.IntN(10) >= p+1 {
			continue
		}
		var v any
		switch k {
		case "fact_kind":
			v = pick[any](r, "event", "event", "conversation", "other", "assistant", nil, 3)
		case "fact_type":
			v = pick[any](r, "world", "assistant", "experience", nil, 1)
		case "occurred_start", "occurred_end":
			v = pick[any](r, genISOString(r), "2024-06-05", "", "N/A", nil, int64(5), "2024-06-05T10:00:00Z")
		case "entities":
			v = genEntities(r)
		case "causal_relations":
			v = genCausal(r)
		case "from_attachments":
			v = genAttach(r)
		case "labels":
			v = genLabelsValue(r)
		default:
			v = genTextValue(r)
		}
		m.Set(k, v)
	}
	return m
}

func factOut(f Fact) *pyjson.OrderedMap {
	opt := func(s *string) any {
		if s == nil {
			return nil
		}
		return *s
	}
	var rels any
	if f.CausalRelations != nil {
		l := []any{}
		for _, c := range f.CausalRelations {
			l = append(l, om("target_fact_index", int64(c.TargetFactIndex), "relation_type", c.RelationType))
		}
		rels = l
	}
	var atts any
	if f.FromAttachments != nil {
		atts = append([]any{}, f.FromAttachments...)
	}
	return om("fact", f.Fact, "fact_type", f.FactType, "occurred_start", opt(f.OccurredStart), "occurred_end", opt(f.OccurredEnd),
		"where", nil, "entities", strs(f.Entities), "causal_relations", rels, "from_attachments", atts)
}

type parseCase struct {
	text   string
	opts   ParseOptions
	labels string
}

func genParseCase(r *rand.Rand) (oracle.BatchCall, parseCase) {
	facts := []any{}
	for range r.IntN(7) {
		facts = append(facts, genRawFact(r))
	}
	ed := genDate(r, true)
	labels := pick(r, labelConfigs...)
	if r.IntN(3) == 0 {
		labels = "null"
	}
	pc := parseCase{
		text:   dumpsNoT(facts),
		labels: labels,
		opts: ParseOptions{Mode: pick(r, "concise", "concise", "verbose", "verbatim", "custom"), Causal: r.IntN(4) > 0,
			EventDate: ed.z, AllowFreeForm: r.IntN(3) > 0},
	}
	pc.opts.ExpectedKeys = []string{}
	for _, k := range []string{"what", "when", "who", "fact_type", "entities", "junk", "text"} {
		if r.IntN(2) == 0 {
			pc.opts.ExpectedKeys = append(pc.opts.ExpectedKeys, k)
		}
	}
	args := map[string]any{"raw_facts_json": pc.text, "mode": pc.opts.Mode, "causal": pc.opts.Causal, "event_date": ed.arg,
		"entity_labels": json.RawMessage(labels), "free_form": pc.opts.AllowFreeForm, "expected_keys": strs(pc.opts.ExpectedKeys)}
	return oracle.BatchCall{Fn: "extract.parse_facts", Args: args}, pc
}

func dumpsNoT(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func localParse(t testing.TB, pc parseCase) string {
	raw := loads(t, []byte(pc.text)).([]any)
	o := pc.opts
	o.EntityLabels = loads(t, []byte(pc.labels))
	res, err := ParseFacts(raw, o)
	if err != nil {
		return errText(err)
	}
	facts := []any{}
	for _, f := range res.Facts {
		facts = append(facts, factOut(f))
	}
	drifted := strs(res.DriftedKeys)
	if drifted == nil {
		drifted = []any{}
	}
	return dumps(t, om("facts", facts, "malformed", res.Malformed, "drifted", drifted, "unreadable", res.Unreadable))
}

// ---- assemble -----------------------------------------------------------------------------

func dtOut(z *pyiso.Zoned) any {
	if z == nil {
		return nil
	}
	var zone any
	if k := z.ZoneKey(); k != "" {
		zone = k
	}
	return om("iso", z.Isoformat(), "zone", zone, "fold", int64(z.Fold))
}

func extractedOut(facts []ExtractedFact, chunks []ChunkMetadata) *pyjson.OrderedMap {
	fl := []any{}
	for _, f := range facts {
		rels := []any{}
		for _, c := range f.CausalRelations {
			rels = append(rels, om("relation_type", c.RelationType, "target_fact_index", int64(c.TargetFactIndex)))
		}
		var where any
		if f.Where != nil {
			where = *f.Where
		}
		var meta any = pyjson.NewOrderedMap()
		if f.Metadata != nil {
			meta = f.Metadata
		}
		fl = append(fl, om("fact_text", f.FactText, "fact_type", f.FactType, "entities", strs(f.Entities),
			"occurred_start", dtOut(f.OccurredStart), "occurred_end", dtOut(f.OccurredEnd), "where", where,
			"causal_relations", rels, "content_index", int64(f.ContentIndex), "chunk_index", int64(f.ChunkIndex),
			"context", f.Context, "mentioned_at", dtOut(f.MentionedAt), "metadata", meta, "tags", strs(f.Tags),
			"attachment_ids", strs(f.AttachmentIDs), "observation_scopes", f.ObservationScopes))
	}
	cl := []any{}
	for _, c := range chunks {
		cl = append(cl, om("chunk_text", c.ChunkText, "fact_count", int64(c.FactCount), "content_index", int64(c.ContentIndex),
			"chunk_index", int64(c.ChunkIndex)))
	}
	return om("facts", fl, "chunks", cl)
}

var placeholders = []string{"⟦hs-att:0123456789ab⟧", "⟦hs-att:ba9876543210⟧", "⟦hs-att:0123456789aB⟧", "⟦hs-att:0123⟧"}

func genChunkText(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(4) + 1 {
		if r.IntN(3) == 0 {
			b.WriteString(pick(r, placeholders...))
		} else {
			b.WriteString(genText(r) + " ")
		}
	}
	return b.String()
}

func genScopes(r *rand.Rand) any {
	return pick[any](r, nil, nil, "shared", "per_tag", "", []any{[]any{"a", "b"}, []any{"c"}}, []any{})
}

type assembleCase struct {
	contents []Content
	results  []ContentResult
	cfg      Config
	labels   string
}

func genAssemble(r *rand.Rand, chunksMode bool) (oracle.BatchCall, assembleCase) {
	var ac assembleCase
	var cargs, rargs []any
	for range r.IntN(3) + 1 {
		ed := genDate(r, true)
		for ed.z != nil && (ed.z.Year == 1 || ed.z.Year == 9999) && (chunksMode || r.IntN(2) == 0) {
			ed = genDate(r, true)
		}
		meta := om("k", genText(r))
		tags := []string{}
		for range r.IntN(3) {
			tags = append(tags, pick(r, "a", "b", "topic:empathy", "person:name:Bob"))
		}
		scopes := genScopes(r)
		c := Content{Content: genChunkText(r) + strings.Repeat("word ", r.IntN(30)), Context: genText(r), EventDate: ed.z,
			Metadata: meta, Tags: tags, ObservationScopes: scopes}
		ac.contents = append(ac.contents, c)
		cargs = append(cargs, map[string]any{"content": c.Content, "context": c.Context, "event_date": ed.arg,
			"metadata": json.RawMessage(dumpsNoT(meta)), "tags": tags, "observation_scopes": json.RawMessage(dumpsNoT(scopes))})

		var res ContentResult
		var factArgs, chunkArgs []any
		for range r.IntN(3) {
			n := r.IntN(4)
			text := genChunkText(r)
			res.Chunks = append(res.Chunks, ChunkResult{Text: text, FactCount: n})
			chunkArgs = append(chunkArgs, []any{text, n})
			for range n {
				f := Fact{Fact: genText(r) + "f", FactType: pick(r, "world", "experience"), Entities: []string{}}
				fa := map[string]any{"fact": f.Fact, "fact_type": f.FactType}
				if r.IntN(2) == 0 {
					for range r.IntN(3) {
						f.Entities = append(f.Entities, pick(r, "Bob", "topic:empathy", "Topic:Focus", "mood:calm", "person:name:Bob", "x"))
					}
					fa["entities"] = f.Entities
				} else {
					f.Entities = nil
				}
				for _, k := range []string{"occurred_start", "occurred_end"} {
					if r.IntN(2) == 0 {
						s := pick(r, genISOString(r), "2024-06-05T10:00:00", "2024-03-31T02:30", "2024-10-27T02:30:00", "")
						if k == "occurred_start" {
							f.OccurredStart = &s
						} else {
							f.OccurredEnd = &s
						}
						fa[k] = s
					}
				}
				if r.IntN(2) == 0 {
					var rl []any
					for range r.IntN(3) {
						ti := r.IntN(6) - 1
						f.CausalRelations = append(f.CausalRelations, CausalRelation{RelationType: "caused_by", TargetFactIndex: ti})
						rl = append(rl, map[string]any{"target_fact_index": ti, "relation_type": "caused_by"})
					}
					fa["causal_relations"] = rl
				}
				if r.IntN(3) == 0 {
					f.FromAttachments = []any{}
					var al []any
					for range r.IntN(4) {
						n := int64(r.IntN(5) - 1)
						f.FromAttachments = append(f.FromAttachments, n)
						al = append(al, n)
					}
					fa["from_attachments"] = al
				}
				res.Facts = append(res.Facts, f)
				factArgs = append(factArgs, fa)
			}
		}
		ac.results = append(ac.results, res)
		if factArgs == nil {
			factArgs = []any{}
		}
		if chunkArgs == nil {
			chunkArgs = []any{}
		}
		rargs = append(rargs, map[string]any{"facts": factArgs, "chunks": chunkArgs})
	}
	ac.labels = pick(r, labelConfigs...)
	ac.cfg = Config{Mode: pick(r, "concise", "verbatim"), DefaultObservationScopes: genScopes(r),
		DefaultTimezone: pick(r, "", "Europe/Berlin", "America/New_York", "UTC")}
	args := map[string]any{"contents": cargs, "results": rargs, "mode": ac.cfg.Mode, "entity_labels": json.RawMessage(ac.labels),
		"default_observation_scopes": json.RawMessage(dumpsNoT(ac.cfg.DefaultObservationScopes))}
	if ac.cfg.DefaultTimezone != "" {
		args["default_timezone"] = ac.cfg.DefaultTimezone
	}
	fn := "extract.assemble"
	if chunksMode {
		fn = "extract.extract_chunks"
		args["chunk_size"] = pick(r, 20, 50, 3000)
		delete(args, "results")
	}
	return oracle.BatchCall{Fn: fn, Args: args}, ac
}

func localAssemble(t testing.TB, ac assembleCase) string {
	cfg := ac.cfg
	cfg.EntityLabels = loads(t, []byte(ac.labels))
	cfg.DefaultObservationScopes = loads(t, []byte(dumpsNoT(cfg.DefaultObservationScopes)))
	contents := jsonContents(t, ac.contents)
	facts, chunks, err := Assemble(contents, ac.results, cfg)
	if err != nil {
		return errText(err)
	}
	return dumps(t, extractedOut(facts, chunks))
}

func jsonContents(t testing.TB, in []Content) []Content {
	out := make([]Content, len(in))
	for i, c := range in {
		c.ObservationScopes = loads(t, []byte(dumpsNoT(c.ObservationScopes)))
		out[i] = c
	}
	return out
}

func localChunks(t testing.TB, ac assembleCase, python json.RawMessage) string {
	var res struct {
		Chunks []struct {
			ChunkText    string `json:"chunk_text"`
			ContentIndex int    `json:"content_index"`
		} `json:"chunks"`
	}
	if err := json.Unmarshal(python, &res); err != nil {
		return "unparsable python result"
	}
	byContent := make([][]string, len(ac.contents))
	for _, c := range res.Chunks {
		byContent[c.ContentIndex] = append(byContent[c.ContentIndex], c.ChunkText)
	}
	calls := 0
	facts, chunks, err := ExtractFactsChunks(jsonContents(t, ac.contents), func(s string) ([]string, error) {
		if s != ac.contents[calls].Content {
			return nil, fmt.Errorf("chunker called out of order")
		}
		calls++
		return byContent[calls-1], nil
	})
	if err != nil {
		return errText(err)
	}
	return dumps(t, extractedOut(facts, chunks))
}

// ---- targets ------------------------------------------------------------------------------

type target struct {
	name string
	gen  func(r *rand.Rand) (oracle.BatchCall, func(t testing.TB, py oracle.Result) (want, got string))
}

func pyAnswer(t testing.TB, res oracle.Result) string {
	if res.Err != nil {
		var e *oracle.Error
		if ok := asOracleErr(res.Err, &e); ok {
			return "error " + e.Class + ": " + e.Msg
		}
		t.Fatalf("oracle: %v", res.Err)
	}
	return dumps(t, fromWire(loads(t, res.Raw)))
}

// fromWire turns the oracle's {"$f64": bits} encoding of non-finite floats back into float64.
func fromWire(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = fromWire(x[i])
		}
	case *pyjson.OrderedMap:
		if bits, ok := x.Get("$f64"); ok && x.Len() == 1 {
			if s, ok := bits.(string); ok {
				if u, err := strconv.ParseUint(s, 16, 64); err == nil {
					return math.Float64frombits(u)
				}
			}
		}
		for _, k := range x.Keys() {
			e, _ := x.Get(k)
			x.Set(k, fromWire(e))
		}
	}
	return v
}

func asOracleErr(err error, out **oracle.Error) bool {
	e, ok := err.(*oracle.Error)
	if ok {
		*out = e
	}
	return ok
}

func isoOf(t testing.TB, raw json.RawMessage) string {
	var v map[string]any
	if string(raw) == "null" {
		return "null"
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("dt %s: %v", raw, err)
	}
	return v["iso"].(string)
}

func zIso(z *pyiso.Zoned) string {
	if z == nil {
		return "null"
	}
	return z.Isoformat()
}

func targets() []target {
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		panic(err)
	}
	return []target{
		{"ChunkNeighbours", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			limit := r.IntN(8) - 1
			chunks := []string{}
			for range r.IntN(4) + 1 {
				chunks = append(chunks, genChunkText(r))
			}
			before, after := pick(r, "", genChunkText(r)), pick(r, "", genChunkText(r))
			return oracle.BatchCall{Fn: "extract.chunk_neighbours", Args: map[string]any{"limit": limit, "chunks": chunks,
					"before": before, "after": after}},
				func(t testing.TB, py oracle.Result) (string, string) {
					x := &Extractor{Settings: Settings{ChunkContextTokens: limit, Tokens: enc}}
					out := []any{}
					for _, n := range x.chunkNeighbours(chunks, before, after) {
						out = append(out, []any{n[0], n[1]})
					}
					return pyAnswer(t, py), dumps(t, out)
				}
		}},
		{"CoerceFactResponse", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			var v any
			switch r.IntN(4) {
			case 0:
				v = om("facts", genValue(r, 1), "x", genScalar(r))
			case 1:
				l := []any{}
				for range r.IntN(3) {
					l = append(l, pick[any](r, om("what", "a"), om(), genScalar(r)))
				}
				v = l
			default:
				v = genValue(r, 0)
			}
			text := dumpsNoT(v)
			return oracle.BatchCall{Fn: "retain.coerce_fact_response", Args: map[string]any{"response": json.RawMessage(text)}},
				func(t testing.TB, py oracle.Result) (string, string) {
					got := CoerceFactResponse(loads(t, []byte(text)))
					if got == nil {
						return pyAnswer(t, py), "null"
					}
					return pyAnswer(t, py), dumps(t, got)
				}
		}},
		{"CoerceEntityStrings", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			text := dumpsNoT(genEntities(r))
			return oracle.BatchCall{Fn: "retain.coerce_entity_strings", Args: map[string]any{"value": json.RawMessage(text)}},
				func(t testing.TB, py oracle.Result) (string, string) {
					return pyAnswer(t, py), dumps(t, CoerceEntityStrings(loads(t, []byte(text))))
				}
		}},
		{"InferTemporalDate", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			text, ed := genText(r)+" "+genText(r), genDate(r, true)
			return oracle.BatchCall{Fn: "retain.infer_temporal_date", Args: map[string]any{"fact_text": text, "event_date": ed.arg}},
				func(t testing.TB, py oracle.Result) (string, string) {
					s, err := InferTemporalDate(text, ed.z)
					if err != nil {
						return pyAnswer(t, py), errText(err)
					}
					if s == nil {
						return pyAnswer(t, py), "null"
					}
					return pyAnswer(t, py), dumps(t, *s)
				}
		}},
		{"ParseDatetime", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			s := genISOString(r)
			spec, tz := genTZ(r)
			return oracle.BatchCall{Fn: "retain.parse_datetime", Args: map[string]any{"date_str": s, "default_tz": spec}},
				func(t testing.TB, py oracle.Result) (string, string) {
					if py.Err != nil {
						return pyAnswer(t, py), ""
					}
					return isoOf(t, py.Raw), zIso(ParseDatetime(s, tz))
				}
		}},
		{"ParseDatetimeFlexible", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			spec, tz := genTZ(r)
			args := map[string]any{"default_tz": spec}
			var in any
			if r.IntN(3) == 0 {
				d := genDate(r, false)
				args["dt"] = d.arg
				in = *d.z
			} else {
				s := pick(r, genISOString(r), genWall(r).Isoformat()+pick(r, "Z", "", "+05:30", "ZZ"))
				args["value"] = s
				in = s
			}
			return oracle.BatchCall{Fn: "retain.parse_datetime_flexible", Args: args},
				func(t testing.TB, py oracle.Result) (string, string) {
					z, err := ParseDatetimeFlexible(in, tz)
					if py.Err != nil || err != nil {
						got := "ok"
						if err != nil {
							got = errText(err)
						}
						return pyAnswer(t, py), got
					}
					return isoOf(t, py.Raw), z.Isoformat()
				}
		}},
		{"AddTemporalOffsets", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			n := r.IntN(30)
			if r.IntN(500) == 0 {
				n = r.IntN(3000)
			}
			var fargs []any
			facts := make([]ExtractedFact, n)
			for i := range n {
				fa := map[string]any{}
				for j, p := range []**pyiso.Zoned{&facts[i].OccurredStart, &facts[i].OccurredEnd, &facts[i].MentionedAt} {
					if r.IntN(3) == 0 {
						continue
					}
					d := genDate(r, false)
					if r.IntN(2) == 0 {
						fa[[]string{"occurred_start", "occurred_end", "mentioned_at"}[j]] = map[string]any{"$datetime": d.arg}
					} else {
						fa[[]string{"occurred_start", "occurred_end", "mentioned_at"}[j]] = map[string]any{"$datetime": d.arg}
					}
					*p = d.z
				}
				fargs = append(fargs, fa)
			}
			if fargs == nil {
				fargs = []any{}
			}
			return oracle.BatchCall{Fn: "retain.add_temporal_offsets", Args: map[string]any{"facts": fargs}},
				func(t testing.TB, py oracle.Result) (string, string) {
					err := AddTemporalOffsets(facts)
					if py.Err != nil || err != nil {
						got := "ok"
						if err != nil {
							got = errText(err)
						}
						return pyAnswer(t, py), got
					}
					var rows []map[string]json.RawMessage
					if e := json.Unmarshal(py.Raw, &rows); e != nil {
						t.Fatal(e)
					}
					var want, got []string
					for i, row := range rows {
						f := facts[i]
						want = append(want, isoOf(t, row["occurred_start"]), isoOf(t, row["occurred_end"]), isoOf(t, row["mentioned_at"]))
						got = append(got, zIso(f.OccurredStart), zIso(f.OccurredEnd), zIso(f.MentionedAt))
					}
					return strings.Join(want, ","), strings.Join(got, ",")
				}
		}},
		{"ConvertCausalRelations", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			var rels []CausalRelation
			var rargs []any
			for range r.IntN(5) {
				c := CausalRelation{RelationType: pick(r, "caused_by", "causes", "x"), TargetFactIndex: r.IntN(10) - 3}
				rels = append(rels, c)
				rargs = append(rargs, map[string]any{"relation_type": c.RelationType, "target_fact_index": c.TargetFactIndex})
			}
			if rargs == nil {
				rargs = []any{}
			}
			start, size := r.IntN(20), r.IntN(6)
			return oracle.BatchCall{Fn: "retain.convert_causal_relations", Args: map[string]any{"relations": rargs, "start": start, "size": size}},
				func(t testing.TB, py oracle.Result) (string, string) {
					l := []any{}
					for _, c := range ConvertCausalRelations(rels, start, size) {
						l = append(l, om("relation_type", c.RelationType, "target_fact_index", int64(c.TargetFactIndex)))
					}
					return pyAnswer(t, py), dumps(t, l)
				}
		}},
		{"AttachmentIDsFor", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			nums := genAttach(r)
			if _, ok := nums.([]any); !ok {
				nums = []any{}
			}
			var clean []any
			for _, n := range nums.([]any) {
				switch x := n.(type) {
				case bool:
					clean = append(clean, int64(boolInt(x)))
				case int64, *big.Int:
					clean = append(clean, x)
				}
			}
			if clean == nil {
				clean = []any{}
			}
			text := genChunkText(r)
			return oracle.BatchCall{Fn: "extract.attachment_ids_for", Args: map[string]any{"from_attachments": json.RawMessage(dumpsNoT(clean)), "chunk_text": text}},
				func(t testing.TB, py oracle.Result) (string, string) {
					return pyAnswer(t, py), dumps(t, strs(AttachmentIDsFor(clean, text)))
				}
		}},
		{"ParseFacts", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			call, pc := genParseCase(r)
			return call, func(t testing.TB, py oracle.Result) (string, string) { return pyAnswer(t, py), localParse(t, pc) }
		}},
		{"Assemble", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			call, ac := genAssemble(r, false)
			return call, func(t testing.TB, py oracle.Result) (string, string) { return pyAnswer(t, py), localAssemble(t, ac) }
		}},
		{"ExtractChunks", func(r *rand.Rand) (oracle.BatchCall, func(testing.TB, oracle.Result) (string, string)) {
			call, ac := genAssemble(r, true)
			return call, func(t testing.TB, py oracle.Result) (string, string) {
				if py.Err != nil {
					return pyAnswer(t, py), "python error"
				}
				return pyAnswer(t, py), localChunks(t, ac, py.Raw)
			}
		}},
	}
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets() {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			const batch = 20000
			mismatches := 0
			for done := 0; done < n; done += batch {
				m := min(batch, n-done)
				calls := make([]oracle.BatchCall, m)
				checks := make([]func(testing.TB, oracle.Result) (string, string), m)
				for i := range m {
					calls[i], checks[i] = tg.gen(r)
				}
				res, err := pool.CallMany(context.Background(), calls, 200)
				if err != nil {
					t.Fatal(err)
				}
				for i, py := range res {
					want, got := checks[i](t, py)
					if want != got {
						mismatches++
						if mismatches <= 10 {
							a, _ := json.Marshal(calls[i].Args)
							t.Errorf("case %d %.1500s\npython %.1500s\n    go %.1500s", done+i, a, want, got)
						}
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches", tg.name, n, mismatches)
		})
	}
}
