package scenario

import (
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	sc, err := Parse([]byte(`
name: S9
corpus: smoke
t0: "2026-03-01 09:00:00"
steps:
  - name: create
    http: {method: put, path: /v1/default/banks/b, body: {z: 1, a: [1.50, "${webhook_url}"], n: null, t: true}}
  - restart_server: {env: {HINDSIGHT_API_WORKER_ENABLED: "false"}}
  - advance_clock: {by: 1d}
  - advance_clock_past_retry:
  - name: read
    http: {method: GET, path: "/x/${op}"}
    quiesce: true
  - name: late
    http: {method: POST, path: /y}
    quiesce: false
  - dump:
  - invariants: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range sc.Steps {
		names = append(names, s.Name)
	}
	want := "01-create 02-restart_server 03-advance_clock 04-advance_clock_past_retry 05-read 06-late 07-dump 08-invariants"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("names %q, want %q", got, want)
	}
	if !sc.T0.Equal(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("t0 %s", sc.T0)
	}
	quiesce := map[string]bool{}
	for _, s := range sc.Steps {
		quiesce[s.Name] = s.WantsQuiescence()
	}
	for name, want := range map[string]bool{"01-create": true, "02-restart_server": true, "03-advance_clock": true,
		"05-read": true, "06-late": false, "07-dump": false} {
		if quiesce[name] != want {
			t.Errorf("%s: WantsQuiescence = %t", name, quiesce[name])
		}
	}
	if sc.Steps[1].Restart.Env["HINDSIGHT_API_WORKER_ENABLED"] != "false" {
		t.Errorf("restart env %v", sc.Steps[1].Restart.Env)
	}
	body, err := nodeJSON(sc.Steps[0].HTTP.Body, map[string]string{"webhook_url": "http://h/hook"})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(body); got != `{"z":1,"a":[1.50,"http://h/hook"],"n":null,"t":true}` {
		t.Errorf("body %s", got)
	}
	if _, err := nodeJSON(sc.Steps[0].HTTP.Body, map[string]string{}); err == nil {
		t.Error("undefined variable accepted")
	}
}

func TestParseSQLStep(t *testing.T) {
	sc, err := Parse([]byte("steps:\n  - sql: \"DELETE FROM t WHERE id = '${op}'\"\n  - invariants: {expect_violations: {bank_refs_exist: FC4-20}}\n" +
		"  - restart_server: {wait_held: {name: extract, count: 2}}\n    quiesce: false\n" +
		"  - advance_clock_past_retry: {until_parked: true}\n    quiesce: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	st := sc.Steps[0]
	if st.Kind != KindSQL || st.SQL != "DELETE FROM t WHERE id = '${op}'" || !st.Mutating() {
		t.Errorf("sql step %+v", st)
	}
	if w := sc.Steps[2].Restart.WaitHeld; w == nil || w.Name != "extract" || w.Count != 2 {
		t.Errorf("restart wait_held %+v", w)
	}
	if p := sc.Steps[3].PastRetry; p == nil || !p.UntilParked || sc.Steps[3].WantsQuiescence() {
		t.Errorf("advance_clock_past_retry %+v", p)
	}
}

func TestParseWaitSQLStep(t *testing.T) {
	sc, err := Parse([]byte("steps:\n  - wait_sql: \"SELECT EXISTS (SELECT 1 FROM t WHERE id = '${op}')\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	st := sc.Steps[0]
	if st.Kind != KindWaitSQL || st.SQL != "SELECT EXISTS (SELECT 1 FROM t WHERE id = '${op}')" || st.WantsQuiescence() {
		t.Errorf("wait_sql step %+v", st)
	}
	if _, err := Parse([]byte("steps: [{wait_sql: {q: x}}]\n")); err == nil {
		t.Error("wait_sql mapping accepted")
	}
}

func TestParseErrors(t *testing.T) {
	for name, doc := range map[string]string{
		"no steps":       "name: x\n",
		"unknown kind":   "steps: [{sleep: 1s}]\n",
		"two kinds":      "steps: [{dump: {}, analyze: {}}]\n",
		"unknown field":  "steps: [{http: {method: GET, path: /x, bodyy: {}}}]\n",
		"bad method":     "steps: [{http: {method: HEAD, path: /x}}]\n",
		"relative path":  "steps: [{http: {method: GET, path: x}}]\n",
		"advance both":   "steps: [{advance_clock: {by: 1h, to: '2026-03-02 00:00:00'}}]\n",
		"advance none":   "steps: [{advance_clock: {}}]\n",
		"bad duration":   "steps: [{advance_clock: {by: soon}}]\n",
		"dump with args": "steps: [{dump: {to: x}}]\n",
		"top-level typo": "stepz: []\n",
		"nan number":     "steps: [{http: {method: POST, path: /x, body: {v: .nan}}}]\n",
		"invariants key": "steps: [{invariants: {allow: [x]}}]\n",
		"deviation id":   "steps: [{invariants: {expect_violations: {x: because}}}]\n",
		"empty sql":      "steps: [{sql: ''}]\n",
		"sql mapping":    "steps: [{sql: {q: x}}]\n",
		"restart wait":   "steps: [{restart_server: {wait_held: {name: 'a b'}}}]\n",
		"past retry key": "steps: [{advance_clock_past_retry: {until: parked}}]\n",
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRepoSmokeScenarios(t *testing.T) {
	for _, f := range []string{"S00-bank", "S01-retain-recall"} {
		sc, err := Load("../../../corpus/smoke/" + f + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		if sc.Name != f || sc.Corpus != "smoke" {
			t.Errorf("%s: name %q corpus %q", f, sc.Name, sc.Corpus)
		}
	}
}
