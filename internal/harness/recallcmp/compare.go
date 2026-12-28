package recallcmp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Kind names a counter of report.json.
type Kind string

const (
	KindStatus      Kind = "status_diff"
	KindOrder       Kind = "order_diff"
	KindScore       Kind = "score_diff"
	KindField       Kind = "field_diff"
	KindSQL         Kind = "sqllog_diff"
	KindTemporal    Kind = "temporal_diff"
	KindDeviated    Kind = "deviated_requests"
	KindDevMismatch Kind = "deviated_mismatch"
	KindLLMTrace    Kind = "llmtrace_diff"
	KindBytesRaw    Kind = "bytes_diff_raw"
	KindBytes       Kind = "bytes_diff"
)

// ScoreTol is the tolerance of float fields (plan phase 3 §5.3 G3-D).
const ScoreTol = 1e-9

// CrossPlatformTol bounds the pgvector differences of scores.* between platforms (deviations H-31).
const CrossPlatformTol = 1e-6

// Response is one server's answer.
type Response struct {
	Status int    `json:"status"`
	Body   []byte `json:"-"`
}

// Side is what one server did for one request.
type Side struct {
	Resp Response
	SQL  []Stmt
}

// Options configures a comparison.
type Options struct {
	Volatile *Volatile
	Bytes    bool
	// CrossPlatform compares scores.* within CrossPlatformTol: the sides ran on different platforms (H-31).
	CrossPlatform bool
	// NoSQL leaves the statements out: the port runs the arms of a recall as several statements (DV-62 (f)).
	NoSQL bool
}

// Finding is one difference of one request.
type Finding struct {
	Kind   Kind   `json:"kind"`
	Detail string `json:"detail"`
}

// CompareRequest compares two servers' handling of one request. A deviated request is compared on
// its status only.
func CompareRequest(a, b *Side, deviated bool, opts Options) []Finding {
	var out []Finding
	add := func(k Kind, format string, args ...any) {
		out = append(out, Finding{Kind: k, Detail: fmt.Sprintf(format, args...)})
	}
	if a.Resp.Status != b.Resp.Status {
		add(KindStatus, "status %d vs %d", a.Resp.Status, b.Resp.Status)
	}
	if opts.Bytes && !bytes.Equal(a.Resp.Body, b.Resp.Body) {
		add(KindBytesRaw, "bodies differ (%d vs %d bytes)", len(a.Resp.Body), len(b.Resp.Body))
		wide := 0.0
		if opts.CrossPlatform {
			wide = CrossPlatformTol
		}
		if !bytesEqualNormalized(a.Resp.Body, b.Resp.Body, ScoreTol, wide, opts.Volatile.Leaves()) {
			add(KindBytes, "bodies differ after float normalisation: %s", firstByteDiff(a.Resp.Body, b.Resp.Body))
		}
	}
	if deviated {
		return out
	}
	if a.Resp.Status == b.Resp.Status {
		out = append(out, compareBodies(a.Resp.Body, b.Resp.Body, opts.Volatile, opts.CrossPlatform)...)
	}
	if d := multisetDiff(a.SQL, b.SQL); d != "" && !opts.NoSQL {
		add(KindSQL, "%s", d)
	}
	return out
}

func firstByteDiff(a, b []byte) string {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	lo := max(0, i-40)
	return fmt.Sprintf("at byte %d: %q vs %q", i, a[lo:min(len(a), i+40)], b[lo:min(len(b), i+40)])
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func resultIDs(v any) ([]string, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	rs, ok := m["results"].([]any)
	if !ok {
		return nil, false
	}
	ids := make([]string, len(rs))
	for i, r := range rs {
		if rm, ok := r.(map[string]any); ok {
			ids[i], _ = rm["id"].(string)
		}
	}
	return ids, true
}

func compareBodies(a, b []byte, vol *Volatile, cross bool) []Finding {
	va, errA := decodeJSON(a)
	vb, errB := decodeJSON(b)
	if errA != nil || errB != nil {
		if !bytes.Equal(a, b) {
			return []Finding{{KindField, fmt.Sprintf("non-JSON bodies differ: %s", firstByteDiff(a, b))}}
		}
		return nil
	}
	w := &walker{vol: vol, cross: cross}
	idsA, okA := resultIDs(va)
	idsB, okB := resultIDs(vb)
	if okA && okB && !slices.Equal(idsA, idsB) {
		w.add(KindOrder, "results ids %s vs %s", shortList(idsA), shortList(idsB))
		w.skipResults = true
	}
	w.walk(nil, va, vb)
	return w.out
}

func shortList(ids []string) string {
	if len(ids) > 6 {
		return fmt.Sprintf("%v… (%d)", ids[:6], len(ids))
	}
	return fmt.Sprint(ids)
}

type walker struct {
	vol         *Volatile
	cross       bool
	skipResults bool
	out         []Finding
	seen        map[Kind]bool
}

func (w *walker) add(k Kind, format string, args ...any) {
	if w.seen == nil {
		w.seen = map[Kind]bool{}
	}
	if w.seen[k] {
		return
	}
	w.seen[k] = true
	w.out = append(w.out, Finding{Kind: k, Detail: fmt.Sprintf(format, args...)})
}

func pathString(p []string) string {
	var b strings.Builder
	for _, s := range p {
		if strings.HasPrefix(s, "[") {
			b.WriteString(s)
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s)
	}
	return b.String()
}

func (w *walker) walk(path []string, a, b any) {
	norm := make([]string, len(path))
	for i, s := range path {
		if strings.HasPrefix(s, "[") {
			s = "[]"
		}
		norm[i] = s
	}
	if w.vol.Match(norm) {
		return
	}
	if w.skipResults && len(path) == 1 && path[0] == "results" {
		return
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			w.add(KindField, "%s: object vs %T", pathString(path), b)
			return
		}
		keys := make([]string, 0, len(x)+len(y))
		for k := range x {
			keys = append(keys, k)
		}
		for k := range y {
			if _, ok := x[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			xv, inA := x[k]
			yv, inB := y[k]
			sub := append(slices.Clone(path), k)
			if inA != inB {
				subNorm := append(slices.Clone(norm), k)
				if !w.vol.Match(subNorm) {
					w.add(KindField, "%s: present %v vs %v", pathString(sub), inA, inB)
				}
				continue
			}
			w.walk(sub, xv, yv)
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			w.add(KindField, "%s: array vs %T", pathString(path), b)
			return
		}
		x, y = w.vol.FilterArray(norm, x), w.vol.FilterArray(norm, y)
		if len(x) != len(y) {
			w.add(KindField, "%s: length %d vs %d", pathString(path), len(x), len(y))
			return
		}
		for i := range x {
			w.walk(append(slices.Clone(path), "["+strconv.Itoa(i)+"]"), x[i], y[i])
		}
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			w.add(KindField, "%s: %s vs %v", pathString(path), x, b)
			return
		}
		if x == y {
			return
		}
		fx, err1 := strconv.ParseFloat(string(x), 64)
		fy, err2 := strconv.ParseFloat(string(y), 64)
		switch {
		case err1 != nil || err2 != nil || !isFloatLiteral(string(x)) && !isFloatLiteral(string(y)):
			w.add(KindField, "%s: %s vs %s", pathString(path), x, y)
		case math.Abs(fx-fy) > ScoreTol && !(w.cross && slices.Contains(path, "scores") && math.Abs(fx-fy) <= CrossPlatformTol):
			w.add(KindScore, "%s: %s vs %s", pathString(path), x, y)
		}
	default:
		if a != b {
			w.add(KindField, "%s: %s vs %s", pathString(path), clip(a), clip(b))
		}
	}
}

func clip(v any) string {
	s := fmt.Sprintf("%#v", v)
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	return s
}

// multisetDiff compares two statement lists as multisets of (text, parameters); "" when equal.
func multisetDiff(a, b []Stmt) string {
	count := map[Stmt]int{}
	for _, s := range a {
		count[s]++
	}
	for _, s := range b {
		count[s]--
	}
	var onlyA, onlyB []Stmt
	for _, s := range a {
		if count[s] > 0 {
			onlyA = append(onlyA, s)
			count[s]--
		}
	}
	for _, s := range b {
		if count[s] < 0 {
			onlyB = append(onlyB, s)
			count[s]++
		}
	}
	if len(onlyA) == 0 && len(onlyB) == 0 {
		return ""
	}
	desc := func(ss []Stmt) string {
		if len(ss) == 0 {
			return "none"
		}
		s := ss[0].SQL
		if len(s) > 160 {
			s = s[:160] + "…"
		}
		p := ss[0].Params
		if len(p) > 160 {
			p = p[:160] + "…"
		}
		return fmt.Sprintf("%d, first %q [%s]", len(ss), s, p)
	}
	return fmt.Sprintf("only A: %s; only B: %s", desc(onlyA), desc(onlyB))
}

// LLMDiff compares two runs' reduced llm_requests rows as multisets and returns the size of the
// symmetric difference and up to max examples.
func LLMDiff(a, b []string, maxExamples int) (int, []string) {
	count := map[string]int{}
	for _, r := range a {
		count[r]++
	}
	for _, r := range b {
		count[r]--
	}
	keys := make([]string, 0, len(count))
	for k, n := range count {
		if n != 0 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	n := 0
	var ex []string
	for _, k := range keys {
		c := count[k]
		n += max(c, -c)
		if len(ex) < maxExamples {
			side := "A"
			if c < 0 {
				side = "B"
			}
			ex = append(ex, fmt.Sprintf("only %s ×%d: %s", side, max(c, -c), k))
		}
	}
	return n, ex
}
