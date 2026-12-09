//go:build oracle

package entities

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type ocase struct {
	label string
	args  any
	want  func() any
	// errClass is the class Python must raise; want is ignored then.
	errClass string
}

type target struct {
	fn  string
	gen func(r *rand.Rand) ocase
}

func targets() []target {
	return []target{
		{"retain.normalize_entity_name", genNormalize},
		{"retain.store_entity_names", genStoreNames},
		{"retain.prepare_entities_for_resolution", genPrepare},
		{"retain.trigram_set_similarity", genTrigramSim},
		{"retain.tokens_match", genTokensMatch},
		{"retain.numbers_in", genNumbersIn},
		{"retain.tokens_are_compatible", genTokensCompatible},
		{"retain.find_intrabatch_similar_pairs", genIntrabatchPairs},
		{"retain.cluster_new_entity_names", genCluster},
		{"retain.resolve_from_candidates", genResolve},
	}
}

func TestOracle(t *testing.T) {
	for _, tg := range targets() {
		t.Run(tg.fn, func(t *testing.T) { runTarget(t, tg) })
	}
}

func runTarget(t *testing.T, tg target) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	const chunk = 50_000
	mismatches, labels := 0, map[string]int{}
	for lo := 0; lo < n; lo += chunk {
		m := min(chunk, n-lo)
		cases := make([]ocase, m)
		calls := make([]oracle.BatchCall, m)
		for i := range m {
			cases[i] = tg.gen(r)
			calls[i] = oracle.BatchCall{Fn: tg.fn, Args: cases[i].args}
		}
		res, err := pool.CallMany(context.Background(), calls, 200)
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		for i, got := range res {
			c := cases[i]
			labels[c.label]++
			if msg := check(c, got); msg != "" {
				mismatches++
				if mismatches <= 20 {
					a, _ := json.Marshal(c.args)
					t.Errorf("case %d %s(%.1500s): %s", lo+i, c.label, a, msg)
				}
			}
		}
	}
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, labels[k])
	}
	t.Logf("target %s: %d cases, %d mismatches; %s", tg.fn, n, mismatches, strings.Join(parts, " "))
}

func check(c ocase, res oracle.Result) string {
	if res.Err != nil {
		if res.Err.Class == c.errClass {
			return ""
		}
		return fmt.Sprintf("python raised %s: %s", res.Err.Class, res.Err.Msg)
	}
	if c.errClass != "" {
		return fmt.Sprintf("python answered %s, go raised %s", res.Raw, c.errClass)
	}
	got, err := json.Marshal(c.want())
	if err != nil {
		return err.Error()
	}
	if !jsonEqual(got, res.Raw) {
		return fmt.Sprintf("\npython %.2000s\n    go %.2000s", res.Raw, got)
	}
	return ""
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	return equalTree(x, y)
}

func equalTree(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		fx, e1 := strconv.ParseFloat(string(x), 64)
		fy, e2 := strconv.ParseFloat(string(y), 64)
		return e1 == nil && e2 == nil && fx == fy
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equalTree(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !equalTree(v, w) {
				return false
			}
		}
		return true
	}
	return a == b
}

// ---- generators ---------------------------------------------------------------------------

var (
	words = []string{
		"John", "Jane", "Smith", "Smyth", "Alice", "Alicia", "Chen", "Acme", "Corp", "Corporation",
		"Room", "Nick", "Nicolas", "Dr", "Wall", "Waler", "São", "Sao", "Paulo", "İstanbul", "istanbul",
		"STRASSE", "Straße", "ΣΟΦΙΑ", "σοφια", "東京", "Tokyo", "Q3", "earnings", "Boeing", "MAX",
		"GPT", "Wren", "user", "Python", "Berlin", "Bob", "Bobby", "topic:empathy", "use:a", "x",
	}
	numbers = []string{"101", "102", "007", "7", "3.10", "3.1", "4.0", "2024", "٣", "0.0", "12.0.3"}
	seps    = []string{" ", " ", " ", "  ", "-", "_", "\t", "\n", " ", " ", "\x1c", "\u0085", ".", "'", ", ", "　"}
	decor   = []string{"", "", "", "", " 🎵", "!", "  ", "́", "‍👍", " (the)"}
)

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

func randRune(r *rand.Rand) rune {
	switch r.IntN(6) {
	case 0:
		return rune('a' + r.IntN(26))
	case 1:
		return rune('0' + r.IntN(10))
	case 2:
		return pick(r, []rune("İıßΣσςéÉ̇́ǅ \u0085\x1c_-.!' 中文😀Ⅻ½"))
	case 3:
		return rune(0x20 + r.IntN(0x5f))
	case 4:
		return rune(0xa0 + r.IntN(0x2000))
	}
	for {
		c := rune(r.IntN(0x30000))
		if c < 0xd800 || c > 0xdfff {
			return c
		}
	}
}

func genName(r *rand.Rand) string {
	if r.IntN(12) == 0 {
		n := r.IntN(8)
		var b strings.Builder
		for range n {
			b.WriteRune(randRune(r))
		}
		return b.String()
	}
	var b strings.Builder
	n := 1 + r.IntN(3)
	for i := range n {
		if i > 0 {
			b.WriteString(pick(r, seps))
		}
		if r.IntN(5) == 0 {
			b.WriteString(pick(r, numbers))
		} else {
			w := pick(r, words)
			switch r.IntN(6) {
			case 0:
				w = strings.ToUpper(w)
			case 1:
				w = strings.ToLower(w)
			case 2:
				if rs := []rune(w); len(rs) > 2 {
					w = string(rs[:len(rs)-1])
				}
			}
			b.WriteString(w)
		}
	}
	b.WriteString(pick(r, decor))
	if r.IntN(10) == 0 {
		b.WriteString(pick(r, seps))
	}
	return b.String()
}

func genNormalize(r *rand.Rand) ocase {
	name := genName(r)
	if r.IntN(4) == 0 {
		name = pick(r, seps) + name + pick(r, seps) + pick(r, seps)
	}
	return ocase{label: "name", args: map[string]any{"name": name}, want: func() any { return NormalizeName(name) }}
}

func longName(r *rand.Rand) string {
	if r.IntN(25) == 0 {
		n := 500 + r.IntN(30)
		return strings.Repeat("é", n)
	}
	if r.IntN(15) == 0 {
		return pick(r, []string{"", " ", "\n\t", " "})
	}
	return genName(r)
}

func genStoreNames(r *rand.Rand) ocase {
	n := r.IntN(6)
	texts := make([]string, n)
	ents := make([]map[string]any, n)
	for i := range n {
		texts[i] = longName(r)
		if i > 0 && r.IntN(4) == 0 {
			texts[i] = strings.ToUpper(texts[i-1])
		}
		ents[i] = map[string]any{"text": texts[i]}
	}
	return ocase{label: "names", args: map[string]any{"entities": ents}, want: func() any {
		out := StoreEntityNames(texts)
		if out == nil {
			return []string{}
		}
		return out
	}}
}

var isoDates = []string{
	"2024-06-01T00:00:00", "2024-06-01T00:00:00+00:00", "2024-06-03T12:30:00+05:30",
	"2024-05-29T23:59:59.999999-07:00", "2024-06-07T00:00:00", "2023-01-01T00:00:00+00:00",
	"2024-05-25T00:00:00.000001+00:00", "0999-03-07T00:00:00", "9999-12-31T23:59:59+14:00",
	"0001-01-01T00:00:00-11:59", "2024-06-01T00:00:00+00:00:30",
}

func genDate(r *rand.Rand) any {
	switch r.IntN(8) {
	case 0:
		return nil
	case 1:
		return map[string]any{"y": 2024, "mo": 3 + 7*r.IntN(2), "d": 25 + r.IntN(7), "h": r.IntN(4), "fold": r.IntN(2), "tz": "zone:Europe/Berlin"}
	case 2:
		return fmt.Sprintf("2024-06-%02dT%02d:%02d:00%s", 1+r.IntN(10), r.IntN(24), r.IntN(60), pick(r, []string{"", "+00:00", "+02:00", "-05:00"}))
	}
	return pick(r, isoDates)
}

func zonedArg(v any) *pyiso.Zoned {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		d, err := pyiso.FromISOFormat(x)
		if err != nil {
			panic(err)
		}
		return &pyiso.Zoned{DateTime: d}
	case map[string]any:
		get := func(k string, def int) int {
			if v, ok := x[k]; ok {
				return v.(int)
			}
			return def
		}
		z := pyiso.Zoned{DateTime: pyiso.DateTime{Year: get("y", 1), Month: get("mo", 1), Day: get("d", 1), Hour: get("h", 0), Minute: get("mi", 0), Second: get("s", 0), Microsecond: get("us", 0)}, Fold: get("fold", 0)}
		tz, err := pyiso.LoadZone(strings.TrimPrefix(x["tz"].(string), "zone:"))
		if err != nil {
			panic(err)
		}
		z = z.Replace(tz)
		return &z
	}
	panic(fmt.Sprintf("bad date %v", v))
}

func dtOut(z *pyiso.Zoned) any {
	if z == nil {
		return nil
	}
	out := map[string]any{
		"y": z.Year, "mo": z.Month, "d": z.Day, "h": z.Hour, "mi": z.Minute, "s": z.Second, "us": z.Microsecond,
		"utcoffset_s": nil, "tzname": nil, "iso": z.Isoformat(),
	}
	if z.Aware {
		out["utcoffset_s"] = float64(z.OffsetUS) / 1e6
		if z.Zone != nil {
			out["tzname"] = z.Zone.String()
		} else {
			out["tzname"] = z.TZName()
		}
	}
	return out
}

func entityJSON(e Entity) map[string]any {
	return map[string]any{"text": e.Text, "type": e.Type, "resolve": e.Resolve}
}

func entitiesJSON(es []Entity) []any {
	out := make([]any, len(es))
	for i, e := range es {
		out[i] = entityJSON(e)
	}
	return out
}

func genPrepare(r *rand.Rand) ocase {
	n := r.IntN(5)
	unitIDs := make([]string, n)
	dates := make([]any, n)
	zdates := make([]*pyiso.Zoned, n)
	raw := make([][]map[string]any, n)
	perFact := make([][]Entity, n)
	for i := range n {
		unitIDs[i] = fmt.Sprintf("u%d", i)
		dates[i] = genDate(r)
		zdates[i] = zonedArg(dates[i])
		m := r.IntN(5)
		raw[i] = []map[string]any{}
		perFact[i] = []Entity{}
		for j := range m {
			text := longName(r)
			if j > 0 && r.IntN(3) == 0 {
				prev := perFact[i][j-1].Text
				text = pick(r, []string{strings.ToLower(prev), prev + "\n", " " + strings.ReplaceAll(prev, " ", "\t")})
			}
			e := Entity{Text: text, Type: DefaultType, Resolve: true}
			d := map[string]any{"text": text}
			if r.IntN(3) == 0 {
				e.Type = pick(r, []string{"PERSON", "ORG", ""})
				d["type"] = e.Type
			}
			if r.IntN(3) == 0 {
				e.Resolve = r.IntN(2) == 0
				d["resolve"] = e.Resolve
			}
			raw[i] = append(raw[i], d)
			perFact[i] = append(perFact[i], e)
		}
	}
	args := map[string]any{"unit_ids": unitIDs, "sentences": unitIDs, "fact_dates": dates, "llm_entities": raw}
	return ocase{label: fmt.Sprintf("facts%d", n), args: args, want: func() any {
		flat, perUnit, refs := PrepareForResolution(unitIDs, zdates, perFact)
		f := []any{}
		for _, m := range flat {
			f = append(f, map[string]any{"text": m.Text, "type": m.Type, "resolve": m.Resolve,
				"nearby_entities": entitiesJSON(m.Nearby), "event_date": dtOut(m.EventDate)})
		}
		pu := make([]any, len(perUnit))
		for i, es := range perUnit {
			pu[i] = entitiesJSON(es)
		}
		tu := []any{}
		for _, ref := range refs {
			tu = append(tu, []any{ref.UnitID, ref.LocalIdx, dtOut(ref.FactDate)})
		}
		return map[string]any{"flat": f, "per_unit": pu, "entity_to_unit": tu}
	}}
}

func genTrigramSim(r *rand.Rand) ocase {
	a, b := genName(r), genName(r)
	if r.IntN(5) == 0 {
		b = strings.ToUpper(a) + pick(r, decor)
	}
	ta, tb := TrigramSet(a), TrigramSet(b)
	return ocase{label: "names", args: map[string]any{"a": ta.Sorted(), "b": tb.Sorted()}, want: func() any {
		return TrigramSetSimilarity(ta, tb)
	}}
}

func wordPair(r *rand.Rand) (string, string) {
	a := pyfmt.Lower(pick(r, words))
	b := pyfmt.Lower(pick(r, words))
	switch r.IntN(4) {
	case 0:
		b = string([]rune(a)[:len([]rune(a))/2])
	case 1:
		b = a + "s"
	case 2:
		a = genName(r)
	}
	if r.IntN(2) == 0 {
		a, b = b, a
	}
	return a, b
}

func genTokensMatch(r *rand.Rand) ocase {
	a, b := wordPair(r)
	return ocase{label: "words", args: map[string]any{"a": a, "b": b}, want: func() any { return TokensMatch(a, b) }}
}

func genNumbersIn(r *rand.Rand) ocase {
	var b strings.Builder
	for range 1 + r.IntN(4) {
		switch r.IntN(4) {
		case 0:
			b.WriteString(pick(r, numbers))
		case 1:
			b.WriteString(pick(r, []string{".", "..", "0", "00", "1.", ".5", "٠١", "𝟘𝟙"}))
		default:
			b.WriteString(genName(r))
		}
	}
	name := b.String()
	return ocase{label: "name", args: map[string]any{"name": name}, want: func() any {
		ns := NumbersIn(name)
		slices.Sort(ns)
		ns = slices.Compact(ns)
		if ns == nil {
			return []string{}
		}
		return ns
	}}
}

func similarName(r *rand.Rand, base string) string {
	switch r.IntN(6) {
	case 0:
		return strings.ToLower(base)
	case 1:
		return base + pick(r, decor)
	case 2:
		return base + " " + pick(r, words)
	case 3:
		return pick(r, words) + " " + base
	case 4:
		rs := []rune(base)
		if len(rs) > 2 {
			i := r.IntN(len(rs))
			rs[i] = rune('a' + r.IntN(26))
		}
		return string(rs)
	}
	return genName(r)
}

func genTokensCompatible(r *rand.Rand) ocase {
	a := genName(r)
	b := similarName(r, a)
	return ocase{label: "names", args: map[string]any{"a": a, "b": b}, want: func() any { return TokensAreCompatible(a, b) }}
}

func nameBatch(r *rand.Rand, n int) []string {
	names := []string{}
	for len(names) < n {
		if len(names) > 0 && r.IntN(2) == 0 {
			names = append(names, similarName(r, pick(r, names)))
		} else {
			names = append(names, genName(r))
		}
	}
	return names
}

var thresholds = []float64{0.5, 0.5, 0.3, 0.8, 1.0, 0.45, 0.1}

func genIntrabatchPairs(r *rand.Rand) ocase {
	n := r.IntN(12)
	if r.IntN(20) == 0 {
		n = 60 + r.IntN(200)
	}
	names := nameBatch(r, n)
	th := pick(r, thresholds)
	return ocase{label: fmt.Sprintf("n%d", min(n, 20)), args: map[string]any{"names": names, "threshold": th}, want: func() any {
		out := [][]string{}
		for _, p := range FindIntrabatchSimilarPairs(names, th) {
			out = append(out, []string{p.A, p.B})
		}
		return out
	}}
}

// orderedObject is a JSON object whose keys keep the given order.
type orderedObject struct {
	keys []string
	vals []any
}

func (o orderedObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(o.vals[i])
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func genCluster(r *rand.Rand) ocase {
	names := nameBatch(r, 1+r.IntN(10))
	var lowers []string
	rep, count := map[string]string{}, map[string]int{}
	for _, n := range names {
		nl := pyfmt.Lower(n)
		if _, ok := rep[nl]; !ok {
			rep[nl] = n
			lowers = append(lowers, nl)
		}
		count[nl] += 1 + r.IntN(2)
	}
	var pairs []SimilarPair
	rawPairs := [][]string{}
	for range r.IntN(2 * len(names)) {
		a, b := pick(r, names), pick(r, names)
		if r.IntN(10) == 0 {
			b = "unknown"
		}
		if r.IntN(3) == 0 {
			a = strings.ToUpper(a)
		}
		pairs = append(pairs, SimilarPair{A: a, B: b})
		rawPairs = append(rawPairs, []string{a, b})
	}
	repObj, countObj := orderedObject{}, orderedObject{}
	for _, nl := range lowers {
		repObj.keys, repObj.vals = append(repObj.keys, nl), append(repObj.vals, rep[nl])
		countObj.keys, countObj.vals = append(countObj.keys, nl), append(countObj.vals, count[nl])
	}
	args := map[string]any{"rep_by_lower": repObj, "count_by_lower": countObj, "pairs": rawPairs}
	return ocase{label: "batch", args: args, want: func() any { return ClusterNewEntityNames(lowers, rep, count, pairs) }}
}

// ---- resolve_from_candidates ----------------------------------------------------------------

type fakeWriter struct {
	existing map[string]string
	inserted []any
	missing  []any
}

func (w *fakeWriter) BulkInsertEntities(_ context.Context, names []string, dates []*pyiso.Zoned, kinds []string) (map[string]string, error) {
	ds := make([]any, len(dates))
	for i, d := range dates {
		ds[i] = dtOut(d)
	}
	w.inserted = append(w.inserted, map[string]any{"names": names, "dates": ds, "kinds": kinds})
	out := map[string]string{}
	for _, n := range names {
		if _, ok := w.existing[pyfmt.Lower(n)]; !ok {
			out[pyfmt.Lower(n)] = "new:" + n
		}
	}
	return out, nil
}

func (w *fakeWriter) FetchMissingEntityIDs(_ context.Context, names []string) ([]MissingRow, error) {
	w.missing = append(w.missing, names)
	var rows []MissingRow
	for _, n := range names {
		if e, ok := w.existing[pyfmt.Lower(n)]; ok {
			in := n
			rows = append(rows, MissingRow{ID: "old:" + e, CanonicalName: e, NameLower: pyfmt.Lower(n), InputName: &in})
		}
	}
	return rows, nil
}

var labelConfigs = []string{
	`[{"key": "topic", "type": "text"}]`,
	`[{"key": "use", "values": [{"value": "a"}, {"value": "b"}]}]`,
	`{"attributes": [{"key": "topic", "type": "multi-text"}, {"key": "use", "type": "value", "values": [{"value": "a"}]}]}`,
}

func genResolve(r *rand.Rand) ocase {
	pool := nameBatch(r, 2+r.IntN(6))
	if r.IntN(4) == 0 {
		pool = append(pool, "topic:empathy", "use:a", "Topic:Other")
	}
	nm := r.IntN(6)
	mentionTexts := make([]string, nm)
	for i := range nm {
		mentionTexts[i] = pick(r, pool)
		if r.IntN(4) == 0 {
			mentionTexts[i] = similarName(r, mentionTexts[i])
		}
	}
	nearbyRaw := []any{}
	var nearby []Entity
	for _, t := range mentionTexts {
		nearbyRaw = append(nearbyRaw, map[string]any{"text": t})
		nearby = append(nearby, Entity{Text: t})
	}
	if r.IntN(3) == 0 {
		t := pick(r, pool)
		nearbyRaw = append(nearbyRaw, map[string]any{"text": t})
		nearby = append(nearby, Entity{Text: t})
	}
	entRaw := []any{}
	var mentions []Mention
	for _, t := range mentionTexts {
		d := genDate(r)
		e := map[string]any{"text": t, "nearby_entities": nearbyRaw, "event_date": d}
		res := true
		if r.IntN(8) == 0 {
			res = false
			e["resolve"] = false
		}
		entRaw = append(entRaw, e)
		mentions = append(mentions, Mention{Entity: Entity{Text: t, Resolve: res}, Nearby: nearby, EventDate: zonedArg(d)})
	}
	nExisting := 1 + r.IntN(8)
	type ex struct {
		id, name string
	}
	var exist []ex
	for i := range nExisting {
		exist = append(exist, ex{fmt.Sprintf("e%d", i), similarName(r, pick(r, pool))})
	}
	candRaw := orderedObject{}
	cands := map[string][]Candidate{}
	seen := map[string]bool{}
	for _, t := range mentionTexts {
		if seen[t] {
			continue
		}
		seen[t] = true
		var list []any
		for range r.IntN(5) {
			e := pick(r, exist)
			ls := genDate(r)
			var mc any
			var mcv int64
			if r.IntN(4) != 0 {
				mcv = int64(r.IntN(50))
				mc = mcv
			}
			list = append(list, []any{e.id, e.name, map[string]any{}, ls, mc})
			cands[t] = append(cands[t], Candidate{ID: e.id, CanonicalName: e.name, LastSeen: zonedArg(ls), MentionCount: mcv})
		}
		if list == nil {
			list = []any{}
		}
		candRaw.keys, candRaw.vals = append(candRaw.keys, t), append(candRaw.vals, list)
	}
	coocRaw := map[string]any{}
	byEntity := map[string]map[string]bool{}
	for _, e := range exist {
		if r.IntN(2) == 0 {
			continue
		}
		var names []string
		set := map[string]bool{}
		for range 1 + r.IntN(4) {
			n := pyfmt.Lower(pick(r, pool))
			if r.IntN(3) == 0 && len(mentionTexts) > 0 {
				n = pyfmt.Lower(pick(r, mentionTexts))
			}
			names = append(names, n)
			set[n] = true
		}
		coocRaw[e.id] = names
		byEntity[e.id] = set
	}
	args := map[string]any{"entities_data": entRaw, "all_candidates": candRaw, "cooccurrence_map": coocRaw}
	var degrees map[string]int
	if r.IntN(2) == 0 {
		degrees = map[string]int{}
		for range r.IntN(6) {
			n := pyfmt.Lower(pick(r, append(pool, mentionTexts...)))
			degrees[n] = r.IntN(300)
		}
		args["cooccurrence_degrees"] = degrees
	}
	existing := []string{}
	writer := &fakeWriter{existing: map[string]string{}}
	for range r.IntN(3) {
		n := pick(r, pool)
		if r.IntN(2) == 0 && len(mentionTexts) > 0 {
			n = strings.ToUpper(pick(r, mentionTexts))
		}
		existing = append(existing, n)
	}
	for _, n := range existing {
		writer.existing[pyfmt.Lower(n)] = n
	}
	args["existing"] = existing
	opts := Options{MaxCandidates: 200, MergeMinSimilarity: 0.3, IntrabatchMergeSimilarity: 0.5}
	if r.IntN(4) == 0 {
		opts.MaxCandidates = 1 + r.IntN(2)
		args["entity_resolution_max_candidates"] = opts.MaxCandidates
	}
	if r.IntN(4) == 0 {
		opts.MergeMinSimilarity = pick(r, thresholds)
		args["merge_min_similarity"] = opts.MergeMinSimilarity
	}
	if r.IntN(4) == 0 {
		opts.IntrabatchMergeSimilarity = pick(r, thresholds)
		args["intrabatch_merge_similarity"] = opts.IntrabatchMergeSimilarity
	}
	label := "plain"
	if r.IntN(4) == 0 {
		raw := pick(r, labelConfigs)
		var v any
		_ = json.Unmarshal([]byte(raw), &v)
		args["entity_labels"] = v
		pv, err := pyjson.LoadsString(raw)
		if err != nil {
			panic(err)
		}
		cfg, err := entitylabels.Parse(pv)
		if err != nil {
			panic(err)
		}
		opts.Labels = cfg
		opts.LabelsLookup = map[string]bool{}
		if cfg != nil {
			opts.LabelsLookup = cfg.Lookup()
		}
		label = "labels"
	}
	resolved, pending, err := ResolveFromCandidates(context.Background(), writer,
		mentions, cands, CooccurrenceIndex{ByEntity: byEntity, DegreeByName: degrees}, opts)
	c := ocase{label: label, args: args}
	if err != nil {
		switch err.(type) {
		case *RuntimeError:
			c.errClass = "RuntimeError"
		case *pyiso.TypeError:
			c.errClass = "TypeError"
		default:
			c.errClass = err.Error()
		}
		c.label += "-raises"
		return c
	}
	for _, x := range resolved {
		if !strings.HasPrefix(x.EntityID, "new:") && !strings.HasPrefix(x.EntityID, "old:") {
			c.label += "-merged"
			break
		}
	}
	c.want = func() any {
		rs := []any{}
		for _, x := range resolved {
			rs = append(rs, map[string]any{"entity_id": x.EntityID, "canonical_name": x.CanonicalName, "entity_kind": x.EntityKind})
		}
		ps := []any{}
		for _, p := range pending {
			ps = append(ps, map[string]any{"entity_id": p.EntityID, "event_date": dtOut(p.EventDate)})
		}
		ins, mis := writer.inserted, writer.missing
		if ins == nil {
			ins = []any{}
		}
		if mis == nil {
			mis = []any{}
		}
		return map[string]any{"resolved": rs, "pending": ps, "inserted": ins, "missing": mis}
	}
	return c
}

func fuzzBySeed(f *testing.F, fn string) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	var tg target
	for _, x := range targets() {
		if x.fn == fn {
			tg = x
		}
	}
	for s := range uint64(8) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		c := tg.gen(rand.New(rand.NewPCG(seed, seed)))
		res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{{Fn: tg.fn, Args: c.args}})
		if err != nil {
			t.Fatal(err)
		}
		if msg := check(c, res[0]); msg != "" {
			a, _ := json.Marshal(c.args)
			t.Errorf("%s(%.1500s): %s", fn, a, msg)
		}
	})
}

func FuzzDiffNormalizeEntityName(f *testing.F) { fuzzBySeed(f, "retain.normalize_entity_name") }
func FuzzDiffPrepareEntitiesForResolution(f *testing.F) {
	fuzzBySeed(f, "retain.prepare_entities_for_resolution")
}
func FuzzDiffTrigramSetSimilarity(f *testing.F) { fuzzBySeed(f, "retain.trigram_set_similarity") }
func FuzzDiffTokensAreCompatible(f *testing.F)  { fuzzBySeed(f, "retain.tokens_are_compatible") }
func FuzzDiffFindIntrabatchSimilarPairs(f *testing.F) {
	fuzzBySeed(f, "retain.find_intrabatch_similar_pairs")
}
func FuzzDiffClusterNewEntityNames(f *testing.F) { fuzzBySeed(f, "retain.cluster_new_entity_names") }
func FuzzDiffResolveFromCandidates(f *testing.F) { fuzzBySeed(f, "retain.resolve_from_candidates") }
