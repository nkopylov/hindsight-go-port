package dump

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b(mm|kp|kf)-([0-9a-f]{32})\b`)

func dashed(hex32 string) string {
	return hex32[:8] + "-" + hex32[8:12] + "-" + hex32[12:16] + "-" + hex32[16:20] + "-" + hex32[20:]
}

func undashed(u string) string { return strings.ReplaceAll(u, "-", "") }

// permuter rewrites a snapshot: every live UUID (also as mm-/kp-/kf-<hex32> and as the 16-hex bank
// prefix of index names) through one random permutation of the UUID set, every time shifted by a
// constant, history identity ids renumbered, rows shuffled.
type permuter struct {
	rng   *rand.Rand
	ids   map[string]string // uuid → uuid
	shift time.Duration
}

func collectUUIDs(snap *snapshot) []string {
	set := map[string]bool{}
	var walk func(v any)
	str := func(s string) {
		for _, m := range uuidPattern.FindAllStringSubmatch(s, -1) {
			if m[2] != "" {
				set[dashed(m[2])] = true
			} else {
				set[m[0]] = true
			}
		}
	}
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			str(x)
		case []*string:
			for _, e := range x {
				if e != nil {
					str(*e)
				}
			}
		case jsonValue:
			walk(x.v)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				str(k)
				walk(e)
			}
		}
	}
	for _, t := range snap.tables {
		for _, rw := range t.rows {
			for _, v := range rw {
				walk(v)
			}
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func newPermuter(rng *rand.Rand, snap *snapshot) *permuter {
	ids := collectUUIDs(snap)
	perm := slices.Clone(ids)
	rng.Shuffle(len(perm), func(i, j int) { perm[i], perm[j] = perm[j], perm[i] })
	p := &permuter{rng: rng, ids: map[string]string{}}
	for i, u := range ids {
		p.ids[u] = perm[i]
	}
	// any offset of up to ±10 years with microsecond resolution
	p.shift = time.Duration(rng.Int64N(2*10*365*86400*1e6)-10*365*86400*1e6) * time.Microsecond
	return p
}

func (p *permuter) str(s string) string {
	s = bankIndexPattern.ReplaceAllStringFunc(s, func(m string) string {
		sub := bankIndexPattern.FindStringSubmatch(m)
		for u, v := range p.ids {
			if strings.HasPrefix(undashed(u), sub[2]) {
				return "idx_mu_emb_" + sub[1] + "_" + undashed(v)[:16]
			}
		}
		panic("bank index without bank: " + m)
	})
	return uuidPattern.ReplaceAllStringFunc(s, func(m string) string {
		if sub := uuidPattern.FindStringSubmatch(m); sub[2] != "" {
			return sub[1] + "-" + undashed(p.ids[dashed(sub[2])])
		}
		return p.ids[m]
	})
}

func (p *permuter) json(v any) any {
	switch x := v.(type) {
	case string:
		if t, ok := ParseISOTime(x); ok {
			return t.Add(p.shift).UTC().Format(time.RFC3339Nano)
		}
		return p.str(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = p.json(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[p.str(k)] = p.json(e)
		}
		return out
	}
	return v
}

func (p *permuter) value(v any) any {
	switch x := v.(type) {
	case string:
		return p.str(x)
	case time.Time:
		return x.Add(p.shift)
	case jsonValue:
		return jsonValue{p.json(x.v)}
	case []*string:
		out := make([]*string, len(x))
		for i, e := range x {
			if e != nil {
				s := p.str(*e)
				out[i] = &s
			}
		}
		return out
	}
	return v
}

func (p *permuter) snapshot(snap *snapshot) *snapshot {
	out := &snapshot{present: snap.present, tables: map[string]*table{}, vectors: maps.Clone(snap.vectors)}
	for _, name := range slices.Sorted(maps.Keys(snap.tables)) { // fixed rng consumption order
		t := snap.tables[name]
		nt := &table{name: t.name, pol: t.pol, cols: t.cols, rows: make([]row, len(t.rows))}
		base := p.rng.Int64N(1 << 40)
		hist := p.rng.Perm(len(t.rows))
		for i, rw := range t.rows {
			nr := make(row, len(rw))
			for k, v := range rw {
				nr[k] = p.value(v)
			}
			if _, ok := rw["id"].(int64); ok && slices.ContainsFunc(historyTables, func(h struct{ table, parent string }) bool { return h.table == name }) {
				nr["id"] = base + int64(hist[i])
			}
			nt.rows[i] = nr
		}
		p.rng.Shuffle(len(nt.rows), func(i, j int) { nt.rows[i], nt.rows[j] = nt.rows[j], nt.rows[i] })
		out.tables[name] = nt
	}
	return out
}

// identity copies a snapshot unchanged (canonicalize labels history rows in place).
func identity(snap *snapshot) *snapshot {
	out := &snapshot{present: snap.present, tables: map[string]*table{}, vectors: maps.Clone(snap.vectors)}
	for name, t := range snap.tables {
		nt := &table{name: t.name, pol: t.pol, cols: t.cols}
		for _, rw := range t.rows {
			nt.rows = append(nt.rows, maps.Clone(rw))
		}
		out.tables[name] = nt
	}
	return out
}

func rowsWhere(t *table, col, val string) []row {
	var out []row
	for _, rw := range t.rows {
		if rw[col] == val {
			out = append(out, rw)
		}
	}
	return out
}

// fixtureVariants returns the fixture with an interchangeable pair referenced by links (its labels
// can swap between runs) and the fixture without any interchangeable rows.
func fixtureVariants(t *testing.T, snap *snapshot) (withGroups, noGroups *snapshot) {
	t.Helper()
	withGroups = identity(snap)
	mu := withGroups.tables["memory_units"]
	twins := rowsWhere(mu, "text", "Twin fact")
	obs := rowsWhere(mu, "text", "Anna lives in Berlin")
	links := withGroups.tables["memory_links"]
	if len(twins) != 2 || len(obs) != 1 || len(links.rows) == 0 {
		t.Fatalf("fixture changed: %d twins, %d observations, %d links", len(twins), len(obs), len(links.rows))
	}
	link := func(from, to row, w float64) row {
		l := maps.Clone(links.rows[0])
		l["from_unit_id"], l["to_unit_id"], l["weight"], l["entity_id"], l["link_type"] = from["id"], to["id"], w, nil, "semantic"
		return l
	}
	links.rows = append(links.rows, link(obs[0], twins[0], 0.25), link(obs[0], twins[1], 0.75), link(twins[0], twins[1], 0.5))

	noGroups = identity(snap)
	mu = noGroups.tables["memory_units"]
	gone := rowsWhere(mu, "text", "Twin fact")[1]["id"]
	mu.rows = slices.DeleteFunc(mu.rows, func(rw row) bool { return rw["id"] == gone })
	return withGroups, noGroups
}

// TestDumpInvariance is H4 (14 §12): 1000 random permutations of all UUIDs plus a constant time shift
// (T0 shifted with it) and shuffled fetch order give an empty hsdump diff, and byte-identical output
// for the fixture without interchangeable rows.
func TestDumpInvariance(t *testing.T) {
	cfg := repoConfig(t)
	conn := newDB(t)
	loadFixture(t, conn)
	o := Options{Schema: "public", T0: testT0, Config: cfg}
	snap, err := read(context.Background(), conn, o)
	if err != nil {
		t.Fatal(err)
	}
	withGroups, noGroups := fixtureVariants(t, snap)
	rng := rand.New(rand.NewPCG(20261204, 7))
	const runs = 1000
	for _, v := range []struct {
		name  string
		snap  *snapshot
		bytes bool
	}{{"with-groups", withGroups, false}, {"no-groups", noGroups, true}} {
		t.Run(v.name, func(t *testing.T) {
			base, err := canonicalize(o, identity(v.snap))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(base.Groups) > 0; got == v.bytes {
				t.Fatalf("groups %v", base.Groups)
			}
			byteDiffs, relabelled := 0, 0
			for i := range runs {
				p := newPermuter(rng, v.snap)
				po := o
				po.T0 = testT0.Add(p.shift)
				res, err := canonicalize(po, p.snapshot(v.snap))
				if err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(base.Labels, res.Labels) {
					relabelled++
				}
				if i%100 == 0 {
					res = roundTrip(t, res)
				}
				rep, err := Diff(base, res, cfg)
				if err != nil {
					t.Fatal(err)
				}
				if !rep.Empty() {
					t.Fatalf("run %d (shift %v): diff not empty:\n%s", i, p.shift, rep)
				}
				same := maps.EqualFunc(base.Tables, res.Tables, slices.Equal) && fmt.Sprint(base.Groups) == fmt.Sprint(res.Groups)
				if !same {
					byteDiffs++
					if v.bytes {
						t.Fatalf("run %d (shift %v): output not byte-identical", i, p.shift)
					}
				}
			}
			if relabelled < runs*99/100 {
				t.Errorf("only %d of %d runs moved live ids to other labels", relabelled, runs)
			}
			if !v.bytes && byteDiffs == 0 {
				t.Error("interchangeable labels never swapped: the group comparison was not exercised")
			}
			t.Logf("%d runs, %d byte-different but equal under diff", runs, byteDiffs)

			// a real change is not hidden by the permutation machinery
			p := newPermuter(rng, v.snap)
			changed := p.snapshot(v.snap)
			rowsWhere(changed.tables["memory_units"], "text", "Anna likes tea")[0]["text"] = "Anna likes coffee"
			po := o
			po.T0 = testT0.Add(p.shift)
			res, err := canonicalize(po, changed)
			if err != nil {
				t.Fatal(err)
			}
			if rep, _ := Diff(base, res, cfg); rep.Empty() {
				t.Error("changed text not reported")
			}
		})
	}
}

func roundTrip(t *testing.T, r *Result) *Result {
	t.Helper()
	dir := t.TempDir()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	out, err := LoadResult(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !out.T0.Equal(r.T0) || !maps.EqualFunc(out.Tables, r.Tables, slices.Equal) || fmt.Sprint(out.Groups) != fmt.Sprint(r.Groups) ||
		!maps.Equal(out.Labels, r.Labels) || !maps.Equal(out.Policies, r.Policies) || len(out.Vectors) != len(r.Vectors) {
		t.Fatal("LoadResult does not give back what Write stored")
	}
	for k, v := range r.Vectors {
		if !slices.Equal(out.Vectors[k], v) {
			t.Fatalf("vector %s changed in the round trip", k)
		}
	}
	return out
}

// result builds a dump for differ tests: every table exact unless set in pol.
func result(tables map[string][]string, pol map[string]Policy, groups ...[]string) *Result {
	r := &Result{Schema: "public", T0: testT0, Policies: map[string]Policy{}, Tables: tables, Groups: groups, Vectors: map[string][]float32{}}
	for name := range tables {
		r.Policies[name] = Exact
	}
	maps.Copy(r.Policies, pol)
	return r
}

func diffText(t *testing.T, a, b *Result) string {
	t.Helper()
	rep, err := Diff(a, b, repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return rep.String()
}

func TestDiffFloatTol(t *testing.T) {
	line := func(w string) string {
		return `{"from_unit_id":"MU1","link_type":"semantic","to_unit_id":"MU2","weight":` + w + `}`
	}
	links := func(w string) *Result { return result(map[string][]string{"memory_links": {line(w)}}, nil) }
	if d := diffText(t, links("0.873456789012345"), links("0.8734567890123451")); d != "" {
		t.Errorf("1 ULP on a float_tol column reported:\n%s", d)
	}
	temporal := func(w string) *Result {
		return result(map[string][]string{"memory_links": {strings.Replace(line(w), "semantic", "temporal", 1)}}, nil)
	}
	if d := diffText(t, temporal("0.873456789012345"), temporal("0.87345678901")); !strings.Contains(d, "weight: A 0.873456789012345, B 0.87345678901") {
		t.Errorf("weight change not reported:\n%s", d)
	}
	if d := diffText(t, links("1"), links("null")); d == "" {
		t.Error("NULL vs number not reported")
	}
	// a column not listed in float_tol is exact
	mu := func(v string) *Result {
		return result(map[string][]string{"memory_units": {`{"id":"MU1","proof_count":` + v + `}`}}, nil)
	}
	if d := diffText(t, mu("0.1"), mu("0.10000000000000002")); !strings.Contains(d, "proof_count") {
		t.Errorf("1 ULP on an exact column not reported:\n%s", d)
	}
}

func TestDiffVectorComponents(t *testing.T) {
	va, vb := make([]float32, 16), make([]float32, 16)
	for i := range va {
		va[i], vb[i] = float32(i)/10, float32(i)/10
	}
	for _, i := range []int{1, 3, 4, 5, 6, 8, 9, 11, 12, 15} {
		vb[i] += 0.5
	}
	da, db := VectorDigest(va), VectorDigest(vb)
	a := result(map[string][]string{"memory_units": {`{"embedding":"` + da + `","id":"MU1","text":"x"}`}}, nil)
	b := result(map[string][]string{"memory_units": {`{"embedding":"` + db + `","id":"MU1","text":"x"}`}}, nil)
	a.Vectors[da], b.Vectors[db] = va, vb
	want := "first differing components: [1] 0.1 != 0.6, [3] 0.3 != 0.8, [4] 0.4 != 0.9, [5] 0.5 != 1, " +
		"[6] 0.6 != 1.1, [8] 0.8 != 1.3, [9] 0.9 != 1.4, [11] 1.1 != 1.6\n"
	if d := diffText(t, a, b); !strings.HasSuffix(d, want) || !strings.Contains(d, "memory_units: 1 changed, 0 only in A, 0 only in B") {
		t.Errorf("got:\n%s\nwant suffix:\n%s", d, want)
	}
}

func TestDiffDrainedEmpty(t *testing.T) {
	q := map[string]Policy{"graph_maintenance_queue": DrainedEmpty}
	empty := result(map[string][]string{"graph_maintenance_queue": nil}, q)
	full := result(map[string][]string{"graph_maintenance_queue": {`{"bank_id":"a"}`}}, q)
	if d := diffText(t, empty, empty); d != "" {
		t.Errorf("empty queues reported:\n%s", d)
	}
	if d := diffText(t, full, full); !strings.Contains(d, "not drained in A") || !strings.Contains(d, "not drained in B") {
		t.Errorf("equal but non-empty queues must be reported:\n%s", d)
	}
}

func TestDiffGroups(t *testing.T) {
	units := []string{`{"id":"MU1","text":"a"}`, `{"id":"MU2","text":"twin"}`, `{"id":"MU3","text":"twin"}`}
	a := result(map[string][]string{
		"memory_units": units,
		"memory_links": {`{"from_unit_id":"MU1","to_unit_id":"MU2","weight":0.25}`, `{"from_unit_id":"MU1","to_unit_id":"MU3","weight":0.75}`},
		"chunks":       {`{"chunk_id":"b_retain_MU2_0"}`, `{"chunk_id":"b_retain_MU21_0"}`},
	}, nil, []string{"MU2", "MU3"})
	b := result(map[string][]string{
		"memory_units": units,
		"memory_links": {`{"from_unit_id":"MU1","to_unit_id":"MU2","weight":0.75}`, `{"from_unit_id":"MU1","to_unit_id":"MU3","weight":0.25}`},
		"chunks":       {`{"chunk_id":"b_retain_MU3_0"}`, `{"chunk_id":"b_retain_MU21_0"}`},
	}, nil, []string{"MU3", "MU2"})
	if d := diffText(t, a, b); d != "" {
		t.Errorf("swapped interchangeable labels reported:\n%s", d)
	}
	// the same swap without the group is a difference, and so is a label that only looks like a member
	b.Groups = nil
	if d := diffText(t, a, b); !strings.Contains(d, "groups: A [~(MU2,MU3)], B []") || !strings.Contains(d, "memory_links: 2 changed") {
		t.Errorf("swap without group:\n%s", d)
	}
	b.Groups = [][]string{{"MU2", "MU3"}}
	b.Tables["chunks"] = []string{`{"chunk_id":"b_retain_MU3_0"}`, `{"chunk_id":"b_retain_MU31_0"}`}
	if d := diffText(t, a, b); !strings.Contains(d, "chunks: 0 changed, 1 only in A, 1 only in B") {
		t.Errorf("MU21 vs MU31 must differ:\n%s", d)
	}
}

func TestDiffMultisetAndPresence(t *testing.T) {
	m := map[string]Policy{"llm_requests": Multiset}
	r := `{"bank_id":"a","input_tokens":1}`
	two := result(map[string][]string{"llm_requests": {r, r}}, m)
	one := result(map[string][]string{"llm_requests": {r}}, m)
	if d := diffText(t, two, one); !strings.Contains(d, "llm_requests: 0 changed, 1 only in A, 0 only in B") {
		t.Errorf("duplicate count:\n%s", d)
	}
	excl := result(map[string][]string{"llm_requests": {r}}, map[string]Policy{"llm_requests": Excluded})
	if d := diffText(t, one, excl); !strings.Contains(d, `llm_requests: policy A "multiset", B "excluded"`) {
		t.Errorf("policy change:\n%s", d)
	}
	none := result(map[string][]string{}, m)
	if d := diffText(t, one, none); !strings.Contains(d, "llm_requests: dumped only in A") {
		t.Errorf("missing table:\n%s", d)
	}
	if d := diffText(t, result(map[string][]string{"banks": {`{"x":1}`}}, nil), result(map[string][]string{"banks": {`{"y":2}`}}, nil)); !strings.Contains(d, "1 only in A, 1 only in B") {
		t.Errorf("unrelated rows must not be paired:\n%s", d)
	}
}

// TestDiffSemanticDV9 is the P2-DV-9 rule: semantic weights within 1e-5, a one-sided semantic pair
// accepted only within 1e-5 of 0.7; other link types keep the 1e-12 tolerance.
func TestDiffSemanticDV9(t *testing.T) {
	link := func(typ, to, w string) string {
		return `{"from_unit_id":"MU1","link_type":"` + typ + `","to_unit_id":"` + to + `","weight":` + w + `}`
	}
	links := func(l ...string) *Result { return result(map[string][]string{"memory_links": l}, nil) }
	if d := diffText(t, links(link("semantic", "MU2", "0.9634144902229309")), links(link("semantic", "MU2", "0.9634146341463415"))); d != "" {
		t.Errorf("float32 weight difference reported:\n%s", d)
	}
	if d := diffText(t, links(link("semantic", "MU2", "0.96341")), links(link("semantic", "MU2", "0.96343"))); !strings.Contains(d, "1 changed") {
		t.Errorf("semantic weight 2e-5 apart not reported:\n%s", d)
	}
	if d := diffText(t, links(link("temporal", "MU2", "0.9634144902229309")), links(link("temporal", "MU2", "0.9634146341463415"))); !strings.Contains(d, "1 changed") {
		t.Errorf("temporal weight 1.4e-7 apart not reported:\n%s", d)
	}
	base := link("semantic", "MU2", "0.9")
	if d := diffText(t, links(base, link("semantic", "MU3", "0.700004")), links(base)); d != "" {
		t.Errorf("one-sided pair at the threshold reported:\n%s", d)
	}
	if d := diffText(t, links(base), links(base, link("semantic", "MU3", "0.69999"))); d != "" {
		t.Errorf("one-sided pair at the threshold (B) reported:\n%s", d)
	}
	if d := diffText(t, links(base, link("semantic", "MU3", "0.70002")), links(base)); !strings.Contains(d, "1 only in A") {
		t.Errorf("one-sided pair off the threshold not reported:\n%s", d)
	}
	if d := diffText(t, links(base, link("temporal", "MU3", "0.7")), links(base)); !strings.Contains(d, "1 only in A") {
		t.Errorf("one-sided temporal pair at 0.7 not reported:\n%s", d)
	}
}

func TestDiffExcludeRows(t *testing.T) {
	m := map[string]Policy{"llm_requests": Multiset}
	r := `{"bank_id":"a","scope":"fact_extraction"}`
	v := `{"bank_id":null,"scope":"verification"}`
	with := result(map[string][]string{"llm_requests": {r, v}}, m)
	without := result(map[string][]string{"llm_requests": {r}}, m)
	if d := diffText(t, with, without); d != "" {
		t.Errorf("excluded verification row reported:\n%s", d)
	}
	other := result(map[string][]string{"llm_requests": {r, `{"bank_id":null,"scope":"consolidation"}`}}, m)
	if d := diffText(t, other, without); !strings.Contains(d, "1 only in A") {
		t.Errorf("row not listed in exclude_rows dropped:\n%s", d)
	}
}

func TestDiffSumRows(t *testing.T) {
	m := map[string]Policy{"llm_requests": Multiset}
	embc := func(bank string, n, count int) string {
		return fmt.Sprintf(`{"bank_id":%q,"cached_tokens":null,"input_tokens":%d,"llm_info":%d,"model":"e","operation":"retain","output_tokens":null,"provider":"openai","scope":"embedding_document","status":"success","thoughts_tokens":null}`, bank, n, count)
	}
	emb := func(bank string, n int) string { return embc(bank, n, 1) }
	chat := func(n int) string {
		return fmt.Sprintf(`{"bank_id":"a","cached_tokens":null,"input_tokens":%d,"llm_info":null,"model":"m","operation":"retain","output_tokens":5,"provider":"mock","scope":"retain_extract_facts","status":"success","thoughts_tokens":null}`, n)
	}
	rows := func(l ...string) *Result { return result(map[string][]string{"llm_requests": l}, m) }
	coalesced := rows(embc("a", 359, 2), chat(10), chat(10))
	if d := diffText(t, coalesced, rows(emb("a", 177), emb("a", 182), chat(10), chat(10))); d != "" {
		t.Errorf("embedding rows with equal sums reported:\n%s", d)
	}
	if d := diffText(t, coalesced, rows(emb("a", 177), emb("a", 183), chat(10), chat(10))); !strings.Contains(d, "1 changed") {
		t.Errorf("different embedding sum not reported:\n%s", d)
	}
	if d := diffText(t, coalesced, rows(emb("a", 177), emb("b", 182), chat(10), chat(10))); !strings.Contains(d, "only in B") {
		t.Errorf("sums of another bank merged:\n%s", d)
	}
	if d := diffText(t, coalesced, rows(embc("a", 359, 2), chat(10))); !strings.Contains(d, "1 only in A") {
		t.Errorf("non-embedding rows summed:\n%s", d)
	}
	if d := diffText(t, rows(chat(10), chat(10)), rows(chat(20))); !strings.Contains(d, "only in A") {
		t.Errorf("non-embedding rows summed:\n%s", d)
	}
	if d := diffText(t, rows(embc("a", 359, 4)), rows(embc("a", 177, 2), embc("a", 182, 1))); !strings.Contains(d, "1 changed") {
		t.Errorf("different input_count sum not reported:\n%s", d)
	}
	if d := diffText(t, rows(embc("a", 359, 3)), rows(embc("a", 177, 2), embc("a", 182, 1))); d != "" {
		t.Errorf("equal input_count sums reported:\n%s", d)
	}
}

func TestDiffColumnMissingFromOldDump(t *testing.T) {
	m := map[string]Policy{"llm_requests": Multiset}
	old := `{"bank_id":"a","cached_tokens":null,"input_tokens":359,"model":"e","operation":"retain","output_tokens":null,"provider":"openai","scope":"embedding_document","status":"success","thoughts_tokens":null}`
	cur := func(n int) string {
		return fmt.Sprintf(`{"bank_id":"a","cached_tokens":null,"input_tokens":%d,"llm_info":3,"model":"e","operation":"retain","output_tokens":null,"provider":"openai","scope":"embedding_document","status":"success","thoughts_tokens":null}`, n)
	}
	for _, c := range []struct {
		a, b *Result
	}{
		{result(map[string][]string{"llm_requests": {old}}, m), result(map[string][]string{"llm_requests": {cur(359)}}, m)},
		{result(map[string][]string{"llm_requests": {cur(359)}}, m), result(map[string][]string{"llm_requests": {old}}, m)},
	} {
		rep, err := Diff(c.a, c.b, repoConfig(t))
		if err != nil {
			t.Fatal(err)
		}
		if !rep.Empty() {
			t.Errorf("column absent from an older dump reported:\n%s", rep)
		}
		if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "llm_requests.llm_info") {
			t.Errorf("notes = %q, want one note on llm_requests.llm_info", rep.Notes)
		}
	}
	rep, err := Diff(result(map[string][]string{"llm_requests": {old}}, m), result(map[string][]string{"llm_requests": {cur(360)}}, m), repoConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.String(), "1 changed") {
		t.Errorf("other columns no longer compared against an older dump:\n%s", rep)
	}
}
