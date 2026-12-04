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
