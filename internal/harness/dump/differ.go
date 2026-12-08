package dump

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// floatClose is the float_tol comparison of 14 §8.3; cross-platform it also accepts CrossPlatformTol absolute.
func floatClose(a, b float64, cross bool) bool {
	return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(a)) || cross && math.Abs(a-b) <= CrossPlatformTol
}

// maxPairing bounds the quadratic pairing of unmatched rows that only serves the report.
const maxPairing = 2000

// Report lists the differences between two dumps; an empty report means equal under the policies.
// Notes name the comparisons left out because one dump predates them; they do not make it non-empty.
type Report struct {
	Lines []string
	Notes []string
}

// Empty reports whether the dumps are equal.
func (r *Report) Empty() bool { return len(r.Lines) == 0 }

func (r *Report) String() string {
	if r.Empty() {
		return ""
	}
	return strings.Join(r.Lines, "\n") + "\n"
}

func (r *Report) add(format string, a ...any) { r.Lines = append(r.Lines, fmt.Sprintf(format, a...)) }

// LoadResult reads a dump written by Result.Write.
func LoadResult(dir string) (*Result, error) {
	var manifest struct {
		Schema string `json:"schema"`
		T0     string `json:"t0"`
		Tables map[string]struct {
			Policy Policy `json:"policy"`
			Rows   *int   `json:"rows"`
		} `json:"tables"`
	}
	if err := readJSON(filepath.Join(dir, "manifest.json"), &manifest); err != nil {
		return nil, err
	}
	t0, err := time.Parse(time.RFC3339Nano, manifest.T0)
	if err != nil {
		return nil, fmt.Errorf("%s: manifest t0: %w", dir, err)
	}
	res := &Result{Schema: manifest.Schema, T0: t0, Policies: map[string]Policy{}, Tables: map[string][]string{}}
	for name, e := range manifest.Tables {
		res.Policies[name] = e.Policy
		if e.Rows == nil {
			continue
		}
		lines, err := readLines(filepath.Join(dir, name+".jsonl"))
		if err != nil {
			return nil, err
		}
		if len(lines) != *e.Rows {
			return nil, fmt.Errorf("%s: %s.jsonl has %d rows, manifest says %d", dir, name, len(lines), *e.Rows)
		}
		res.Tables[name] = lines
	}
	if err := readJSON(filepath.Join(dir, "labels.json"), &res.Labels); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "groups.json"), &res.Groups); err != nil {
		return nil, err
	}
	vecs, err := readLines(filepath.Join(dir, "vectors.jsonl"))
	if err != nil {
		return nil, err
	}
	res.Vectors = make(map[string][]float32, len(vecs))
	for _, l := range vecs {
		var v struct {
			Vec   string `json:"vec"`
			F32LE string `json:"f32le"`
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			return nil, fmt.Errorf("%s: vectors.jsonl: %w", dir, err)
		}
		b, err := base64.StdEncoding.DecodeString(v.F32LE)
		if err != nil || len(b)%4 != 0 {
			return nil, fmt.Errorf("%s: vectors.jsonl %s: bad f32le", dir, v.Vec)
		}
		f := make([]float32, len(b)/4)
		for i := range f {
			f[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
		}
		res.Vectors[v.Vec] = f
	}
	return res, nil
}

func readJSON(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

func readLines(file string) ([]string, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<30)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines, sc.Err()
}

// Diff compares dump a with dump b: rows as multisets per table, float_tol columns of cfg numerically,
// labels of interchangeable rows (Result.Groups) as one token, drained-empty tables must be empty.
// T0 and labels.json are not compared: they are live values.
func Diff(a, b *Result, cfg *Config) (*Report, error) {
	r := &Report{}
	if a.Schema != b.Schema {
		r.add("schema: A %q, B %q", a.Schema, b.Schema)
	}
	for _, name := range unionKeys(a.Policies, b.Policies) {
		if pa, pb := a.Policies[name], b.Policies[name]; pa != pb {
			r.add("%s: policy A %q, B %q", name, pa, pb)
		}
	}
	ga, gb := groupNames(a.Groups), groupNames(b.Groups)
	if !slices.Equal(ga, gb) {
		r.add("groups: A %v, B %v", ga, gb)
	}
	ra, rb := newGroupReplacer(a.Groups), newGroupReplacer(b.Groups)
	for _, name := range unionKeys(a.Tables, b.Tables) {
		la, oka := a.Tables[name]
		lb, okb := b.Tables[name]
		if !oka || !okb {
			r.add("%s: dumped only in %s", name, map[bool]string{true: "A", false: "B"}[oka])
			continue
		}
		if a.Policies[name] == DrainedEmpty {
			for _, l := range la {
				r.add("%s: not drained in A: %s", name, l)
			}
			for _, l := range lb {
				r.add("%s: not drained in B: %s", name, l)
			}
			continue
		}
		var tol []Reasoned
		var excl, sums []Reasoned
		var multisetCols []string
		if t := cfg.Tables[name]; t != nil {
			tol = t.FloatTol
			excl, sums = t.ExcludeRows, t.SumRows
			if t.Policy == Multiset {
				multisetCols = t.Columns
			}
		}
		td := &tableDiff{r: r, name: name, tol: tol, cross: cfg.CrossPlatform, va: a.Vectors, vb: b.Vectors}
		rowsA, err := decodeRows(la, ra)
		if err != nil {
			return nil, fmt.Errorf("dump A %s: %w", name, err)
		}
		rowsB, err := decodeRows(lb, rb)
		if err != nil {
			return nil, fmt.Errorf("dump B %s: %w", name, err)
		}
		// a dump written before an exclude_rows entry existed still carries those rows
		rowsA, rowsB = excludeRows(rowsA, excl), excludeRows(rowsB, excl)
		for _, c := range multisetCols {
			switch {
			case lacksColumn(rowsA, c) && !lacksColumn(rowsB, c):
				rowsB, err = dropColumn(rowsB, c)
				r.Notes = append(r.Notes, fmt.Sprintf("%s.%s: not compared, dump A predates it", name, c))
			case lacksColumn(rowsB, c) && !lacksColumn(rowsA, c):
				rowsA, err = dropColumn(rowsA, c)
				r.Notes = append(r.Notes, fmt.Sprintf("%s.%s: not compared, dump B predates it", name, c))
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		if rowsA, err = sumRows(rowsA, sums); err != nil {
			return nil, fmt.Errorf("dump A %s: %w", name, err)
		}
		if rowsB, err = sumRows(rowsB, sums); err != nil {
			return nil, fmt.Errorf("dump B %s: %w", name, err)
		}
		td.run(rowsA, rowsB)
	}
	return r, nil
}

func unionKeys[V any](a, b map[string]V) []string {
	m := maps.Clone(a)
	if m == nil {
		m = map[string]V{}
	}
	maps.Copy(m, b)
	return slices.Sorted(maps.Keys(m))
}

func groupNames(groups [][]string) []string {
	out := make([]string, len(groups))
	for i, g := range groups {
		out[i] = groupToken(g)
	}
	slices.Sort(out)
	return out
}

func groupToken(g []string) string {
	return "~(" + strings.Join(slices.Sorted(slices.Values(g)), ",") + ")"
}

// groupReplacer rewrites every label of an interchangeable group to the group's token, so rows that
// differ only by which member of a group they carry compare equal.
type groupReplacer struct {
	re    *regexp.Regexp
	token map[string]string
}

func newGroupReplacer(groups [][]string) *groupReplacer {
	token := map[string]string{}
	for _, g := range groups {
		for _, lb := range g {
			token[lb] = groupToken(g)
		}
	}
	if len(token) == 0 {
		return nil
	}
	labels := slices.Collect(maps.Keys(token))
	slices.SortFunc(labels, func(x, y string) int {
		if len(x) != len(y) {
			return len(y) - len(x) // longest first: MU16 before MU1
		}
		return strings.Compare(x, y)
	})
	for i, lb := range labels {
		labels[i] = regexp.QuoteMeta(lb)
	}
	return &groupReplacer{re: regexp.MustCompile(strings.Join(labels, "|")), token: token}
}

// str replaces labels standing alone or embedded as in "retain_DOC3" or "bank_retain_DOC3_0":
// not preceded by a letter or '?', not followed by a digit.
func (g *groupReplacer) str(s string) string {
	var b strings.Builder
	last := 0
	for _, m := range g.re.FindAllStringIndex(s, -1) {
		i, j := m[0], m[1]
		if i > 0 && (isLetter(s[i-1]) || s[i-1] == '?') || j < len(s) && s[j] >= '0' && s[j] <= '9' {
			continue
		}
		b.WriteString(s[last:i])
		b.WriteString(g.token[s[i:j]])
		last = j
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isLetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

func (g *groupReplacer) value(v any) any {
	switch x := v.(type) {
	case string:
		return g.str(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = g.value(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[g.str(k)] = g.value(e)
		}
		return out
	}
	return v
}

// drow is one decoded dump row after group replacement; line is its canonical form.
type drow struct {
	line string
	obj  map[string]any
}

func decodeRows(lines []string, g *groupReplacer) ([]drow, error) {
	out := make([]drow, len(lines))
	for i, l := range lines {
		v, err := jcs.Decode([]byte(l))
		if err != nil {
			return nil, err
		}
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("row %d is not an object", i+1)
		}
		if g != nil {
			obj = g.value(obj).(map[string]any)
			b, err := jcs.Marshal(obj)
			if err != nil {
				return nil, err
			}
			l = string(b)
		}
		out[i] = drow{line: l, obj: obj}
	}
	slices.SortStableFunc(out, func(x, y drow) int { return strings.Compare(x.line, y.line) })
	return out, nil
}

func excludeRows(rows []drow, excl []Reasoned) []drow {
	if len(excl) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r drow) bool {
		return slices.ContainsFunc(excl, func(e Reasoned) bool { v, ok := r.obj[e.Column].(string); return ok && v == e.Value })
	})
}

// lacksColumn reports whether rows is non-empty and no row has column c.
func lacksColumn(rows []drow, c string) bool {
	return len(rows) > 0 && !slices.ContainsFunc(rows, func(r drow) bool { _, ok := r.obj[c]; return ok })
}

func dropColumn(rows []drow, c string) ([]drow, error) {
	out := make([]drow, len(rows))
	for i, r := range rows {
		obj := maps.Clone(r.obj)
		delete(obj, c)
		b, err := jcs.Marshal(obj)
		if err != nil {
			return nil, err
		}
		out[i] = drow{line: string(b), obj: obj}
	}
	slices.SortStableFunc(out, func(x, y drow) int { return strings.Compare(x.line, y.line) })
	return out, nil
}

// sumRows replaces the rows matched by an entry with one row per group of rows equal outside the
// entry's columns; each summed column holds the sum of its numbers, or null when it has none.
func sumRows(rows []drow, sums []Reasoned) ([]drow, error) {
	for _, e := range sums {
		var out []drow
		var keys []string
		groups := map[string]map[string]any{}
		for _, r := range rows {
			v, _ := r.obj[e.Column].(string)
			if ok, _ := path.Match(e.Pattern, v); !ok {
				out = append(out, r)
				continue
			}
			key := maps.Clone(r.obj)
			for _, c := range e.Columns {
				delete(key, c)
			}
			b, err := jcs.Marshal(key)
			if err != nil {
				return nil, err
			}
			g := groups[string(b)]
			if g == nil {
				g = key
				for _, c := range e.Columns {
					g[c] = nil
				}
				groups[string(b)] = g
				keys = append(keys, string(b))
			}
			for _, c := range e.Columns {
				if n, ok := number(r.obj[c]); ok {
					s, _ := g[c].(float64)
					g[c] = s + n
				}
			}
		}
		for _, k := range keys {
			b, err := jcs.Marshal(groups[k])
			if err != nil {
				return nil, err
			}
			out = append(out, drow{line: string(b), obj: groups[k]})
		}
		slices.SortStableFunc(out, func(x, y drow) int { return strings.Compare(x.line, y.line) })
		rows = out
	}
	return rows, nil
}

type tableDiff struct {
	r      *Report
	name   string
	tol    []Reasoned
	cross  bool
	va, vb map[string][]float32
}

func (t *tableDiff) run(a, b []drow) {
	// exact multiset matching on canonical lines
	count := map[string]int{}
	for _, x := range b {
		count[x.line]++
	}
	var restA []drow
	for _, x := range a {
		if count[x.line] > 0 {
			count[x.line]--
			continue
		}
		restA = append(restA, x)
	}
	var restB []drow
	for _, x := range b {
		if count[x.line] > 0 {
			count[x.line]--
			restB = append(restB, x)
		}
	}
	if len(restA) == 0 && len(restB) == 0 {
		return
	}
	if len(t.tol) > 0 {
		restA, restB = t.matchTolerant(restA, restB)
		restA, restB = t.dropBand(restA), t.dropBand(restB)
	}
	changed, onlyA, onlyB := t.pair(restA, restB)
	if len(changed)+len(onlyA)+len(onlyB) == 0 {
		return
	}
	t.r.add("%s: %d changed, %d only in A, %d only in B", t.name, len(changed), len(onlyA), len(onlyB))
	for _, p := range changed {
		t.r.add("  ~ A %s", p[0].line)
		t.r.add("    B %s", p[1].line)
		for _, col := range unionKeys(p[0].obj, p[1].obj) {
			x, inA := p[0].obj[col]
			y, inB := p[1].obj[col]
			if inA && inB && jsonEqual(x, y) {
				continue
			}
			t.r.add("    %s: A %s, B %s", col, show(x, inA), show(y, inB))
			if d := t.vectorDetail(x, y); d != "" {
				t.r.add("      %s", d)
			}
		}
	}
	for _, x := range onlyA {
		t.r.add("  - A %s", x.line)
	}
	for _, x := range onlyB {
		t.r.add("  + B %s", x.line)
	}
}

// matchTolerant pairs rows equal outside the float_tol columns and close inside them.
func (t *tableDiff) matchTolerant(a, b []drow) ([]drow, []drow) {
	key := func(x drow) string {
		o := maps.Clone(x.obj)
		for _, c := range t.tol {
			delete(o, c.Column)
		}
		k, _ := jcs.Marshal(o)
		return string(k)
	}
	buckets := map[string][]int{}
	for j, y := range b {
		k := key(y)
		buckets[k] = append(buckets[k], j)
	}
	used := make([]bool, len(b))
	var restA []drow
	for _, x := range a {
		k := key(x)
		found := -1
		for _, j := range buckets[k] {
			if !used[j] && t.closeTol(x.obj, b[j].obj) {
				found = j
				break
			}
		}
		if found < 0 {
			restA = append(restA, x)
			continue
		}
		used[found] = true
	}
	var restB []drow
	for j, y := range b {
		if !used[j] {
			restB = append(restB, y)
		}
	}
	return restA, restB
}

func (t *tableDiff) closeTol(x, y map[string]any) bool {
	for _, e := range t.tol {
		xv, yv := x[e.Column], y[e.Column]
		if xv == nil || yv == nil {
			if xv != yv {
				return false
			}
			continue
		}
		xf, okx := number(xv)
		yf, oky := number(yv)
		if !okx || !oky {
			return false
		}
		if e.Tol > 0 && keyed(x, e) {
			if math.Abs(xf-yf) > e.Tol {
				return false
			}
		} else if !floatClose(xf, yf, t.cross) {
			return false
		}
	}
	return true
}

func keyed(row map[string]any, e Reasoned) bool {
	s, ok := row[e.Key].(string)
	return ok && s == e.Value
}

// dropBand leaves out rows whose float_tol Band entry accepts them on one side only.
func (t *tableDiff) dropBand(rows []drow) []drow {
	return slices.DeleteFunc(rows, func(x drow) bool {
		for _, e := range t.tol {
			if e.Tol <= 0 || !keyed(x.obj, e) {
				continue
			}
			if f, ok := number(x.obj[e.Column]); ok && math.Abs(f-e.Band) <= e.Tol {
				return true
			}
		}
		return false
	})
}

// pair matches leftover rows for the report: each A row with the B row sharing the most column values
// (at least half of them); the rest are reported as only in A or only in B.
func (t *tableDiff) pair(a, b []drow) (changed [][2]drow, onlyA, onlyB []drow) {
	if len(a) > maxPairing || len(b) > maxPairing {
		return nil, a, b
	}
	used := make([]bool, len(b))
	for _, x := range a {
		best, bestN := -1, 0
		for j, y := range b {
			if used[j] {
				continue
			}
			n, total := 0, len(unionKeys(x.obj, y.obj))
			for c, v := range x.obj {
				if w, ok := y.obj[c]; ok && jsonEqual(v, w) {
					n++
				}
			}
			if n > bestN && 2*n >= total {
				best, bestN = j, n
			}
		}
		if best < 0 {
			onlyA = append(onlyA, x)
			continue
		}
		used[best] = true
		changed = append(changed, [2]drow{x, b[best]})
	}
	for j, y := range b {
		if !used[j] {
			onlyB = append(onlyB, y)
		}
	}
	return changed, onlyA, onlyB
}

// vectorDetail lists the first 8 differing components of two vector digests.
func (t *tableDiff) vectorDetail(x, y any) string {
	xs, _ := x.(string)
	ys, _ := y.(string)
	va, oka := t.va[xs]
	vb, okb := t.vb[ys]
	if !oka || !okb {
		return ""
	}
	if len(va) != len(vb) {
		return fmt.Sprintf("vector dimensions %d vs %d", len(va), len(vb))
	}
	var parts []string
	for i := range va {
		if math.Float32bits(va[i]) != math.Float32bits(vb[i]) {
			parts = append(parts, fmt.Sprintf("[%d] %s != %s", i, fmtF32(va[i]), fmtF32(vb[i])))
			if len(parts) == 8 {
				break
			}
		}
	}
	return "first differing components: " + strings.Join(parts, ", ")
}

func fmtF32(f float32) string { return strconv.FormatFloat(float64(f), 'g', -1, 32) }

func show(v any, present bool) string {
	if !present {
		return "(absent)"
	}
	b, err := jcs.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func jsonEqual(x, y any) bool {
	bx, errx := jcs.Marshal(x)
	by, erry := jcs.Marshal(y)
	return errx == nil && erry == nil && string(bx) == string(by)
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil || errors.Is(err, strconv.ErrRange)
	case float64:
		return x, true
	}
	return 0, false
}
