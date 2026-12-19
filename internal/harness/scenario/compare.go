package scenario

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// RunFile is run.json in a scenario run directory.
type RunFile struct {
	Result
	Profile string        `json:"profile"`
	Server  string        `json:"server"`
	Mode    string        `json:"mode"`
	Misses  int           `json:"misses"`
	Proxy   *replay.Stats `json:"proxy,omitempty"`
	Error   string        `json:"error,omitempty"`
	// Perturbation is the server env a refpatch proof run added (P0.21); empty otherwise.
	Perturbation map[string]string `json:"perturbation,omitempty"`
}

// LoadRun reads dir/run.json.
func LoadRun(dir string) (*RunFile, error) {
	var rf RunFile
	b, err := os.ReadFile(filepath.Join(dir, "run.json"))
	if err != nil {
		return nil, err
	}
	return &rf, json.Unmarshal(b, &rf)
}

// Diff is one difference between two runs.
type Diff struct {
	Step  string   `json:"step"`
	What  string   `json:"what"` // run | steps | status | request | response | webhooks | requests | dump | misses
	Lines []string `json:"lines"`
}

// PairReport compares two runs of one scenario.
type PairReport struct {
	A         string `json:"a"`
	B         string `json:"b"`
	Identical bool   `json:"identical"`
	Diffs     []Diff `json:"diffs,omitempty"`
	Accepted  []Diff `json:"accepted,omitempty"` // known differences (tables.yaml accepted_steps)
}

func (p *PairReport) add(step, what string, lines ...string) {
	if len(lines) > 0 {
		p.Diffs = append(p.Diffs, Diff{Step: step, What: what, Lines: lines})
	}
}

// Compare compares the scenario run directories a and b: run outcome and misses, step list, status
// and normalised bodies of every http step (14 §8.4), webhook deliveries, the multiset of proxy
// requests (endpoint, key) per step (14 §7.7), and every dump with hsdump's differ.
func Compare(a, b string, cfg *dump.Config) (*PairReport, error) {
	rep := &PairReport{A: a, B: b}
	ra, err := LoadRun(a)
	if err != nil {
		return nil, err
	}
	rb, err := LoadRun(b)
	if err != nil {
		return nil, err
	}
	for _, x := range []struct {
		dir string
		rf  *RunFile
	}{{a, ra}, {b, rb}} {
		if x.rf.Error != "" {
			rep.add("", "run", fmt.Sprintf("%s failed: %s", x.dir, x.rf.Error))
		}
		if x.rf.Misses > 0 {
			rep.add("", "misses", fmt.Sprintf("%s: %d replay misses (misses.jsonl)", x.dir, x.rf.Misses))
		}
	}
	if ra.Scenario != rb.Scenario {
		rep.add("", "run", fmt.Sprintf("scenario %q vs %q", ra.Scenario, rb.Scenario))
	}
	if ra.Error != "" || rb.Error != "" {
		return rep, nil
	}
	na, nb := stepNames(ra), stepNames(rb)
	if !slices.Equal(na, nb) {
		rep.add("", "steps", fmt.Sprintf("steps differ:\n  a: %v\n  b: %v", na, nb))
	}
	for i := range min(len(ra.Steps), len(rb.Steps)) {
		sa, sb := ra.Steps[i], rb.Steps[i]
		if sa.Name != sb.Name {
			break
		}
		if err := compareStep(rep, a, b, sa, sb, cfg); err != nil {
			return nil, err
		}
	}
	if err := compareRequests(rep, a, b); err != nil {
		return nil, err
	}
	if ra.FinalDump != "" || rb.FinalDump != "" {
		if err := compareDumps(rep, "final", filepath.Join(a, ra.FinalDump), filepath.Join(b, rb.FinalDump), ra.FinalDump != "" && rb.FinalDump != "", cfg); err != nil {
			return nil, err
		}
	}
	if ra.Scenario == rb.Scenario {
		kept := rep.Diffs[:0]
		for _, d := range rep.Diffs {
			if cfg.Accepted(ra.Scenario, d.Step, d.What) {
				rep.Accepted = append(rep.Accepted, d)
			} else {
				kept = append(kept, d)
			}
		}
		rep.Diffs = kept
	}
	rep.Identical = len(rep.Diffs) == 0
	return rep, nil
}

func stepNames(rf *RunFile) []string {
	out := make([]string, len(rf.Steps))
	for i, s := range rf.Steps {
		out[i] = s.Name
	}
	return out
}

func compareStep(rep *PairReport, a, b string, sa, sb *StepResult, cfg *dump.Config) error {
	name := sa.Name
	if sa.Kind == KindHTTP {
		ea, err := loadExchange(filepath.Join(a, "steps", name, "exchange.json"))
		if err != nil {
			return err
		}
		eb, err := loadExchange(filepath.Join(b, "steps", name, "exchange.json"))
		if err != nil {
			return err
		}
		if ea.Status != eb.Status {
			rep.add(name, "status", fmt.Sprintf("%d vs %d", ea.Status, eb.Status))
		}
		rep.add(name, "request", dump.CompareResponses("REQUEST "+ea.Path, ea.NormReq, eb.NormReq, cfg)...)
		rep.add(name, "response", dump.CompareResponses(ea.Method+" "+ea.Path, ea.NormBody, eb.NormBody, cfg)...)
	}
	wa, err := loadLines(filepath.Join(a, "steps", name, "webhooks.jsonl"))
	if err != nil {
		return err
	}
	wb, err := loadLines(filepath.Join(b, "steps", name, "webhooks.jsonl"))
	if err != nil {
		return err
	}
	if len(wa) != len(wb) {
		rep.add(name, "webhooks", fmt.Sprintf("%d vs %d deliveries", len(wa), len(wb)))
	} else {
		for i := range wa {
			for _, d := range dump.CompareResponses("WEBHOOK", wa[i], wb[i], cfg) {
				rep.add(name, "webhooks", fmt.Sprintf("delivery %d: %s", i+1, d))
			}
		}
	}
	if sa.Dump != "" || sb.Dump != "" {
		return compareDumps(rep, name, filepath.Join(a, sa.Dump), filepath.Join(b, sb.Dump), sa.Dump != "" && sb.Dump != "", cfg)
	}
	return nil
}

func compareDumps(rep *PairReport, step, a, b string, both bool, cfg *dump.Config) error {
	if !both {
		rep.add(step, "dump", "dump present in one run only")
		return nil
	}
	da, err := dump.LoadResult(a)
	if err != nil {
		return err
	}
	db, err := dump.LoadResult(b)
	if err != nil {
		return err
	}
	r, err := dump.Diff(da, db, cfg)
	if err != nil {
		return err
	}
	if !r.Empty() {
		rep.add(step, "dump", r.Lines...)
	}
	return nil
}

type loadedExchange struct {
	Method, Path      string
	Status            int
	NormReq, NormBody any
}

func loadExchange(path string) (*loadedExchange, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Method   string          `json:"method"`
		Path     string          `json:"path"`
		Status   int             `json:"status"`
		NormReq  json.RawMessage `json:"normalized_request"`
		NormBody json.RawMessage `json:"normalized_body"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ex := &loadedExchange{Method: raw.Method, Path: raw.Path, Status: raw.Status}
	if raw.NormBody == nil {
		return nil, fmt.Errorf("%s: not normalised (the run stopped before the next quiescent point)", path)
	}
	if ex.NormBody, err = jcs.Decode(raw.NormBody); err != nil {
		return nil, err
	}
	if raw.NormReq != nil {
		if ex.NormReq, err = jcs.Decode(raw.NormReq); err != nil {
			return nil, err
		}
	}
	return ex, nil
}

func loadLines(path string) ([]any, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []any
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		v, err := jcs.Decode(line)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// requestMultisets reads the proxy's session.jsonl: step -> "endpoint key" -> count. Requests of
// every server start share the pseudo-step "startup".
func requestMultisets(dir string) (map[string]map[string]int, error) {
	out := map[string]map[string]int{}
	f, err := os.Open(filepath.Join(dir, "session.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	for sc.Scan() {
		var e replay.LogEntry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		if out[e.Step] == nil {
			out[e.Step] = map[string]int{}
		}
		out[e.Step][e.Endpoint+" "+e.Key]++
	}
	return out, sc.Err()
}

func compareRequests(rep *PairReport, a, b string) error {
	ma, err := requestMultisets(a)
	if err != nil {
		return err
	}
	mb, err := requestMultisets(b)
	if err != nil {
		return err
	}
	steps := map[string]bool{}
	for s := range ma {
		steps[s] = true
	}
	for s := range mb {
		steps[s] = true
	}
	names := make([]string, 0, len(steps))
	for s := range steps {
		names = append(names, s)
	}
	slices.Sort(names)
	for _, s := range names {
		var lines []string
		keys := map[string]bool{}
		for k := range ma[s] {
			keys[k] = true
		}
		for k := range mb[s] {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		slices.Sort(sorted)
		for _, k := range sorted {
			if ma[s][k] != mb[s][k] {
				lines = append(lines, fmt.Sprintf("%s: %d vs %d", k, ma[s][k], mb[s][k]))
			}
		}
		rep.add(s, "requests", lines...)
	}
	return nil
}

// Summary is report.json of hsrun repeat/compare.
type Summary struct {
	Identical bool          `json:"identical"`
	Misses    int           `json:"misses"`
	Runs      []string      `json:"runs"`
	Errors    []string      `json:"errors,omitempty"`
	Pairs     []*PairReport `json:"pairs"`
}

// Text renders the differences for a terminal.
func (s *Summary) Text() string {
	var b strings.Builder
	for _, e := range s.Errors {
		fmt.Fprintf(&b, "error: %s\n", e)
	}
	for _, p := range s.Pairs {
		if p.Identical {
			continue
		}
		fmt.Fprintf(&b, "%s vs %s:\n", p.A, p.B)
		for _, d := range p.Diffs {
			fmt.Fprintf(&b, "  [%s] %s\n", d.What, d.Step)
			for _, l := range d.Lines {
				fmt.Fprintf(&b, "    %s\n", strings.ReplaceAll(l, "\n", "\n    "))
			}
		}
	}
	fmt.Fprintf(&b, "identical: %t, misses: %d, runs: %d, pairs: %d\n", s.Identical, s.Misses, len(s.Runs), len(s.Pairs))
	return b.String()
}
