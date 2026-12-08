package recallcmp

import (
	"fmt"
	"slices"
	"strings"
)

// Mode is what the two sides are.
type Mode string

const (
	ModePythonGo Mode = "python-go"
	ModeSelf     Mode = "self"    // two Python processes
	ModeGoSelf   Mode = "go-self" // two Go processes
	// ModeGolden compares recorded reference answers with a live Go server: responses only.
	ModeGolden Mode = "golden-go"
)

// Example is one request of a counter.
type Example struct {
	ID     string `json:"id"`
	Detail string `json:"detail"`
}

// Report is report.json.
type Report struct {
	Mode     Mode     `json:"mode"`
	Profile  string   `json:"profile"`
	Snapshot string   `json:"snapshot"`
	Queries  string   `json:"queries"`
	Sides    []string `json:"sides"`

	Requests         int  `json:"requests"`
	StatusDiff       int  `json:"status_diff"`
	OrderDiff        int  `json:"order_diff"`
	ScoreDiff        int  `json:"score_diff"`
	FieldDiff        int  `json:"field_diff"`
	SQLLogDiff       int  `json:"sqllog_diff"`
	TemporalDiff     int  `json:"temporal_diff"`
	DeviatedRequests int  `json:"deviated_requests"`
	DeviatedMismatch int  `json:"deviated_mismatch"`
	LLMTraceDiff     int  `json:"llmtrace_diff"`
	BytesDiffRaw     int  `json:"bytes_diff_raw"`
	BytesDiff        int  `json:"bytes_diff"`
	PythonSelfDiff   *int `json:"python_self_diff"`
	GoSelfDiff       *int `json:"go_self_diff"`

	// StatsMoved lists recall tables whose n_mod_since_analyze changed while requests ran (the
	// one-database premise, §7).
	StatsMoved []string `json:"stats_moved"`

	DifferingRequests int                `json:"differing_requests"`
	Statuses          map[string]int     `json:"statuses"`
	AnalyzerPaths     map[string]int     `json:"analyzer_paths"`
	SQLStatements     [2]int             `json:"sql_statements"`
	LLMRows           [2]int             `json:"llm_rows"`
	Examples          map[Kind][]Example `json:"examples"`
	Extra             map[string]any     `json:"extra,omitempty"`
	MaxExamples       int                `json:"-"`
	counts            map[Kind]*int
}

// NewReport starts a report.
func NewReport(mode Mode, sides []string) *Report {
	r := &Report{Mode: mode, Sides: sides, Statuses: map[string]int{}, AnalyzerPaths: map[string]int{},
		Examples: map[Kind][]Example{}, Extra: map[string]any{}, MaxExamples: 20}
	r.counts = map[Kind]*int{KindStatus: &r.StatusDiff, KindOrder: &r.OrderDiff, KindScore: &r.ScoreDiff,
		KindField: &r.FieldDiff, KindSQL: &r.SQLLogDiff, KindTemporal: &r.TemporalDiff,
		KindDeviated: &r.DeviatedRequests, KindDevMismatch: &r.DeviatedMismatch, KindLLMTrace: &r.LLMTraceDiff,
		KindBytesRaw: &r.BytesDiffRaw, KindBytes: &r.BytesDiff}
	return r
}

func (r *Report) note(k Kind, id, detail string) {
	*r.counts[k]++
	if len(r.Examples[k]) < r.MaxExamples {
		r.Examples[k] = append(r.Examples[k], Example{ID: id, Detail: detail})
	}
}

// Add compares one request and counts its differences. Temporal classification applies to the
// Python-vs-Go and golden modes only.
func (r *Report) Add(row *Row, a, b *Side, t *Temporal, opts Options) []Finding {
	r.Requests++
	r.Statuses[fmt.Sprintf("%d/%d", a.Resp.Status, b.Resp.Status)]++
	r.AnalyzerPaths[row.AnalyzerPath]++
	r.SQLStatements[0] += len(a.SQL)
	r.SQLStatements[1] += len(b.SQL)
	deviated := false
	var found []Finding
	if r.Mode == ModePythonGo || r.Mode == ModeGolden {
		var diff bool
		deviated, diff = t.Classify()
		if deviated {
			r.note(KindDeviated, row.ID, fmt.Sprintf("windows %v vs %v", t.PyWindow, t.GoWindow))
		}
		if diff {
			found = append(found, Finding{KindTemporal, fmt.Sprintf("ref %s: windows %v vs %v", t.Ref, t.PyWindow, t.GoWindow)})
		}
		if deviated != t.ExpectedDeviated() {
			found = append(found, Finding{KindDevMismatch, fmt.Sprintf("deviated %v, expected %v", deviated, t.ExpectedDeviated())})
		}
	}
	if row.Lock != "" {
		a, b = &Side{Resp: a.Resp}, &Side{Resp: b.Resp}
	}
	found = append(found, CompareRequest(a, b, deviated, opts)...)
	seen := map[Kind]bool{}
	for _, f := range found {
		if seen[f.Kind] {
			continue
		}
		seen[f.Kind] = true
		r.note(f.Kind, row.ID, f.Detail)
	}
	if Differs(found) {
		r.DifferingRequests++
	}
	return found
}

// Differs reports whether findings hold more than raw byte differences (bytes_diff_raw is
// informational).
func Differs(found []Finding) bool {
	for _, f := range found {
		if f.Kind != KindBytesRaw {
			return true
		}
	}
	return false
}

// AddLLM compares the run's llm_requests rows of both sides.
func (r *Report) AddLLM(a, b []string) {
	r.LLMRows = [2]int{len(a), len(b)}
	n, ex := LLMDiff(a, b, r.MaxExamples)
	r.LLMTraceDiff = n
	for _, e := range ex {
		r.Examples[KindLLMTrace] = append(r.Examples[KindLLMTrace], Example{ID: "run", Detail: e})
	}
}

// Finish fills the self-comparison counter of the mode.
func (r *Report) Finish() {
	n := r.DifferingRequests + r.LLMTraceDiff
	switch r.Mode {
	case ModeSelf:
		r.PythonSelfDiff = &n
	case ModeGoSelf:
		r.GoSelfDiff = &n
	}
}

// Failures lists the non-zero gate counters (bytes_diff_raw is informational).
func (r *Report) Failures() []string {
	var out []string
	for _, k := range []Kind{KindStatus, KindOrder, KindScore, KindField, KindSQL, KindTemporal, KindDevMismatch,
		KindLLMTrace, KindBytes} {
		if n := *r.counts[k]; n > 0 {
			out = append(out, fmt.Sprintf("%s=%d", k, n))
		}
	}
	if len(r.StatsMoved) > 0 {
		out = append(out, "n_mod_since_analyze moved: "+strings.Join(r.StatsMoved, ", "))
	}
	return out
}

// Text is the summary printed by hsrun.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "recall-compare %s (%s): %d requests, statuses %v\n", r.Mode, strings.Join(r.Sides, " vs "), r.Requests, sortedCounts(r.Statuses))
	fmt.Fprintf(&b, "  status_diff %d, order_diff %d, score_diff %d, field_diff %d, sqllog_diff %d\n",
		r.StatusDiff, r.OrderDiff, r.ScoreDiff, r.FieldDiff, r.SQLLogDiff)
	fmt.Fprintf(&b, "  temporal_diff %d, deviated_requests %d, deviated_mismatch %d, llmtrace_diff %d, bytes_diff_raw %d, bytes_diff %d\n",
		r.TemporalDiff, r.DeviatedRequests, r.DeviatedMismatch, r.LLMTraceDiff, r.BytesDiffRaw, r.BytesDiff)
	fmt.Fprintf(&b, "  sql statements %d / %d, llm_requests rows %d / %d, analyzer paths %v\n",
		r.SQLStatements[0], r.SQLStatements[1], r.LLMRows[0], r.LLMRows[1], sortedCounts(r.AnalyzerPaths))
	if r.PythonSelfDiff != nil {
		fmt.Fprintf(&b, "  python_self_diff %d\n", *r.PythonSelfDiff)
	}
	if r.GoSelfDiff != nil {
		fmt.Fprintf(&b, "  go_self_diff %d\n", *r.GoSelfDiff)
	}
	kinds := make([]string, 0, len(r.Examples))
	for k := range r.Examples {
		kinds = append(kinds, string(k))
	}
	slices.Sort(kinds)
	for _, k := range kinds {
		for i, e := range r.Examples[Kind(k)] {
			if i == 3 {
				break
			}
			fmt.Fprintf(&b, "  %s %s: %s\n", k, e.ID, e.Detail)
		}
	}
	return b.String()
}

func sortedCounts(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s:%d", k, m[k])
	}
	return "{" + strings.Join(parts, " ") + "}"
}
