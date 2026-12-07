//go:build oracle

package links

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type ocase struct {
	label string
	args  map[string]any
	check func(res oracle.Result) string
}

func runTarget(t *testing.T, fn string, gen func(r *rand.Rand) ocase) {
	t.Helper()
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	const chunk = 100_000
	mismatches, labels := 0, map[string]int{}
	for lo := 0; lo < n; lo += chunk {
		m := min(chunk, n-lo)
		cases := make([]ocase, m)
		calls := make([]oracle.BatchCall, m)
		for i := range m {
			cases[i] = gen(r)
			calls[i] = oracle.BatchCall{Fn: fn, Args: cases[i].args}
		}
		res, err := pool.CallMany(context.Background(), calls, 200)
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		for i, want := range res {
			c := cases[i]
			labels[c.label]++
			if msg := c.check(want); msg != "" {
				mismatches++
				if mismatches <= 20 {
					a, _ := json.Marshal(c.args)
					t.Errorf("case %d %s(%.600s): %s", lo+i, c.label, a, msg)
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
	t.Logf("target %s: %d cases, %d mismatches; %s", fn, n, mismatches, strings.Join(parts, " "))
}

func pyFloat(raw json.RawMessage) (float64, error) {
	var tagged struct {
		F64 string `json:"$f64"`
	}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &tagged); err != nil {
			return 0, err
		}
		bits, err := strconv.ParseUint(tagged.F64, 16, 64)
		return math.Float64frombits(bits), err
	}
	return strconv.ParseFloat(string(raw), 64)
}

func decodeLinks(raw json.RawMessage) ([]Link, error) {
	var rows [][]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	out := make([]Link, len(rows))
	for i, row := range rows {
		if len(row) != 5 {
			return nil, fmt.Errorf("link row %d has %d fields", i, len(row))
		}
		var l Link
		for k, dst := range []*string{&l.From, &l.To, &l.Type} {
			if err := json.Unmarshal(row[k], dst); err != nil {
				return nil, err
			}
		}
		w, err := pyFloat(row[3])
		if err != nil {
			return nil, err
		}
		l.Weight = w
		if !bytes.Equal(row[4], []byte("null")) {
			var e string
			if err := json.Unmarshal(row[4], &e); err != nil {
				return nil, err
			}
			l.EntityID = &e
		}
		out[i] = l
	}
	return out, nil
}

func linkJSON(l Link) []any {
	var e any
	if l.EntityID != nil {
		e = *l.EntityID
	}
	return []any{l.From, l.To, l.Type, l.Weight, e}
}

func linksJSON(ls []Link) [][]any {
	out := make([][]any, len(ls))
	for i, l := range ls {
		out[i] = linkJSON(l)
	}
	return out
}

func showLinks(ls []Link) string {
	b, _ := json.Marshal(linksJSON(ls))
	return string(b)
}

func sameLink(a, b Link) bool {
	if a.From != b.From || a.To != b.To || a.Type != b.Type || math.Float64bits(a.Weight) != math.Float64bits(b.Weight) {
		return false
	}
	if (a.EntityID == nil) != (b.EntityID == nil) {
		return false
	}
	return a.EntityID == nil || *a.EntityID == *b.EntityID
}

func compareExact(raw json.RawMessage, got []Link) string {
	want, err := decodeLinks(raw)
	if err != nil {
		return fmt.Sprintf("bad oracle result %.300s: %v", raw, err)
	}
	if len(want) != len(got) {
		return fmt.Sprintf("python %d links, go %d\npython %.800s\ngo     %.800s", len(want), len(got), showLinks(want), showLinks(got))
	}
	for i := range want {
		if !sameLink(want[i], got[i]) {
			return fmt.Sprintf("link %d: python %s, go %s", i, showLinks(want[i:i+1]), showLinks(got[i:i+1]))
		}
	}
	return ""
}

func pyErr(res oracle.Result) string {
	if res.Err != nil {
		return fmt.Sprintf("python raised %s: %s", res.Err.Class, res.Err.Msg)
	}
	return ""
}

// ---- temporal -------------------------------------------------------------------------------

var factTypes = []string{"world", "experience", "opinion", "observation"}

var offsets = []struct {
	iso string
	sec int
}{{"+00:00", 0}, {"+05:30", 19800}, {"-03:00", -10800}, {"+01:00", 3600}, {"+05:45:30", 20730}, {"-11:59", -43140}}

func isoDate(r *rand.Rand, base time.Time) (string, time.Time) {
	switch r.IntN(4) {
	case 0:
		return base.UTC().Format("2006-01-02T15:04:05.000000"), base.UTC()
	default:
		o := offsets[r.IntN(len(offsets))]
		loc := time.FixedZone("", o.sec)
		return base.In(loc).Format("2006-01-02T15:04:05.000000") + o.iso, base
	}
}

func genTemporal(r *rand.Rand) ocase {
	label := "day"
	base := time.Date(2024, 6, 5, 10, 0, 0, 0, time.UTC)
	step := func() time.Duration {
		switch r.IntN(6) {
		case 0:
			return 0
		case 1:
			return time.Duration(r.IntN(120)) * time.Minute
		case 2:
			return time.Duration(r.IntN(72)) * time.Hour
		case 3:
			return time.Duration(r.Int64N(int64(48 * time.Hour)))
		default:
			return time.Duration(r.IntN(30)) * time.Hour
		}
	}
	n := r.IntN(45)
	window, maxPer := 24, MaxTemporalLinksPerUnit
	switch r.IntN(6) {
	case 0:
		window = 1 + r.IntN(48)
		label = "window"
	case 1:
		maxPer = r.IntN(6) - 2
		label = "max"
	case 2:
		n = 20 + r.IntN(60)
		label = "dense"
	}
	far := r.IntN(30) == 0
	if far {
		label = "far"
	}
	nTypes := 1 + r.IntN(len(factTypes))
	units := make([]Unit, 0, n)
	rows := make([][]any, 0, n)
	cur := base
	for i := range n {
		id := fmt.Sprintf("u%02d", i)
		if i > 0 && r.IntN(25) == 0 {
			id = units[r.IntN(len(units))].ID
		}
		ft := factTypes[r.IntN(nTypes)]
		var u Unit
		var iso any
		switch {
		case r.IntN(12) == 0:
			u = Unit{ID: id, FactType: ft}
		case far:
			ts := time.Date(1+r.IntN(9998), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1e6)*1000, time.UTC)
			s := ts.Format("2006-01-02T15:04:05.000000")
			if r.IntN(2) == 0 {
				s += "+00:00"
			}
			u, iso = Unit{ID: id, EventDate: &ts, FactType: ft}, s
		default:
			if r.IntN(3) == 0 {
				cur = base.Add(step() - 36*time.Hour)
			} else {
				cur = cur.Add(step())
			}
			if r.IntN(4) == 0 {
				cur = cur.Add(time.Duration(r.IntN(1e6)) * time.Microsecond)
			}
			s, ts := isoDate(r, cur)
			u, iso = Unit{ID: id, EventDate: &ts, FactType: ft}, s
		}
		units = append(units, u)
		rows = append(rows, []any{id, iso, ft})
	}
	args := map[string]any{"units": rows, "time_window_hours": window, "max_per_unit": maxPer}
	return ocase{label: label, args: args, check: func(res oracle.Result) string {
		if msg := pyErr(res); msg != "" {
			return msg
		}
		return compareExact(res.Raw, WithinBatchTemporal(units, window, maxPer))
	}}
}

func TestOracleWithinBatchTemporal(t *testing.T) {
	runTarget(t, "retain.within_batch_temporal_links", genTemporal)
}

// ---- cap --------------------------------------------------------------------------------------

func genCap(r *rand.Rand) ocase {
	label := "temporal"
	n := r.IntN(120)
	from := 1 + r.IntN(8)
	weights := []float64{0.3, 0.5, 1.0, 0.75, 0.3 + 1e-16}
	ls := make([]Link, n)
	for i := range ls {
		w := r.Float64()
		if r.IntN(2) == 0 {
			w = weights[r.IntN(len(weights))]
		}
		ls[i] = Link{From: fmt.Sprintf("u%d", r.IntN(from)), To: fmt.Sprintf("v%d", r.IntN(50)), Type: TypeTemporal, Weight: w}
	}
	maxPer := MaxTemporalLinksPerUnit
	if r.IntN(3) == 0 {
		maxPer = r.IntN(8) - 2
		label = "max"
	}
	args := map[string]any{"links": linksJSON(ls), "max_per_unit": maxPer}
	return ocase{label: label, args: args, check: func(res oracle.Result) string {
		if msg := pyErr(res); msg != "" {
			return msg
		}
		in := append([]Link(nil), ls...)
		return compareExact(res.Raw, CapPerUnit(in, maxPer))
	}}
}

func TestOracleCapPerUnit(t *testing.T) {
	runTarget(t, "retain.cap_links_per_unit", genCap)
}

// ---- lock order -------------------------------------------------------------------------------

var lockIDs = []string{
	"0a1b2c3d-0000-4000-8000-000000000001", "0a1b2c3d-0000-4000-8000-000000000002", "ffffffff-0000-4000-8000-000000000000",
	"00000000-0000-0000-0000-000000000000", "a", "B", "é", "日本", "😀", "",
}

func genLock(r *rand.Rand) ocase {
	n := r.IntN(30)
	ls := make([]Link, n)
	types := []string{"temporal", "semantic", "entity", "caused_by", "causes"}
	for i := range ls {
		l := Link{From: lockIDs[r.IntN(len(lockIDs))], To: lockIDs[r.IntN(len(lockIDs))], Type: types[r.IntN(len(types))], Weight: float64(r.IntN(4)) / 4}
		if r.IntN(3) == 0 {
			e := lockIDs[r.IntN(len(lockIDs))]
			l.EntityID = &e
		}
		ls[i] = l
	}
	return ocase{label: "lock", args: map[string]any{"links": linksJSON(ls)}, check: func(res oracle.Result) string {
		if msg := pyErr(res); msg != "" {
			return msg
		}
		var rows []struct {
			Link json.RawMessage `json:"link"`
			Key  [4]string       `json:"key"`
		}
		if err := json.Unmarshal(res.Raw, &rows); err != nil {
			return fmt.Sprintf("bad oracle result: %v", err)
		}
		got := append([]Link(nil), ls...)
		SortByLockOrder(got)
		if len(rows) != len(got) {
			return fmt.Sprintf("python %d rows, go %d", len(rows), len(got))
		}
		for i, row := range rows {
			want, err := decodeLinks(json.RawMessage("[" + string(row.Link) + "]"))
			if err != nil {
				return err.Error()
			}
			if !sameLink(want[0], got[i]) {
				return fmt.Sprintf("row %d: python %s, go %s", i, showLinks(want), showLinks(got[i:i+1]))
			}
			if k := LockOrderKey(got[i]); k != row.Key {
				return fmt.Sprintf("row %d key: python %q, go %q", i, row.Key, k)
			}
		}
		return ""
	}}
}

func TestOracleLockOrderKey(t *testing.T) {
	runTarget(t, "retain.lock_order_key", genLock)
}

// ---- causal -----------------------------------------------------------------------------------

func genCausal(r *rand.Rand) ocase {
	label := "canonical"
	n := r.IntN(12)
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("0a1b2c3d-0000-4000-8000-%012d", r.IntN(1000))
		if i > 0 && r.IntN(10) == 0 {
			ids[i] = ids[r.IntN(i)]
		}
	}
	relTypes := []string{CausedBy, CausedBy, CausedBy, "causes", "enables", "prevents", "", "Caused_by"}
	nFacts := n
	if r.IntN(10) == 0 {
		nFacts = r.IntN(n + 3)
		label = "facts"
	}
	per := make([][]CausalRelation, nFacts)
	perJSON := make([][]map[string]any, nFacts)
	for i := range per {
		perJSON[i] = []map[string]any{}
		for range r.IntN(4) {
			rel := CausalRelation{RelationType: relTypes[r.IntN(len(relTypes))], TargetFactIndex: r.IntN(n+4) - 2}
			per[i] = append(per[i], rel)
			perJSON[i] = append(perJSON[i], map[string]any{"relation_type": rel.RelationType, "target_fact_index": rel.TargetFactIndex})
		}
	}
	allowed := CanonicalCausalTypes
	args := map[string]any{"unit_ids": ids, "relations_per_fact": perJSON}
	if r.IntN(4) == 0 {
		allowed = LegacyCausalTypes
		args["taxonomy"] = "legacy"
		label = "legacy"
	}
	return ocase{label: label, args: args, check: func(res oracle.Result) string {
		got, err := CausalLinks(ids, per, allowed)
		if res.Err != nil || err != nil {
			if res.Err != nil && res.Err.Class == "IndexError" {
				if _, ok := err.(*IndexError); ok {
					return ""
				}
			}
			return fmt.Sprintf("python %v, go %v", res.Err, err)
		}
		var out struct {
			Count int             `json:"count"`
			Links json.RawMessage `json:"links"`
		}
		if err := json.Unmarshal(res.Raw, &out); err != nil {
			return fmt.Sprintf("bad oracle result: %v", err)
		}
		if out.Count != len(got) {
			return fmt.Sprintf("python count %d, go %d", out.Count, len(got))
		}
		if bytes.Equal(out.Links, []byte("null")) {
			out.Links = json.RawMessage("[]")
		}
		SortByLockOrder(got)
		return compareExact(out.Links, got)
	}}
}

func TestOracleCausalLinks(t *testing.T) {
	runTarget(t, "retain.causal_links", genCausal)
}

// ---- semantic (P2-DV-9) ------------------------------------------------------------------------

// dv9Tol is the P2-DV-9 weight tolerance: float32 BLAS accumulation over 1536 dimensions is off
// by up to about 2e-6 from the float64 value.
const dv9Tol = 1e-5

var (
	dv9MaxDiff float64
	dv9Excused int
)

func genVec(r *rand.Rand, dim int, base []float32, spread float64) []float32 {
	v := make([]float32, dim)
	for k := range v {
		x := r.NormFloat64()
		if base != nil {
			x = float64(base[k]) + spread*x
		}
		v[k] = float32(x)
	}
	return v
}

func vecJSON(v []float32) []any {
	out := make([]any, len(v))
	for k, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			out[k] = map[string]any{"f64": fmt.Sprintf("%016x", math.Float64bits(f))}
		} else {
			out[k] = f
		}
	}
	return out
}

func genSemantic(r *rand.Rand) ocase {
	label := "clusters"
	n := r.IntN(40)
	dim := 2 + r.IntN(30)
	if r.IntN(50) == 0 {
		dim = 1536
		n = r.IntN(12)
		label = "dim1536"
	}
	topK := DefaultSemanticTopK
	if r.IntN(3) == 0 {
		topK = r.IntN(6)
		label = "topk"
	}
	threshold := 0.7
	if r.IntN(5) == 0 {
		threshold = []float64{0, 0.3, 0.5, 0.9, 1}[r.IntN(5)]
		label = "threshold"
	}
	var centres [][]float32
	for range 1 + r.IntN(4) {
		centres = append(centres, genVec(r, dim, nil, 0))
	}
	ids := make([]string, n)
	embs := make([][]float32, n)
	rows := make([][]any, n)
	for i := range n {
		ids[i] = fmt.Sprintf("u%02d", i)
		switch k := r.IntN(20); {
		case k == 0:
			embs[i] = make([]float32, dim)
		case k == 1:
			embs[i] = genVec(r, dim, nil, 0)
			embs[i][r.IntN(dim)] = float32(math.NaN())
		case k == 2:
			embs[i] = genVec(r, dim, nil, 0)
			embs[i][r.IntN(dim)] = float32(math.Inf(1 - 2*r.IntN(2)))
		case k == 3 && i > 0:
			embs[i] = append([]float32(nil), embs[r.IntN(i)]...)
		case k < 8:
			embs[i] = genVec(r, dim, nil, 0)
		default:
			embs[i] = genVec(r, dim, centres[r.IntN(len(centres))], 0.05+r.Float64()*0.6)
		}
		rows[i] = vecJSON(embs[i])
	}
	args := map[string]any{"unit_ids": ids, "embeddings": rows, "top_k": topK, "threshold": threshold}
	return ocase{label: label, args: args, check: func(res oracle.Result) string {
		if msg := pyErr(res); msg != "" {
			return msg
		}
		want, err := decodeLinks(res.Raw)
		if err != nil {
			return fmt.Sprintf("bad oracle result: %v", err)
		}
		return compareDV9(want, SemanticWithinBatch(ids, embs, topK, threshold), topK, threshold)
	}}
}

// compareDV9 compares link sets per source unit: weights within dv9Tol; a pair on one side only is
// accepted when its weight is within dv9Tol of the threshold, or of the lowest kept weight of a side
// that hit top_k.
func compareDV9(want, got []Link, topK int, threshold float64) string {
	type side map[string]map[string]float64
	group := func(ls []Link) side {
		s := side{}
		for _, l := range ls {
			if l.Type != TypeSemantic || l.EntityID != nil {
				return side{"!": nil}
			}
			if s[l.From] == nil {
				s[l.From] = map[string]float64{}
			}
			if _, dup := s[l.From][l.To]; dup {
				return side{"!": nil}
			}
			s[l.From][l.To] = l.Weight
		}
		return s
	}
	py, gw := group(want), group(got)
	if _, bad := py["!"]; bad {
		return "python links malformed: " + showLinks(want)
	}
	if _, bad := gw["!"]; bad {
		return "go links malformed: " + showLinks(got)
	}
	floor := func(m map[string]float64) float64 {
		if len(m) != topK {
			return math.Inf(-1)
		}
		lo := math.Inf(1)
		for _, w := range m {
			lo = min(lo, w)
		}
		return lo
	}
	units := map[string]bool{}
	for u := range py {
		units[u] = true
	}
	for u := range gw {
		units[u] = true
	}
	for u := range units {
		p, g := py[u], gw[u]
		pf, gf := floor(p), floor(g)
		for to, wp := range p {
			wg, ok := g[to]
			if ok {
				dv9MaxDiff = max(dv9MaxDiff, math.Abs(wp-wg))
			}
			switch {
			case ok && math.Abs(wp-wg) > dv9Tol:
				return fmt.Sprintf("%s->%s: python %v, go %v", u, to, wp, wg)
			case !ok && math.Abs(wp-threshold) > dv9Tol && math.Abs(wp-gf) > dv9Tol:
				return fmt.Sprintf("%s->%s (%v) only in python\npython %.600s\ngo     %.600s", u, to, wp, showLinks(want), showLinks(got))
			case !ok:
				dv9Excused++
			}
		}
		for to, wg := range g {
			if _, ok := p[to]; !ok {
				if math.Abs(wg-threshold) > dv9Tol && math.Abs(wg-pf) > dv9Tol {
					return fmt.Sprintf("%s->%s (%v) only in go\npython %.600s\ngo     %.600s", u, to, wg, showLinks(want), showLinks(got))
				}
				dv9Excused++
			}
		}
	}
	return ""
}

func TestOracleSemanticWithinBatch(t *testing.T) {
	runTarget(t, "retain.compute_semantic_links_within_batch", genSemantic)
	t.Logf("largest weight difference %.3g (tolerance %g); %d one-sided pairs in the threshold band or at the top_k boundary", dv9MaxDiff, dv9Tol, dv9Excused)
}
