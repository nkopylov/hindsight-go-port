package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// runData is everything verify reads from one run directory.
type runData struct {
	Name     string
	Dir      string
	Meta     Meta
	Sampler  SamplerReport
	Final    invariants.Report
	Ops      []Op
	Docs     []Doc
	Units    []Unit
	Exec     []ExecRow
	Kills    []KillRow
	Submits  []Submit
	opByID   map[string]*Op
	docByKey map[string]*Doc
}

// Op is one async_operations row of ops.json.
type Op struct {
	OperationID   string   `json:"operation_id"`
	OperationType string   `json:"operation_type"`
	Status        string   `json:"status"`
	BankID        string   `json:"bank_id"`
	RetryCount    int      `json:"retry_count"`
	WorkerID      *string  `json:"worker_id"`
	ErrorMessage  *string  `json:"error_message"`
	Parent        bool     `json:"parent"`
	Parked        *bool    `json:"parked"`
	DocIDs        []string `json:"docs"`
}

// Doc is one documents row.
type Doc struct {
	BankID string  `json:"bank_id"`
	ID     string  `json:"id"`
	Text   *string `json:"original_text"`
}

// Unit is one world or experience memory unit.
type Unit struct {
	ID       string  `json:"id"`
	BankID   string  `json:"bank_id"`
	Document *string `json:"document_id"`
	FactType string  `json:"fact_type"`
	Text     string  `json:"text"`
}

// ExecRow is one harness._exec_log row.
type ExecRow struct {
	Seq           int64      `json:"seq"`
	OperationIDs  []string   `json:"operation_ids"`
	OperationType string     `json:"operation_type"`
	WorkerID      string     `json:"worker_id"`
	Pid           int        `json:"pid"`
	Side          string     `json:"side"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at"`
	Outcome       *string    `json:"outcome"`
}

// KillRow is one harness._kills row.
type KillRow struct {
	WorkerID string    `json:"worker_id"`
	Pid      int       `json:"pid"`
	At       time.Time `json:"at"`
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func loadRun(dir string) (*runData, error) {
	d := &runData{Name: filepath.Base(dir), Dir: dir}
	for _, f := range []struct {
		name string
		v    any
	}{{"meta.json", &d.Meta}, {"sampler.json", &d.Sampler}, {"invariants.json", &d.Final}, {"ops.json", &d.Ops},
		{"documents.json", &d.Docs}, {"units.json", &d.Units}, {"exec_log.json", &d.Exec}, {"kills.json", &d.Kills}} {
		if err := readJSON(filepath.Join(dir, f.name), f.v); err != nil {
			return nil, fmt.Errorf("%s: %w", d.Name, err)
		}
	}
	f, err := os.Open(filepath.Join(dir, "submits.jsonl"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var s Submit
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, err
		}
		d.Submits = append(d.Submits, s)
	}
	d.index()
	return d, sc.Err()
}

func (d *runData) index() {
	d.opByID = map[string]*Op{}
	for i := range d.Ops {
		d.opByID[d.Ops[i].OperationID] = &d.Ops[i]
	}
	d.docByKey = map[string]*Doc{}
	for i := range d.Docs {
		d.docByKey[d.Docs[i].BankID+"/"+d.Docs[i].ID] = &d.Docs[i]
	}
}

// Check is one verdict line.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// RunVerdict is one run in verify.json.
type RunVerdict struct {
	Name     string   `json:"name"`
	Fleet    string   `json:"fleet"`
	Seed     uint64   `json:"seed"`
	Control  string   `json:"control,omitempty"`
	Kinds    []string `json:"violation_kinds"`
	NewKinds []string `json:"new_kinds,omitempty"`
	Checks   []Check  `json:"checks"`
	OK       bool     `json:"ok"`
}

// Verdict is DIR/verify.json.
type Verdict struct {
	Controls     []string     `json:"controls"`
	ControlKinds []string     `json:"control_kinds"`
	Runs         []RunVerdict `json:"runs"`
	OK           bool         `json:"ok"`
}

// Not violations: parked rows are allowed (G4.8 p.3) and the stranded parents of F11 are judged by count.
var notKinds = []string{"queue_no_future_retry", "queue_i9_parent_terminal", "queue_i3_raw_rows_per_key"}

// kinds are the violation kinds of a run (G4.8 p.6).
func (d *runData) kinds() []string {
	set := map[string]bool{}
	for _, h := range d.Sampler.Invalids {
		if h.Samples > 0 && !slices.Contains(notKinds, h.Name) {
			set["sampled:"+h.Name] = true
		}
	}
	for _, r := range d.Final.Results {
		if r.Rows > 0 && r.Severity == invariants.Gate && !slices.Contains(notKinds, r.Name) {
			set["final:"+r.Name] = true
		}
	}
	if !d.Meta.Quiesced {
		set["not_quiescent"] = true
	}
	if len(d.doubleExec()) > 0 {
		set["double_execution"] = true
	}
	if bad, _ := d.appendCheck(); len(bad) > 0 {
		set["append_content_count"] = true
	}
	if bad, _ := d.retainUnits(); len(bad) > 0 {
		set["retain_without_units"] = true
	}
	return sortedKeys(set)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type interval struct {
	worker string
	pid    int
	start  time.Time
	end    time.Time
	seq    int64
}

// doubleExec lists operations executed by two process incarnations at overlapping times (G4.8 p.4).
// An interval without an end ends when its process was killed, or never.
func (d *runData) doubleExec() []string {
	killed := map[string]time.Time{}
	for _, k := range d.Kills {
		killed[fmt.Sprintf("%s/%d", k.WorkerID, k.Pid)] = k.At
	}
	far := time.Unix(math.MaxInt32, 0)
	byOp := map[string][]interval{}
	for _, e := range d.Exec {
		iv := interval{worker: e.WorkerID, pid: e.Pid, start: e.StartedAt, end: far, seq: e.Seq}
		if e.EndedAt != nil {
			iv.end = *e.EndedAt
		} else if t, ok := killed[fmt.Sprintf("%s/%d", e.WorkerID, e.Pid)]; ok {
			iv.end = t
		}
		for _, id := range e.OperationIDs {
			byOp[id] = append(byOp[id], iv)
		}
	}
	var out []string
	for _, id := range sortedOps(byOp) {
		ivs := byOp[id]
		for i := range ivs {
			for j := i + 1; j < len(ivs); j++ {
				a, b := ivs[i], ivs[j]
				if (a.worker != b.worker || a.pid != b.pid) && a.start.Before(b.end) && b.start.Before(a.end) {
					out = append(out, fmt.Sprintf("%s: exec %d on %s/%d and exec %d on %s/%d overlap", id, a.seq, a.worker, a.pid, b.seq, b.worker, b.pid))
				}
			}
		}
	}
	return out
}

func sortedOps(m map[string][]interval) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// appendCheck (G4.8 p.5): the content of every completed append is in its document exactly once;
// any other accepted or unknown append at most once.
func (d *runData) appendCheck() (bad []string, checked int) {
	for _, s := range d.Submits {
		if s.Kind != kindAppend || s.Outcome == "rejected" || len(s.Docs) == 0 {
			continue
		}
		needle := "(ref " + s.Marker + ".0)"
		n := 0
		for _, doc := range d.Docs {
			if doc.ID == s.Docs[0] && doc.Text != nil {
				n += strings.Count(*doc.Text, needle)
			}
		}
		checked++
		completed := false
		if op := d.opByID[s.OperationID]; op != nil && op.Status == "completed" {
			completed = true
		}
		if (completed && n != 1) || n > 1 {
			bad = append(bad, fmt.Sprintf("%s (%s, op %s completed=%t): %d occurrences", s.Marker, s.Outcome, s.OperationID, completed, n))
		}
	}
	return bad, checked
}

// retainUnits (G4.8 p.5): every document of a completed retain has a world or experience unit,
// except documents the run deletes (d-*).
func (d *runData) retainUnits() (bad []string, checked int) {
	has := map[string]bool{}
	for _, u := range d.Units {
		if u.Document != nil {
			has[u.BankID+"/"+*u.Document] = true
		}
	}
	seen := map[string]bool{}
	for _, op := range d.Ops {
		if op.OperationType != "retain" || op.Status != "completed" {
			continue
		}
		for _, doc := range op.DocIDs {
			key := op.BankID + "/" + doc
			if strings.HasPrefix(doc, "d-") || seen[key] {
				continue
			}
			seen[key] = true
			checked++
			if !has[key] {
				bad = append(bad, key)
			}
		}
	}
	sort.Strings(bad)
	return bad, checked
}

// settledDocs are the s-* and b-* documents whose every retain operation completed, by bank/doc.
func (d *runData) settledDocs() map[string]bool {
	state := map[string]bool{}
	for _, op := range d.Ops {
		if op.OperationType != "retain" || op.Parent {
			continue
		}
		for _, doc := range op.DocIDs {
			if !strings.HasPrefix(doc, "s-") && !strings.HasPrefix(doc, "b-") {
				continue
			}
			key := op.BankID + "/" + doc
			ok, seen := state[key]
			state[key] = (ok || !seen) && op.Status == "completed"
		}
	}
	return state
}

func (d *runData) unitsOf() map[string][]string {
	out := map[string][]string{}
	for _, u := range d.Units {
		if u.Document == nil {
			continue
		}
		key := u.BankID + "/" + *u.Document
		out[key] = append(out[key], u.FactType+"\t"+u.Text)
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// singleDocs (G4.8 p.5): the (document, fact_type, text) multiset of every single document settled
// in both runs is equal.
func singleDocs(a, b *runData) (bad []string, compared, skipped int) {
	sa, sb := a.settledDocs(), b.settledDocs()
	ua, ub := a.unitsOf(), b.unitsOf()
	keys := map[string]bool{}
	for k := range sa {
		keys[k] = true
	}
	for k := range sb {
		keys[k] = true
	}
	for _, k := range sortedKeys(keys) {
		if !sa[k] || !sb[k] {
			skipped++
			continue
		}
		compared++
		if !slices.Equal(ua[k], ub[k]) {
			bad = append(bad, fmt.Sprintf("%s: %d vs %d units", k, len(ua[k]), len(ub[k])))
		}
	}
	return bad, compared, skipped
}

func (d *runData) checks(control *runData, controls []*runData, controlKinds []string, accepted map[string]Accepted) RunVerdict {
	v := RunVerdict{Name: d.Name, Fleet: d.Meta.Fleet, Seed: d.Meta.Seed, Kinds: d.kinds(), OK: true}
	add := func(name string, ok bool, detail string) {
		v.Checks = append(v.Checks, Check{Name: name, OK: ok, Detail: detail})
		if !ok {
			v.OK = false
		}
	}
	add("run", d.Meta.Error == "", d.Meta.Error)
	add("kills", len(d.Meta.Kills) == len(d.Kills) && len(d.Kills) > 0, fmt.Sprintf("%d kills, %d logged", len(d.Meta.Kills), len(d.Kills)))
	var sampledRows []string
	for _, h := range d.Sampler.Invalids {
		if h.Samples > 0 && !slices.Contains(notKinds, h.Name) {
			sampledRows = append(sampledRows, fmt.Sprintf("%s in %d samples (max %d rows)", h.Name, h.Samples, h.MaxRows))
		}
	}
	add("p1_sampled_I1_I5", len(sampledRows) == 0, fmt.Sprintf("%d samples, %d errors; %s", d.Sampler.Samples, d.Sampler.Errors, strings.Join(sampledRows, "; ")))
	add("p1_sampler_alive", d.Sampler.Samples > 0 && d.Sampler.Errors*10 < d.Sampler.Samples, fmt.Sprintf("%d samples, %d errors", d.Sampler.Samples, d.Sampler.Errors))
	var final []string
	statusLog := "status_log_transitions not run"
	for _, r := range d.Final.Results {
		if r.Name == invariants.StatusLogName {
			statusLog = fmt.Sprintf("%d rows", r.Rows)
			add("p2_status_log", r.Rows == 0, statusLog+" "+strings.Join(r.Sample, "; "))
			continue
		}
		if r.Rows > 0 && r.Severity == invariants.Gate && !slices.Contains(notKinds, r.Name) {
			final = append(final, fmt.Sprintf("%s=%d", r.Name, r.Rows))
		}
	}
	if statusLog == "status_log_transitions not run" {
		add("p2_status_log", false, statusLog)
	}
	add("p1_final_invariants", len(final) == 0, strings.Join(final, ", "))
	maxStranded := 0
	for _, c := range controls {
		maxStranded = max(maxStranded, c.Meta.StrandedParent)
	}
	add("p3_quiescence", d.Meta.Quiesced, fmt.Sprintf("%.1fs after the last restart; parked %v", d.Meta.QuiesceSeconds, d.Meta.Parked))
	add("p3_stranded_parents_F11", d.Meta.StrandedParent <= maxStranded, fmt.Sprintf("%d (control max %d)", d.Meta.StrandedParent, maxStranded))
	dbl := d.doubleExec()
	add("p4_no_double_execution", len(dbl) == 0, fmt.Sprintf("%d exec rows; %s", len(d.Exec), strings.Join(first(dbl, 5), "; ")))
	sides, killed := map[string]int{}, map[string]int{}
	for _, e := range d.Exec {
		sides[e.Side]++
		if e.EndedAt == nil {
			killed[e.Side+":"+e.OperationType]++
		}
	}
	wantSides := []string{"python"}
	if d.Meta.Fleet != fleetPython {
		wantSides = append(wantSides, "go")
	}
	sidesOK := true
	for _, s := range wantSides {
		sidesOK = sidesOK && sides[s] > 0
	}
	add("p4_exec_log_sides", sidesOK, fmt.Sprintf("%v; killed in flight %v", sides, killed))
	ab, an := d.appendCheck()
	add("p5_append_once", len(ab) == 0, fmt.Sprintf("%d appends checked; %s", an, strings.Join(first(ab, 5), "; ")))
	rb, rn := d.retainUnits()
	add("p5_retain_has_units", len(rb) == 0, fmt.Sprintf("%d documents checked; %s", rn, strings.Join(first(rb, 5), "; ")))
	if control != nil {
		v.Control = control.Name
		sb, sc, ss := singleDocs(d, control)
		add("p5_single_docs_equal_control", len(sb) == 0 && sc > 0, fmt.Sprintf("%d documents compared, %d not settled in both; %s", sc, ss, strings.Join(first(sb, 5), "; ")))
		why := map[string]string{}
		for _, k := range v.Kinds {
			switch {
			case slices.Contains(controlKinds, k):
				why[k] = "also in the Python control"
			case accepted[k].ID != "" && d.explained(k, accepted[k].Explanation):
				why[k] = "accepted by " + accepted[k].ID + " (" + accepted[k].Explanation + ", Python repro)"
			default:
				v.NewKinds = append(v.NewKinds, k)
			}
		}
		add("p6_no_new_violation_kind", len(v.NewKinds) == 0, strings.Join(v.NewKinds, ", "))
		// p1/p2/p3/p4/p5 failures whose kinds are all findings of the original (p6) do not fail Go.
		for i := range v.Checks {
			c := &v.Checks[i]
			var ks, notes []string
			for _, k := range v.Kinds {
				if checkOfKind(k) == c.Name {
					ks = append(ks, k)
				}
			}
			if c.OK || len(ks) == 0 {
				continue
			}
			all := true
			for _, k := range ks {
				all = all && why[k] != ""
				notes = append(notes, k+": "+why[k])
			}
			if all {
				c.OK = true
				c.Detail += " (a finding of the original, G4.8 p.6: " + strings.Join(notes, "; ") + ")"
			}
		}
		v.OK = true
		for _, c := range v.Checks {
			v.OK = v.OK && c.OK
		}
	} else if d.Meta.Fleet != fleetPython {
		add("control", false, fmt.Sprintf("no Python control run with seed %d", d.Meta.Seed))
	}
	return v
}

// checkOfKind is the check a violation kind fails.
func checkOfKind(k string) string {
	switch {
	case strings.HasPrefix(k, "sampled:"):
		return "p1_sampled_I1_I5"
	case k == "final:"+invariants.StatusLogName:
		return "p2_status_log"
	case strings.HasPrefix(k, "final:"):
		return "p1_final_invariants"
	case k == "not_quiescent":
		return "p3_quiescence"
	case k == "double_execution":
		return "p4_no_double_execution"
	case k == "append_content_count":
		return "p5_append_once"
	case k == "retain_without_units":
		return "p5_retain_has_units"
	}
	return ""
}

// Accepted is one row of the accepted-findings file: a violation kind of the original that a
// deterministic Python repro shows, the deviation row that records it, and how a run explains it.
type Accepted struct {
	Kind        string
	ID          string
	Explanation string
}

// explanationRetriedRetain: every violating unit belongs to a document whose retain operation was
// retried (a kill between the unit commit and the facts_committed checkpoint).
const explanationRetriedRetain = "retried-retain"

func loadAccepted(path string) (map[string]Accepted, error) {
	out := map[string]Accepted{}
	if path == "" {
		return out, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for n, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 3 || f[2] != explanationRetriedRetain {
			return nil, fmt.Errorf("%s:%d: want kind<TAB>deviation id<TAB>%s", path, n+1, explanationRetriedRetain)
		}
		out[f[0]] = Accepted{Kind: f[0], ID: f[1], Explanation: f[2]}
	}
	return out, nil
}

// explained says whether every row of the final invariant behind kind has the explanation.
func (d *runData) explained(kind, explanation string) bool {
	name, ok := strings.CutPrefix(kind, "final:")
	if !ok || explanation != explanationRetriedRetain {
		return false
	}
	unitDoc := map[string]string{}
	for _, u := range d.Units {
		if u.Document != nil {
			unitDoc[u.ID] = u.BankID + "/" + *u.Document
		}
	}
	retried := map[string]bool{}
	for _, op := range d.Ops {
		if op.OperationType == "retain" && op.RetryCount > 0 {
			for _, doc := range op.DocIDs {
				retried[op.BankID+"/"+doc] = true
			}
		}
	}
	for _, r := range d.Final.Results {
		if r.Name != name {
			continue
		}
		if r.Rows == 0 || len(r.Sample) != r.Rows {
			return false
		}
		for _, row := range r.Sample {
			id, _, _ := strings.Cut(row, " | ")
			if doc, ok := unitDoc[id]; !ok || !retried[doc] {
				return false
			}
		}
		return true
	}
	return false
}

func first(xs []string, n int) []string {
	if len(xs) > n {
		return append(xs[:n:n], fmt.Sprintf("... %d more", len(xs)-n))
	}
	return xs
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	acceptedPath := fs.String("accepted", "", "accepted findings of the original (kind, deviation id, explanation), each backed by a repro")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("verify: want one directory holding the run directories")
	}
	root := fs.Arg(0)
	accepted, err := loadAccepted(*acceptedPath)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	var runs []*runData
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), "meta.json")); err != nil {
			continue
		}
		d, err := loadRun(filepath.Join(root, e.Name()))
		if err != nil {
			return err
		}
		runs = append(runs, d)
	}
	v := verifyRuns(runs, accepted)
	if err := writeJSON(filepath.Join(root, "verify.json"), v); err != nil {
		return err
	}
	for _, r := range v.Runs {
		status := "PASS"
		if !r.OK {
			status = "FAIL"
		}
		fmt.Printf("%s %-12s fleet=%-6s seed=%d control=%s kinds=%v\n", status, r.Name, r.Fleet, r.Seed, r.Control, r.Kinds)
		for _, c := range r.Checks {
			mark := "ok  "
			if !c.OK {
				mark = "FAIL"
			}
			fmt.Printf("    %s %-30s %s\n", mark, c.Name, c.Detail)
		}
	}
	fmt.Printf("hsstress verify: control kinds %v; %s\n", v.ControlKinds, map[bool]string{true: "PASS", false: "FAIL"}[v.OK])
	if !v.OK {
		return errors.New("verify failed")
	}
	return nil
}

// verifyRuns judges every run: controls (Python fleet) for their own record, the others against
// the control with their seed and the kinds of all controls.
func verifyRuns(runs []*runData, accepted map[string]Accepted) Verdict {
	var controls []*runData
	kinds := map[string]bool{}
	for _, r := range runs {
		if r.Meta.Fleet == fleetPython {
			controls = append(controls, r)
			for _, k := range r.kinds() {
				kinds[k] = true
			}
		}
	}
	v := Verdict{ControlKinds: sortedKeys(kinds), OK: len(controls) > 0}
	for _, c := range controls {
		v.Controls = append(v.Controls, c.Name)
	}
	for _, r := range runs {
		var control *runData
		if r.Meta.Fleet != fleetPython {
			for _, c := range controls {
				if c.Meta.Seed == r.Meta.Seed {
					control = c
				}
			}
		}
		rv := r.checks(control, controls, v.ControlKinds, accepted)
		if r.Meta.Fleet == fleetPython {
			// A control's violations are findings of the original; only a broken run fails it.
			rv.OK = rv.Checks[0].OK && rv.Checks[1].OK && rv.Checks[3].OK
		}
		v.OK = v.OK && rv.OK
		v.Runs = append(v.Runs, rv)
	}
	return v
}
