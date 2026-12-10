package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

func TestPlanDeterministicAndMixed(t *testing.T) {
	a, b := Plan(3, 1000), Plan(3, 1000)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Fatal("same seed, different plans")
	}
	if c, _ := json.Marshal(Plan(4, 1000)); string(c) == string(ja) {
		t.Fatal("different seeds, same plan")
	}
	if len(a) != 1000 {
		t.Fatalf("%d tasks", len(a))
	}
	kinds := map[string]int{}
	appendsPerDoc := map[string]int{}
	scoped, unscoped := 0, 0
	for i, task := range a {
		kinds[task.Kind]++
		if i > 0 && task.At < a[i-1].At {
			t.Fatal("not ordered by At")
		}
		if task.Kind == kindAppend {
			appendsPerDoc[task.Docs[0]]++
		}
		if task.Kind == kindConsolidate {
			if _, ok := task.Body["observation_scopes"]; ok {
				scoped++
			} else {
				unscoped++
			}
		}
	}
	for _, k := range []string{kindSingle, kindBatch, kindAppend, kindReplace, kindDelete, kindConsolidate} {
		if kinds[k] == 0 {
			t.Errorf("no %s task: %v", k, kinds)
		}
	}
	if len(appendsPerDoc) != appendDocs {
		t.Errorf("append documents %v", appendsPerDoc)
	}
	for d, n := range appendsPerDoc {
		if n != appendsEach {
			t.Errorf("%s: %d appends", d, n)
		}
	}
	if scoped == 0 || unscoped == 0 {
		t.Errorf("consolidation scoped %d unscoped %d", scoped, unscoped)
	}
}

func TestScheduleSpacing(t *testing.T) {
	ks := Schedule(1, 10, 4)
	if len(ks) != 10 {
		t.Fatal(len(ks))
	}
	prev := 0.0
	for _, k := range ks {
		if d := k.At - prev; d < 10 || d > 30 {
			t.Errorf("gap %.1f", d)
		}
		if k.Victim < 0 || k.Victim >= 4 {
			t.Errorf("victim %d", k.Victim)
		}
		prev = k.At
	}
	if !reflect.DeepEqual(ks, Schedule(1, 10, 4)) {
		t.Error("not deterministic")
	}
}

func ts(sec int) time.Time { return time.Date(2026, 12, 10, 12, 0, sec, 0, time.UTC) }
func tp(sec int) *time.Time {
	t := ts(sec)
	return &t
}

func TestDoubleExec(t *testing.T) {
	d := &runData{
		Exec: []ExecRow{
			{Seq: 1, OperationIDs: []string{"op1"}, WorkerID: "go-1", Pid: 10, StartedAt: ts(0), EndedAt: nil},   // killed at 5
			{Seq: 2, OperationIDs: []string{"op1"}, WorkerID: "go-1", Pid: 11, StartedAt: ts(8), EndedAt: tp(9)}, // after restart
			{Seq: 3, OperationIDs: []string{"op2", "op3"}, WorkerID: "go-2", Pid: 20, StartedAt: ts(0), EndedAt: tp(10)},
			{Seq: 4, OperationIDs: []string{"op3"}, WorkerID: "py-1", Pid: 30, StartedAt: ts(5), EndedAt: tp(6)}, // fold member run twice
			{Seq: 5, OperationIDs: []string{"op4"}, WorkerID: "py-1", Pid: 30, StartedAt: ts(0), EndedAt: tp(1)},
			{Seq: 6, OperationIDs: []string{"op4"}, WorkerID: "go-3", Pid: 40, StartedAt: ts(2), EndedAt: tp(3)},
		},
		Kills: []KillRow{{WorkerID: "go-1", Pid: 10, At: ts(5)}},
	}
	got := d.doubleExec()
	if len(got) != 1 || !strings.HasPrefix(got[0], "op3:") {
		t.Fatalf("%v", got)
	}
	d.Kills = nil // an unended interval of a process never killed runs forever
	if got := d.doubleExec(); len(got) != 2 {
		t.Fatalf("%v", got)
	}
}

func str(s string) *string { return &s }

func TestAppendCheck(t *testing.T) {
	d := &runData{
		Ops:  []Op{{OperationID: "o1", Status: "completed"}, {OperationID: "o2", Status: "completed"}, {OperationID: "o3", Status: "failed"}},
		Docs: []Doc{{BankID: "b", ID: "a-0", Text: str("x (ref A0-00.0). y (ref A0-01.0). (ref A0-01.0)")}},
		Submits: []Submit{
			{Kind: kindAppend, Outcome: "accepted", OperationID: "o1", Docs: []string{"a-0"}, Marker: "A0-00"},
			{Kind: kindAppend, Outcome: "accepted", OperationID: "o2", Docs: []string{"a-0"}, Marker: "A0-01"},
			{Kind: kindAppend, Outcome: "accepted", OperationID: "o3", Docs: []string{"a-0"}, Marker: "A0-02"},
			{Kind: kindAppend, Outcome: "unknown", Docs: []string{"a-0"}, Marker: "A0-03"},
		},
	}
	d.index()
	bad, n := d.appendCheck()
	if n != 4 || len(bad) != 1 || !strings.HasPrefix(bad[0], "A0-01") {
		t.Fatalf("%d %v", n, bad)
	}
}

func TestSingleDocsAndRetainUnits(t *testing.T) {
	mk := func(status string, units ...Unit) *runData {
		d := &runData{Ops: []Op{
			{OperationID: "1", OperationType: "retain", Status: "completed", BankID: "b", DocIDs: []string{"s-1"}},
			{OperationID: "2", OperationType: "retain", Status: status, BankID: "b", DocIDs: []string{"s-2"}},
			{OperationID: "3", OperationType: "retain", Status: "completed", BankID: "b", DocIDs: []string{"d-3"}},
		}, Units: units}
		d.index()
		return d
	}
	u := func(doc, text string) Unit {
		return Unit{BankID: "b", Document: str(doc), FactType: "world", Text: text}
	}
	a := mk("completed", u("s-1", "x"), u("s-2", "y"))
	b := mk("failed", u("s-1", "x"))
	bad, compared, skipped := singleDocs(a, b)
	if len(bad) != 0 || compared != 1 || skipped != 1 {
		t.Fatalf("%v %d %d", bad, compared, skipped)
	}
	c := mk("completed", u("s-1", "x2"), u("s-2", "y"))
	if bad, _, _ := singleDocs(a, c); len(bad) != 1 {
		t.Fatalf("%v", bad)
	}
	if bad, n := c.retainUnits(); len(bad) != 0 || n != 2 {
		t.Fatalf("%v %d", bad, n)
	}
	if bad, _ := mk("completed", u("s-1", "x")).retainUnits(); len(bad) != 1 || bad[0] != "b/s-2" {
		t.Fatalf("%v", bad)
	}
}

func baseRun(name, fleet string, seed uint64) *runData {
	d := &runData{Name: name,
		Meta:    Meta{Fleet: fleet, Seed: seed, Quiesced: true, Kills: []KillDone{{Worker: "w"}}},
		Sampler: SamplerReport{Samples: 100, Invalids: []SampleHit{{Name: "queue_i1_processing_owned"}}},
		Final:   invariants.Report{Results: []invariants.Result{{Name: invariants.StatusLogName, Severity: invariants.Gate}}},
		Kills:   []KillRow{{WorkerID: "w"}},
		Exec:    []ExecRow{{Seq: 1, Side: "python", OperationIDs: []string{"x"}}, {Seq: 2, Side: "go", OperationIDs: []string{"y"}}},
		Ops:     []Op{{OperationID: "1", OperationType: "retain", Status: "completed", BankID: "b", DocIDs: []string{"s-1"}}},
		Units:   []Unit{{BankID: "b", Document: str("s-1"), FactType: "world", Text: "t"}},
	}
	d.index()
	return d
}

func TestVerifyRunsKinds(t *testing.T) {
	py, mix := baseRun("py-1", fleetPython, 1), baseRun("mix-1", fleetMix, 1)
	if v := verifyRuns([]*runData{py, mix}, nil); !v.OK {
		t.Fatalf("%+v", v)
	}
	// a violation kind the control shows too is a finding of the original, not a Go failure
	py.Sampler.Invalids[0].Samples, mix.Sampler.Invalids[0].Samples = 2, 3
	if v := verifyRuns([]*runData{py, mix}, nil); !v.OK || len(v.Runs[1].NewKinds) != 0 {
		t.Fatalf("%+v", v)
	}
	// a kind only the mixed fleet shows fails it
	py.Sampler.Invalids[0].Samples = 0
	v := verifyRuns([]*runData{py, mix}, nil)
	if v.OK || !reflect.DeepEqual(v.Runs[1].NewKinds, []string{"sampled:queue_i1_processing_owned"}) {
		t.Fatalf("%+v", v.Runs[1])
	}
	// without a control of its seed a mixed run fails
	mix.Sampler.Invalids[0].Samples = 0
	mix.Meta.Seed = 2
	if v := verifyRuns([]*runData{py, mix}, nil); v.OK {
		t.Fatal("no control, still OK")
	}
	// more stranded parents (F11) than any control fails
	mix.Meta.Seed, mix.Meta.StrandedParent = 1, 1
	if v := verifyRuns([]*runData{py, mix}, nil); v.OK {
		t.Fatal("stranded parents above the control maximum, still OK")
	}
}

func TestAcceptedFindingNeedsExplanation(t *testing.T) {
	py, mix := baseRun("py-1", fleetPython, 1), baseRun("mix-1", fleetMix, 1)
	mix.Units[0].ID = "u1"
	mix.Final.Results = append(mix.Final.Results, invariants.Result{Name: "links_semantic_self_once", Severity: invariants.Gate,
		Rows: 1, Sample: []string{"u1 | world | 0"}})
	acc := map[string]Accepted{"final:links_semantic_self_once": {Kind: "final:links_semantic_self_once", ID: "FC4-21", Explanation: explanationRetriedRetain}}
	if v := verifyRuns([]*runData{py, mix}, acc); v.OK {
		t.Fatal("accepted without a retried retain of the unit's document")
	}
	mix.Ops[0].RetryCount = 1
	if v := verifyRuns([]*runData{py, mix}, acc); !v.OK {
		t.Fatalf("%+v", v.Runs[1])
	}
	if v := verifyRuns([]*runData{py, mix}, nil); v.OK {
		t.Fatal("not accepted, still OK")
	}
	mix.Final.Results[1].Rows = 2 // a row the sample does not show cannot be explained
	if v := verifyRuns([]*runData{py, mix}, acc); v.OK {
		t.Fatal("unexplained row accepted")
	}
}
