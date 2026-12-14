package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// handover8 runs the handover scenarios H1-H8 of plan phase 6 P6.2 on a mixed fleet: one database,
// Python and Go API servers (worker off) as writers, standalone Python and Go workers started and
// stopped in turn, the Go worker with the deployed claim (HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY).
// Each scenario runs twice: on the mixed fleet and on the Python control, where every Go role is
// played by Python with the same worker id and the same steps. The control is the plan's reference
// ("Python -> Python with the same stop"); the mixed run must end with the same operations, facts
// and observations, every operation executed to success once, and the invariants empty.

// h8Report is DIR/handover8.json.
type h8Report struct {
	GoBin     string       `json:"go_bin"`
	GoClaim   []string     `json:"go_claim"`
	Scenarios []h8Scenario `json:"scenarios"`
	Problems  []string     `json:"problems"`
	OK        bool         `json:"ok"`
}

type h8Scenario struct {
	Name       string            `json:"name"`
	What       string            `json:"what"`
	Bank       string            `json:"bank"`
	Ops        map[string]int    `json:"ops"`          // type:status:retry_count, mixed fleet
	ExecBySide map[string]int    `json:"exec_by_side"` // side:type, successful executions on the mixed fleet
	Facts      int               `json:"facts"`
	Obs        int               `json:"observations"`
	Notes      map[string]string `json:"notes,omitempty"`
	Problems   []string          `json:"problems,omitempty"`
	OK         bool              `json:"ok"`
}

// fleet8 is one fleet of a handover8 run: the mixed one, or the control (mixed=false).
type fleet8 struct {
	*run
	mixed   bool
	pyAPI   *member
	goAPI   *member // the control's is a second Python API
	workers map[string]*member
	goClaim []string
	notes   map[string]string
	reads   []readPair
	// ignore: processing rows of this worker id do not keep settle waiting (H5': the killed worker's row)
	ignore string
	hook   *hook8
}

var goClaimLine = regexp.MustCompile(`Worker claims only operation types ([a-z_, ]+) \(payloads`)

func cmdHandover8(args []string) error {
	fs := flag.NewFlagSet("handover8", flag.ContinueOnError)
	o := &runOpts{seed: 8, quiesce: 3 * time.Minute}
	fs.StringVar(&o.out, "out", "", "output directory (replaced)")
	fs.StringVar(&o.goBin, "go-bin", "", "hindsight-api built with -tags hsstress; hsfront and hswebhook next to it (default: build)")
	only := fs.String("only", "", "comma-separated scenario names (default: all)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.out == "" {
		return errors.New("handover8: --out is required")
	}
	ctx := context.Background()
	t, err := findTools(ctx, o.goBin)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(o.out); err != nil {
		return err
	}
	dir, err := filepath.Abs(o.out)
	if err != nil {
		return err
	}
	var want []h8Def
	for _, d := range slices.Concat(h8Defs, h8TaskDefs) {
		if *only == "" || slices.Contains(strings.Split(*only, ","), d.name) {
			want = append(want, d)
		}
	}
	if len(want) == 0 {
		return fmt.Errorf("handover8: no scenario matches %q", *only)
	}
	rep := h8Report{GoBin: t.goBin}
	results := map[bool]map[string]*h8State{}
	for _, mixed := range []bool{false, true} {
		name := map[bool]string{false: "control", true: "mixed"}[mixed]
		f := &fleet8{run: &run{o: o, t: t, dir: filepath.Join(dir, name), meta: Meta{Fleet: "handover8-" + name}}, mixed: mixed,
			workers: map[string]*member{}, notes: map[string]string{}}
		res, err := f.runAll(ctx, want)
		if terr := f.teardown8(); terr != nil && err == nil {
			err = terr
		}
		if err != nil {
			rep.Problems = append(rep.Problems, fmt.Sprintf("%s: %v", name, err))
			break
		}
		results[mixed] = res
		if mixed {
			rep.GoClaim = f.goClaim
		}
	}
	if len(rep.Problems) == 0 {
		for _, d := range want {
			rep.Scenarios = append(rep.Scenarios, judge(d, results[false][d.name], results[true][d.name], rep.GoClaim))
		}
	}
	rep.OK = len(rep.Problems) == 0
	for _, s := range rep.Scenarios {
		rep.OK = rep.OK && s.OK
		mark := "PASS"
		if !s.OK {
			mark = "FAIL"
		}
		fmt.Printf("%s %-14s ops=%v exec=%v facts=%d obs=%d %s %s\n", mark, s.Name, s.Ops, s.ExecBySide, s.Facts, s.Obs,
			fmtNotes(s.Notes), strings.Join(s.Problems, "; "))
	}
	for _, p := range rep.Problems {
		fmt.Println("FAIL", p)
	}
	if err := writeJSON(filepath.Join(dir, "handover8.json"), rep); err != nil {
		return err
	}
	if !rep.OK {
		return errors.New("handover8 failed")
	}
	fmt.Printf("hsstress handover8: PASS (%d scenarios; Go claim %s)\n", len(rep.Scenarios), strings.Join(rep.GoClaim, ","))
	return nil
}

func fmtNotes(m map[string]string) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	var out []string
	for _, k := range ks {
		out = append(out, k+"="+m[k])
	}
	return strings.Join(out, " ")
}

// h8State is what one fleet left in one scenario's bank.
type h8State struct {
	Ops      map[string]int      `json:"ops"`
	Facts    map[string]int      `json:"facts"` // document|fact_type|text
	Obs      map[string]int      `json:"observations"`
	Models   map[string]int      `json:"models,omitempty"`     // id|content|outcome|evidence|failed|history rows
	Results  map[string]int      `json:"results,omitempty"`    // result metadata of refreshes and deliveries
	Hooks    map[string]int      `json:"hooks,omitempty"`      // requests at the receiver: event|signature|reply|body
	Twice    map[string]int      `json:"hook_twice,omitempty"` // event -> deliveries the receiver got more than once
	Exec     map[string]int      `json:"exec_ok"`              // side:operation_type (Python logs a retain as batch_retain)
	Double   []string            `json:"double"`               // operations executed to success more than once
	NonTerm  []string            `json:"nonterminal"`          // operations not completed
	Notes    map[string]string   `json:"notes"`
	Reads    map[string][]string `json:"reads,omitempty"` // label -> the bodies read through the Go and the Python API
	StepErrs []string            `json:"step_errors,omitempty"`
	claim    []string
}

func (st *h8State) goClaims(typ string) bool { return slices.Contains(st.claim, typ) }

type h8Def struct {
	name, what string
	run        func(ctx context.Context, f *fleet8, bank string) error
	// expect checks the mixed fleet's executions; goClaimsCons says whether the Go claim has consolidation.
	expect func(st *h8State, goClaimsCons bool) []string
}

const (
	idGo = "familyclaw-go" // the Go worker's id (deploy/familyclaw/env/hindsight-go.env)
	idPy = "py-host"       // the Python worker's id (hostname in production)
)

func singleRetain(doc, text string) map[string]any {
	return map[string]any{"async": true, "items": []any{map[string]any{"content": text, "timestamp": "2026-06-01T10:00:00+01:00",
		"document_id": doc, "tags": []string{"topic:home"}, "observation_scopes": "shared"}}}
}

func appendRetain(doc, text string, i int) map[string]any {
	return map[string]any{"async": true, "items": []any{map[string]any{"content": text,
		"timestamp": fmt.Sprintf("2026-06-0%dT12:00:00+01:00", i+1), "document_id": doc, "update_mode": "append",
		"tags": []string{"session:" + doc}, "observation_scopes": "shared"}}}
}

var h8Facts = []string{
	"Anna Keller booked the garden shed repair in Munich for the third of March.",
	"Bruno Weiss renewed the household insurance contract in Vienna last April.",
	"Clara Novak organised the school trip to Graz for the second grade in May.",
	"David Moreau inspected the heating system of the flat in Lyon in June.",
	"Elena Rossi planned the birthday party for her daughter in Turin in July.",
	"Felix Braun bought a blue cargo bike for the family in Hamburg in August.",
}

func retains(bank string, docs ...string) []h8Req {
	var out []h8Req
	for i, d := range docs {
		out = append(out, h8Req{"POST", retainPath(bank), singleRetain(d, h8Facts[i%len(h8Facts)])})
	}
	return out
}

type h8Req struct {
	method, path string
	body         map[string]any
}

// Sides of a step: "go" is played by Python in the control.
const (
	sGo = "go"
	sPy = "python"
)

var h8Defs = []h8Def{
	{name: "H1", what: "Python API writes 3 async retains (no worker), the Go worker takes over, then Python",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.seq(ctx, f.write(sPy, retains(b, "h1-a", "h1-b", "h1-c")...), f.runW(sGo, idGo), f.runW(sPy, idPy))
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, map[string]bool{"python:retain": false})
		}},
	{name: "H2", what: "Go API writes 3 async retains (no worker), the Python worker takes over, then Go",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.seq(ctx, f.write(sGo, retains(b, "h2-a", "h2-b", "h2-c")...), f.runW(sPy, idPy), f.runW(sGo, idGo))
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:retain": true, "python:consolidation": true}, map[string]bool{"go:retain": false, "go:consolidation": false})
		}},
	{name: "H3-py-go", what: "three append-retains of one document pending from Python, folded at the Go claim",
		run: func(ctx context.Context, f *fleet8, b string) error {
			var reqs []h8Req
			for i := range 3 {
				reqs = append(reqs, h8Req{"POST", retainPath(b), appendRetain("h3-session", fmt.Sprintf("Turn %d: %s", i+1, h8Facts[i]), i)})
			}
			return f.seq(ctx, f.write(sPy, reqs...), f.runW(sGo, idGo), f.runW(sPy, idPy))
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, map[string]bool{"python:retain": false})
		}},
	{name: "H3-go-py", what: "three append-retains of one document pending from Go, folded at the Python claim",
		run: func(ctx context.Context, f *fleet8, b string) error {
			var reqs []h8Req
			for i := range 3 {
				reqs = append(reqs, h8Req{"POST", retainPath(b), appendRetain("h3-session", fmt.Sprintf("Turn %d: %s", i+1, h8Facts[i+3]), i)})
			}
			return f.seq(ctx, f.write(sGo, reqs...), f.runW(sPy, idPy), f.runW(sGo, idGo))
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:retain": true}, map[string]bool{"go:retain": false})
		}},
	{name: "H4-py-go", what: "Python parks a retain on an embeddings 500 (next_retry_at ahead), clock past it, Go retries",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.retryHandover(ctx, b, sPy, idPy, sGo, idGo)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, map[string]bool{"python:retain": false})
		}},
	{name: "H4-go-py", what: "Go parks a retain on an embeddings 500, clock past it, Python retries",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.retryHandover(ctx, b, sGo, idGo, sPy, idPy)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:retain": true}, map[string]bool{"go:retain": false})
		}},
	{name: "H5-go-py", what: "kill -9 of the Go worker in a held retain; Python starts with the same id, recovers and finishes it",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.crashHandover(ctx, b, "Quillfeather", sGo, idGo, sPy, idGo, false)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:retain": true}, map[string]bool{"go:retain": false})
		}},
	{name: "H5-py-go", what: "kill -9 of the Python worker in a held retain; Go starts with the same id, recovers and finishes it",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.crashHandover(ctx, b, "Quillfeather", sPy, idPy, sGo, idPy, false)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, map[string]bool{"python:retain": false})
		}},
	{name: "H5c-py-go", what: "kill -9 of the Python worker in a held consolidation; Go starts with the same id, recovers it (runs it once it claims consolidation)",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.crashHandover(ctx, b, "### New facts", sPy, idPy, sGo, idPy, false)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"python:retain": true}, nil)
		}},
	{name: "H5x-go-py", what: "H5': kill -9 of the Go worker in a held retain; Python with its own id leaves the row processing until decommission-worker",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.crashHandover(ctx, b, "Quillfeather", sGo, idGo, sPy, idPy, true)
		},
		expect: func(st *h8State, cons bool) []string {
			p := want(st, cons, false, map[string]bool{"python:retain": true}, map[string]bool{"go:retain": false})
			if st.Notes["stuck_before_decommission"] != "1" || st.Notes["released_by_decommission"] != "1" {
				p = append(p, fmt.Sprintf("H5': stuck %s, released %s; want 1 and 1", st.Notes["stuck_before_decommission"], st.Notes["released_by_decommission"]))
			}
			return p
		}},
	{name: "H6-py-go", what: "pending consolidation and graph_maintenance written by Python, handed to Go, then Python",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.queueHandover(ctx, b, sPy, idPy, sGo, idGo)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:graph_maintenance": true}, map[string]bool{"python:graph_maintenance": false})
		}},
	{name: "H6-go-py", what: "pending consolidation and graph_maintenance written by Go, handed to Python, then Go",
		run: func(ctx context.Context, f *fleet8, b string) error {
			return f.queueHandover(ctx, b, sGo, idGo, sPy, idPy)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:graph_maintenance": true, "python:consolidation": true},
				map[string]bool{"go:graph_maintenance": false})
		}},
	{name: "H7-py-go", what: "batch_retain parent written by Python, children run by Go; parent terminal, GET operation equal on both APIs",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.batchHandover(ctx, b, sPy, sGo, idGo) },
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, map[string]bool{"python:retain": false})
		}},
	{name: "H7-go-py", what: "batch_retain parent written by Go, children run by Python",
		run: func(ctx context.Context, f *fleet8, b string) error { return f.batchHandover(ctx, b, sGo, sPy, idPy) },
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, false, map[string]bool{"python:retain": true}, map[string]bool{"go:retain": false})
		}},
	{name: "H8", what: "llm_requests and bank_stats_cache written by one side read through the other side's API",
		run: func(ctx context.Context, f *fleet8, b string) error {
			if err := f.seq(ctx, f.write(sPy, retains(b, "h8-a", "h8-b")...), f.runW(sGo, idGo), f.runW(sPy, idPy)); err != nil {
				return err
			}
			return f.crossReads(ctx, b)
		},
		expect: func(st *h8State, cons bool) []string {
			return want(st, cons, true, map[string]bool{"go:retain": true}, nil)
		}},
}

// want checks successful executions by side:type on the mixed fleet: must[k] true means k ran at
// least once, false means it never ran. With cons (the Go claim has consolidation) and goFirst (Go
// runs the handed-over rows) Go must have run a consolidation; without cons it must have run none.
func want(st *h8State, cons, goFirst bool, must, mustNot map[string]bool) []string {
	var p []string
	for k, v := range must {
		if v && st.Exec[k] == 0 {
			p = append(p, k+" never ran")
		}
	}
	for k, v := range mustNot {
		if !v && st.Exec[k] > 0 {
			p = append(p, fmt.Sprintf("%s ran %d times", k, st.Exec[k]))
		}
	}
	if cons && goFirst && st.Exec["go:consolidation"] == 0 {
		p = append(p, "the Go claim has consolidation, but Go ran none")
	}
	if !cons && st.Exec["go:consolidation"] > 0 {
		p = append(p, "Go ran consolidation without claiming it")
	}
	return p
}

func judge(d h8Def, ctl, mix *h8State, goClaim []string) h8Scenario {
	s := h8Scenario{Name: d.name, What: d.what, Bank: bankOf(d.name), Notes: map[string]string{}}
	if ctl == nil || mix == nil {
		s.Problems = []string{"not run"}
		return s
	}
	s.Ops, s.ExecBySide, s.Facts, s.Obs = mix.Ops, mix.Exec, total(mix.Facts), total(mix.Obs)
	for k, v := range mix.Notes {
		s.Notes[k] = v
	}
	s.Problems = append(s.Problems, mix.StepErrs...)
	for _, e := range ctl.StepErrs {
		s.Problems = append(s.Problems, "control: "+e)
	}
	diff := func(what string, a, b map[string]int) {
		if !mapsEqual(a, b) {
			s.Problems = append(s.Problems, fmt.Sprintf("%s differ from the control: %s", what, mapDiff(a, b)))
		}
	}
	diff("operations", ctl.Ops, mix.Ops)
	diff("facts", ctl.Facts, mix.Facts)
	diff("observations", ctl.Obs, mix.Obs)
	diff("mental models", ctl.Models, mix.Models)
	diff("results", ctl.Results, mix.Results)
	diff("webhook requests", ctl.Hooks, mix.Hooks)
	diff("webhooks delivered more than once", ctl.Twice, mix.Twice)
	mix.claim = goClaim
	for _, st := range []*h8State{ctl, mix} {
		who := map[bool]string{true: "control: ", false: ""}[st == ctl]
		if len(st.Double) > 0 {
			s.Problems = append(s.Problems, who+"executed to success more than once: "+strings.Join(st.Double, ", "))
		}
		if len(st.NonTerm) > 0 {
			s.Problems = append(s.Problems, who+"not completed: "+strings.Join(st.NonTerm, ", "))
		}
	}
	for label, bodies := range mix.Reads {
		if len(bodies) != 2 || bodies[0] != bodies[1] {
			s.Problems = append(s.Problems, "read "+label+": the Python and Go APIs answer differently")
		} else {
			s.Notes["read_equal_"+label] = "yes"
		}
	}
	s.Problems = append(s.Problems, d.expect(mix, slices.Contains(goClaim, "consolidation"))...)
	s.OK = len(s.Problems) == 0
	return s
}

func total(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func mapDiff(a, b map[string]int) string {
	var out []string
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	for k := range keys {
		if a[k] != b[k] {
			out = append(out, fmt.Sprintf("%q control %d mixed %d", trunc(k, 80), a[k], b[k]))
		}
	}
	sort.Strings(out)
	return strings.Join(first(out, 6), "; ")
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func bankOf(name string) string { return "h8-" + strings.ToLower(name) }

func (f *fleet8) runAll(ctx context.Context, defs []h8Def) (map[string]*h8State, error) {
	if err := os.MkdirAll(filepath.Join(f.dir, "logs"), 0o755); err != nil {
		return nil, err
	}
	var err error
	if f.up, err = startUpstream(filepath.Join(f.dir, "proxy.jsonl"), f.o.seed, 1.0); err != nil {
		return nil, err
	}
	if f.hook, err = startHook8(); err != nil {
		return nil, err
	}
	if f.pg, err = startCluster(ctx, f.t, f.dir); err != nil {
		return nil, err
	}
	if f.db, err = pgx.Connect(ctx, f.pg.url); err != nil {
		return nil, err
	}
	if f.pyAPI, err = f.member8("api-python", sPy, "api"); err != nil {
		return nil, err
	}
	if err := f.pyAPI.start(ctx); err != nil {
		return nil, err
	}
	if err := installHarness(ctx, f.db, f.t.root); err != nil {
		return nil, err
	}
	goAPISide := sPy
	if f.mixed {
		goAPISide = sGo
	}
	if f.goAPI, err = f.member8("api-go", goAPISide, "api"); err != nil {
		return nil, err
	}
	if err := f.goAPI.start(ctx); err != nil {
		return nil, err
	}
	f.apis = []*member{f.pyAPI, f.goAPI}
	if f.mixed {
		if err := f.seq(ctx, f.start(sGo, idGo), f.stop(sGo, idGo)); err != nil {
			return nil, err
		}
	}
	out := map[string]*h8State{}
	for _, d := range defs {
		b := bankOf(d.name)
		fmt.Printf("hsstress handover8: %s %s\n", map[bool]string{true: "mixed  ", false: "control"}[f.mixed], d.name)
		f.notes = map[string]string{}
		st := &h8State{}
		if err := f.call8(ctx, f.pyAPI, "PUT", "/v1/default/banks/"+b, map[string]any{"mission": "handover"}); err != nil {
			return nil, err
		}
		if err := d.run(ctx, f, b); err != nil {
			st.StepErrs = append(st.StepErrs, err.Error())
		}
		for _, m := range f.workers {
			_ = m.stop()
		}
		if err := f.collect8(ctx, b, st); err != nil {
			return nil, err
		}
		if err := f.collectTasks8(ctx, b, st); err != nil {
			return nil, err
		}
		st.Notes = f.notes
		out[d.name] = st
	}
	suite, err := invariants.LoadSuite(filepath.Join(f.t.root, "harness", "sql"))
	if err != nil {
		return nil, err
	}
	rep, err := invariants.Run(ctx, f.db, suite, invariants.Options{Phase: invariants.PhaseAfterQuiescence, VectorIndexes: true,
		Schemas: []string{"public"}, Samples: 10})
	if err != nil {
		return nil, err
	}
	_ = writeJSON(filepath.Join(f.dir, "invariants.json"), rep)
	var bad []string
	for _, r := range rep.Results {
		if r.Rows > 0 && r.Severity == invariants.Gate {
			bad = append(bad, fmt.Sprintf("%s=%d %v", r.Name, r.Rows, r.Sample))
		}
	}
	_ = writeJSON(filepath.Join(f.dir, "states.json"), out)
	if len(bad) > 0 {
		return nil, fmt.Errorf("invariants: %s", strings.Join(bad, "; "))
	}
	return out, nil
}

func (f *fleet8) teardown8() error {
	var err error
	for _, m := range f.workers {
		err = errors.Join(err, m.stop())
	}
	f.workers = nil
	if f.hook != nil {
		f.hook.close()
	}
	return errors.Join(err, f.teardown())
}

// member8 is a process of the fleet; side is the real side (the control passes python for Go roles).
func (f *fleet8) member8(name, side, role string) (*member, error) {
	extra := []string{"HINDSIGHT_API_WORKER_MAX_SLOTS", "1", "HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS", "0",
		"HINDSIGHT_API_CONSOLIDATION_LLM_PARALLELISM", "1", "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER", "text"}
	if role == "api" {
		extra = append(extra, "HINDSIGHT_API_WORKER_ENABLED", "false")
	}
	if side == sGo {
		extra = append(extra, "HSSTRESS_GO_CLAIM", "", "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY", "true",
			"HINDSIGHT_GO_SERVE_MCP", "false")
	}
	return f.newMember(name, side, role, extra...)
}

// worker is the standalone worker playing side with worker id id (Python in the control).
func (f *fleet8) worker(side, id string) (*member, error) {
	real := side
	if !f.mixed {
		real = sPy
	}
	key := real + "/" + id
	if m, ok := f.workers[key]; ok {
		return m, nil
	}
	m, err := f.member8(id, real, "worker")
	if err != nil {
		return nil, err
	}
	f.workers[key] = m
	return m, nil
}

type step8 func(ctx context.Context) error

func (f *fleet8) seq(ctx context.Context, steps ...step8) error {
	for _, s := range steps {
		if err := s(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (f *fleet8) api(side string) *member {
	if side == sGo {
		return f.goAPI
	}
	return f.pyAPI
}

func (f *fleet8) call8(ctx context.Context, api *member, method, path string, body map[string]any) error {
	f.apiURL = api.url()
	var b any
	if body != nil {
		b = body
	}
	st, resp, err := f.call(ctx, method, path, b)
	if err != nil || st/100 != 2 {
		return fmt.Errorf("%s %s via %s: %d %s %v", method, path, api.Name, st, trunc(string(resp), 300), err)
	}
	return nil
}

func (f *fleet8) write(side string, reqs ...h8Req) step8 {
	return func(ctx context.Context) error {
		for _, r := range reqs {
			if err := f.call8(ctx, f.api(side), r.method, r.path, r.body); err != nil {
				return err
			}
		}
		return nil
	}
}

func (f *fleet8) start(side, id string) step8 {
	return func(ctx context.Context) error {
		m, err := f.worker(side, id)
		if err != nil {
			return err
		}
		if err := m.start(ctx); err != nil {
			return err
		}
		if m.Side == sGo && f.goClaim == nil {
			f.goClaim = readGoClaim(filepath.Join(f.dir, "logs", fmt.Sprintf("%s-%d.log", m.Name, m.starts)))
		}
		return nil
	}
}

func readGoClaim(log string) []string {
	for range 50 {
		b, _ := os.ReadFile(log)
		if m := goClaimLine.FindSubmatch(b); m != nil {
			return strings.Split(string(m[1]), ", ")
		}
		time.Sleep(100 * time.Millisecond)
	}
	return []string{"?"}
}

func (f *fleet8) stop(side, id string) step8 {
	return func(context.Context) error {
		m, err := f.worker(side, id)
		if err != nil {
			return err
		}
		return m.stop()
	}
}

// runW starts the worker, waits until the bank has nothing it can claim and nothing processing, and
// stops it.
func (f *fleet8) runW(side, id string) step8 {
	return func(ctx context.Context) error {
		if err := f.start(side, id)(ctx); err != nil {
			return err
		}
		m, _ := f.worker(side, id)
		var types []string
		if m.Side == sGo {
			types = f.goClaim
		}
		werr := f.settle(ctx, types)
		return errors.Join(werr, m.stop())
	}
}

// settle waits for three polls in a row with no processing row and no claimable row of types (nil:
// every type) in the whole database.
func (f *fleet8) settle(ctx context.Context, types []string) error {
	deadline := time.Now().Add(f.o.quiesce)
	calm := 0
	for time.Now().Before(deadline) {
		var proc, claimable int
		if err := f.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'processing' AND worker_id IS DISTINCT FROM $2),
			count(*) FILTER (WHERE status = 'pending' AND task_payload IS NOT NULL AND (next_retry_at IS NULL OR next_retry_at <= now())
				AND ($1::text[] IS NULL OR operation_type = ANY($1)))
			FROM public.async_operations`, types, f.ignore).Scan(&proc, &claimable); err != nil {
			return err
		}
		if proc == 0 && claimable == 0 {
			calm++
			if calm == 3 {
				return nil
			}
		} else {
			calm = 0
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("not settled within %s (claim %v)", f.o.quiesce, types)
}

func (f *fleet8) waitSQL(ctx context.Context, what, q string, args ...any) error {
	deadline := time.Now().Add(f.o.quiesce)
	for time.Now().Before(deadline) {
		var ok bool
		if err := f.db.QueryRow(ctx, q, args...).Scan(&ok); err != nil {
			return err
		}
		if ok {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s", what)
}

// retryHandover: the first worker parks a retain after an embeddings 500 (retry_count 1,
// next_retry_at ahead); the clock moves past it and the other worker runs the retry.
func (f *fleet8) retryHandover(ctx context.Context, b, firstSide, firstID, otherSide, otherID string) error {
	if err := f.start(firstSide, firstID)(ctx); err != nil {
		return err
	}
	f.up.setFaults(true)
	err := f.seq(ctx, f.write(sPy, retains(b, "h4-a")...),
		func(ctx context.Context) error {
			return f.waitSQL(ctx, "a parked retain", `SELECT EXISTS (SELECT 1 FROM public.async_operations WHERE bank_id = $1
				AND operation_type = 'retain' AND status = 'pending' AND retry_count > 0 AND next_retry_at > now())`, b)
		})
	f.up.setFaults(false)
	if serr := f.stop(firstSide, firstID)(ctx); err == nil {
		err = serr
	}
	if err != nil {
		return err
	}
	var parked string
	if err := f.db.QueryRow(ctx, `SELECT string_agg(operation_type || ' retry_count=' || retry_count, ',') FROM public.async_operations
		WHERE bank_id = $1 AND status = 'pending' AND next_retry_at > now()`, b).Scan(&parked); err != nil {
		return err
	}
	f.notes["parked"] = parked
	if _, err := f.db.Exec(ctx, `UPDATE public.async_operations SET next_retry_at = now()
		WHERE bank_id = $1 AND status = 'pending' AND next_retry_at > now()`, b); err != nil {
		return err
	}
	return f.seq(ctx, f.runW(otherSide, otherID), f.runW(firstSide, firstID))
}

// crashHandover: hold the upstream request containing match, let the first worker take it, kill -9,
// then start the other side under nextID. With stuck, nextID differs from the killed worker's id:
// the row must stay processing until hindsight-admin decommission-worker releases it.
func (f *fleet8) crashHandover(ctx context.Context, b, match, firstSide, firstID, nextSide, nextID string, stuck bool) error {
	f.up.setHold(match)
	defer f.up.setHold("")
	victim, err := f.worker(firstSide, firstID)
	if err != nil {
		return err
	}
	if err := f.start(firstSide, firstID)(ctx); err != nil {
		return err
	}
	text := h8Facts[0]
	if match == "Quillfeather" {
		text = "Quillfeather the cat sleeps on the south balcony of the family flat every afternoon."
	}
	if err := f.write(sPy, h8Req{"POST", retainPath(b), singleRetain("h5-a", text)})(ctx); err != nil {
		return err
	}
	if err := f.up.waitHeld(ctx, f.o.quiesce); err != nil {
		return err
	}
	if err := f.waitSQL(ctx, "the held operation processing", `SELECT EXISTS (SELECT 1 FROM public.async_operations
		WHERE bank_id = $1 AND status = 'processing' AND worker_id = $2)`, b, firstID); err != nil {
		return err
	}
	var held string
	if err := f.db.QueryRow(ctx, `SELECT string_agg(operation_type, ',') FROM public.async_operations
		WHERE bank_id = $1 AND status = 'processing'`, b).Scan(&held); err != nil {
		return err
	}
	f.notes["killed_in"] = held
	if _, err := victim.kill(); err != nil {
		return err
	}
	f.up.setHold("")
	if !stuck {
		return f.seq(ctx, f.runW(nextSide, nextID), f.runW(sPy, idPy), f.runW(sGo, idGo))
	}
	f.ignore = firstID
	err = f.runW(nextSide, nextID)(ctx)
	f.ignore = ""
	if err != nil {
		return err
	}
	var n int
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM public.async_operations WHERE bank_id = $1 AND status = 'processing' AND worker_id = $2`,
		b, firstID).Scan(&n); err != nil {
		return err
	}
	f.notes["stuck_before_decommission"] = itoa(n)
	if err := f.decommission(ctx, firstID); err != nil {
		return err
	}
	if err := f.db.QueryRow(ctx, `SELECT count(*) FROM public.async_operations WHERE bank_id = $1 AND status = 'pending'
		AND operation_type = 'retain'`, b).Scan(&n); err != nil {
		return err
	}
	f.notes["released_by_decommission"] = itoa(n)
	return f.seq(ctx, f.runW(nextSide, nextID), f.runW(sGo, idGo))
}

// decommission runs Python's hindsight-admin decommission-worker on the fleet's database.
func (f *fleet8) decommission(ctx context.Context, id string) error {
	env, err := f.env("admin", sPy, 0)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(f.t.refPy), "hindsight-admin"), "decommission-worker", id, "--yes")
	cmd.Env = setEnv(env, "HINDSIGHT_API_DATABASE_URL", f.pg.url)
	out, err := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(f.dir, "logs", "decommission-"+id+".log"), out, 0o644)
	if err != nil {
		return fmt.Errorf("hindsight-admin decommission-worker %s: %w: %s", id, err, trunc(string(out), 300))
	}
	return nil
}

// queueHandover: a retained document is deleted (graph_maintenance) and a consolidation is asked
// for, both through the writer's API with no worker running; the other side runs them first. The
// queue is drained before, so the asked consolidation is a row of its own on both fleets.
func (f *fleet8) queueHandover(ctx context.Context, b, writer, writerID, other, otherID string) error {
	return f.seq(ctx, f.write(writer, retains(b, "h6-keep", "h6-gone")...), f.runW(writer, writerID), f.runW(other, otherID),
		f.write(writer, h8Req{"DELETE", "/v1/default/banks/" + b + "/documents/h6-gone", nil},
			h8Req{"POST", retainPath(b), singleRetain("h6-new", h8Facts[4])},
			h8Req{"POST", "/v1/default/banks/" + b + "/consolidate", map[string]any{}}),
		f.runW(other, otherID), f.runW(writer, writerID))
}

// batchHandover: an async batch retain of three documents (a batch_retain parent with children)
// written through writer's API is run by runner; the parent's GET is read through both APIs.
func (f *fleet8) batchHandover(ctx context.Context, b, writer, runner, runnerID string) error {
	var items []any
	for i, d := range []string{"h7-a", "h7-b", "h7-c"} {
		items = append(items, map[string]any{"content": h8Facts[i+1], "timestamp": "2026-06-02T10:00:00+01:00", "document_id": d})
	}
	if err := f.write(writer, h8Req{"POST", retainPath(b), map[string]any{"async": true, "items": items}})(ctx); err != nil {
		return err
	}
	otherID := idPy
	if runnerID == idPy {
		otherID = idGo
	}
	other := sPy
	if runner == sPy {
		other = sGo
	}
	if err := f.seq(ctx, f.runW(runner, runnerID), f.runW(other, otherID)); err != nil {
		return err
	}
	var parent string
	err := f.db.QueryRow(ctx, `SELECT operation_id::text FROM public.async_operations WHERE bank_id = $1 AND operation_type = 'batch_retain'`, b).Scan(&parent)
	if err != nil {
		return fmt.Errorf("batch_retain parent: %w", err)
	}
	return f.readBoth(ctx, "/v1/default/banks/"+b+"/operations/"+parent, "batch-parent")
}

// crossReads: llm_requests rows (Go's retains, Python's consolidation) read through both APIs, and
// the stats cache written by one API's first read and served to the other.
func (f *fleet8) crossReads(ctx context.Context, b string) error {
	if err := f.readBoth(ctx, "/v1/default/banks/"+b+"/llm-requests", "llm-requests"); err != nil {
		return err
	}
	return f.readBoth(ctx, "/v1/default/banks/"+b+"/stats", "stats")
}

func (f *fleet8) readBoth(ctx context.Context, path, label string) error {
	var bodies []string
	for _, api := range []*member{f.goAPI, f.pyAPI} {
		f.apiURL = api.url()
		st, b, err := f.call(ctx, "GET", path, nil)
		if err != nil || st != 200 {
			return fmt.Errorf("GET %s via %s: %d %v", path, api.Name, st, err)
		}
		bodies = append(bodies, canonJSON(b))
		_ = os.WriteFile(filepath.Join(f.dir, "logs", fmt.Sprintf("read-%s-%s.json", label, api.Name)), b, 0o644)
	}
	if f.mixed {
		f.reads = append(f.reads, readPair{label: label, bodies: bodies})
	}
	return nil
}

type readPair struct {
	label  string
	bodies []string
}

func canonJSON(b []byte) string {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return string(b)
	}
	out, _ := json.Marshal(v)
	return string(bytes.TrimSpace(out))
}

// collect8 reads what the fleet left in bank b.
func (f *fleet8) collect8(ctx context.Context, b string, st *h8State) error {
	st.Ops, st.Facts, st.Obs, st.Exec = map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	count := func(m map[string]int, q string) error {
		rows, err := f.db.Query(ctx, q, b)
		if err != nil {
			return err
		}
		ks, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, k := range ks {
			m[k]++
		}
		return nil
	}
	if err := count(st.Ops, `SELECT operation_type || ':' || status || ':' || retry_count FROM public.async_operations WHERE bank_id = $1`); err != nil {
		return err
	}
	if err := count(st.Facts, `SELECT coalesce(document_id, '-') || '|' || fact_type || '|' || text FROM public.memory_units
		WHERE bank_id = $1 AND fact_type IN ('world', 'experience')`); err != nil {
		return err
	}
	if err := count(st.Obs, `SELECT text FROM public.memory_units WHERE bank_id = $1 AND fact_type = 'observation'`); err != nil {
		return err
	}
	if err := count(st.Exec, `SELECT e.side || ':' || CASE e.operation_type WHEN 'batch_retain' THEN 'retain' ELSE e.operation_type END
		FROM harness._exec_log e
		WHERE e.outcome = 'ok' AND EXISTS (SELECT 1 FROM public.async_operations o WHERE o.operation_id = ANY(e.operation_ids) AND o.bank_id = $1)`); err != nil {
		return err
	}
	rows, err := f.db.Query(ctx, `SELECT o.operation_type || ' ' || o.operation_id || ' x' || count(*) FROM harness._exec_log e
		JOIN public.async_operations o ON o.operation_id = ANY(e.operation_ids)
		WHERE o.bank_id = $1 AND e.outcome = 'ok' GROUP BY o.operation_type, o.operation_id HAVING count(*) > 1`, b)
	if err != nil {
		return err
	}
	if st.Double, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	rows, err = f.db.Query(ctx, `SELECT operation_type || ' ' || operation_id || ' ' || status FROM public.async_operations
		WHERE bank_id = $1 AND status <> 'completed' AND NOT (operation_type = 'consolidation' AND status = 'cancelled')`, b)
	if err != nil {
		return err
	}
	if st.NonTerm, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return err
	}
	if f.mixed {
		st.Reads = map[string][]string{}
		for _, r := range f.reads {
			st.Reads[r.label] = r.bodies
		}
		f.reads = nil
	}
	return nil
}
