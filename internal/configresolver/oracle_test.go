//go:build oracle

package configresolver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func mustLoads(s string) any {
	v, err := pyjson.LoadsString(s)
	if err != nil {
		panic(err)
	}
	return v
}

// errText renders an outcome for comparison: "<ok>", "Class: message" for a Python exception on
// either side, "OperationError <status>: <reason>".
func errText(err error) string {
	var oe *oracle.Error
	var pe *pyval.Exception
	var op *OperationError
	switch {
	case err == nil:
		return "<ok>"
	case errors.As(err, &oe):
		return oe.Class + ": " + oe.Msg
	case errors.As(err, &pe):
		return pe.Class + ": " + pe.Msg
	case errors.As(err, &op):
		return fmt.Sprintf("OperationError %d: %s", op.Status, op.Reason)
	}
	return "go error: " + err.Error()
}

func seededPool(t *testing.T) *oracle.Pool {
	return oracletest.Pool(t, oracle.Options{Env: []string{"PYTHONHASHSEED=0"}})
}

func TestOracleFacts(t *testing.T) {
	o := seededPool(t)
	var facts struct {
		HashOrder       []string            `json:"hash_order"`
		PublicOrder     []string            `json:"public_order"`
		FieldTypes      [][]json.RawMessage `json:"field_types"`
		Static          []string            `json:"static"`
		RedactionLabels []string            `json:"redaction_labels"`
		TriggerFields   []string            `json:"trigger_fields"`
	}
	if err := o.CallInto(context.Background(), "config.resolver_facts", map[string]any{}, &facts); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(facts.HashOrder, hashOrder) {
		t.Errorf("hash order\n py %v\n go %v", facts.HashOrder, hashOrder)
	}
	if !slices.Equal(facts.PublicOrder, publicOrder) {
		t.Errorf("public order\n py %v\n go %v", facts.PublicOrder, publicOrder)
	}
	var got []string
	for _, ft := range facts.FieldTypes {
		var name string
		var types []string
		_ = json.Unmarshal(ft[0], &name)
		_ = json.Unmarshal(ft[1], &types)
		got = append(got, name+":"+strings.Join(types, ","))
	}
	var want []string
	for _, f := range fieldTypes {
		want = append(want, f.name+":"+strings.Join(f.types, ","))
	}
	if !slices.Equal(got, want) {
		t.Errorf("field types\n py %v\n go %v", got, want)
	}
	var static []string
	for f := range allFields {
		if !configurable[f] {
			static = append(static, f)
		}
	}
	slices.Sort(static)
	if !slices.Equal(facts.Static, static) {
		t.Errorf("static fields differ: py %d, go %d", len(facts.Static), len(static))
	}
	if !slices.Equal(facts.RedactionLabels, memorydefense.RedactionLabels) {
		t.Errorf("redaction labels\n py %v\n go %v", facts.RedactionLabels, memorydefense.RedactionLabels)
	}
	var trigger []string
	for _, f := range mentalModelTriggerModel.fields {
		trigger = append(trigger, f.name)
	}
	if !slices.Equal(facts.TriggerFields, trigger) {
		t.Errorf("trigger fields\n py %v\n go %v", facts.TriggerFields, trigger)
	}
}

var cronAtoms = []string{"*", "?", "0", "1", "5", "7", "12", "15", "23", "29", "31", "32", "59", "60", "99",
	"l", "L", "w", "15w", "w15", "0w", "mon", "fri", "sun", "jan", "dec", "Jan", "MON", "foo", "r", "h", "r/5",
	"r(1-5)", "r(5-1)", "r(0-7)", "r(0-99)", "r(1-3)/0", "h(0-29)", "2#3", "mon#2", "1#0", "1#6", "l3", "l", "5#1",
	"-1", "1-5", "5-1", "mon-fri", "fri-mon", "jan-mar", "1-l", "l-5", "*/5", "*/0", "*/", "1/3", "59/15", "dec/3",
	"0-59/15", "1-5/2", "1-5/x", "a-b-c", "1,2,3", "1,15w", "15w,1", "mon,2#3", "1-3#2", "x#3", "٣", "1_0", "+1"}

func genCron(rnd *rand.Rand) string {
	switch rnd.IntN(12) {
	case 0:
		return []string{"@daily", "@HOURLY", "@weekly", "@monthly", "@yearly", "@annually", "@midnight", "@reboot", "", "   "}[rnd.IntN(10)]
	case 1:
		return strings.Repeat("* ", rnd.IntN(9))
	}
	n := []int{5, 5, 5, 5, 6, 7, 4, 8}[rnd.IntN(8)]
	parts := make([]string, n)
	for i := range parts {
		if rnd.IntN(3) == 0 {
			parts[i] = "*"
			continue
		}
		parts[i] = cronAtoms[rnd.IntN(len(cronAtoms))]
		if rnd.IntN(5) == 0 {
			parts[i] += "," + cronAtoms[rnd.IntN(len(cronAtoms))]
		}
	}
	sep := " "
	if rnd.IntN(8) == 0 {
		sep = "\t "
	}
	return strings.Join(parts, sep)
}

func TestOracleCron(t *testing.T) {
	o := seededPool(t)
	rnd := oracletest.Rand(t)
	n := max(oracletest.N(), 2000)
	exprs := make([]string, n)
	calls := make([]oracle.BatchCall, n)
	for i := range exprs {
		exprs[i] = genCron(rnd)
		calls[i] = oracle.BatchCall{Fn: "config.cron_valid", Args: map[string]any{"expr": exprs[i]}}
	}
	res, err := o.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	bad, valid := 0, 0
	for i, r := range res {
		if r.Err != nil {
			t.Fatalf("%q: %v", exprs[i], r.Err)
		}
		py := string(r.Raw) == "true"
		if py {
			valid++
		}
		if go_ := cronValid(exprs[i]); go_ != py {
			bad++
			if bad <= 20 {
				t.Errorf("%q: py %v go %v", exprs[i], py, go_)
			}
		}
	}
	t.Logf("cron: %d cases, %d valid, %d mismatches", n, valid, bad)
}

func TestOracleZone(t *testing.T) {
	o := seededPool(t)
	keys := []string{"UTC", "Europe/Rome", "europe/rome", "EUROPE/ROME", "Europe/Berlin", "America/New_York",
		"Etc/GMT+5", "Etc/GMT-14", "GMT", "Factory", "posixrules", "zone.tab", "iso3166.tab", "tzdata.zi", "leapseconds",
		"+VERSION", "Mars/Olympus", "", ".", "..", "../etc/passwd", "/etc/localtime", "Europe//Rome", "Europe/./Rome",
		"Europe/Rome/", "Europe/../Europe/Rome", "Europe", "Local", "localtime", "Europe/Rome\x00", "US/Pacific",
		"right/UTC", "posix/Europe/Rome", "Asia/Kolkata", " UTC", "UTC ", "utc", "Zulu", "EST5EDT", "CET"}
	for _, k := range keys {
		raw, err := o.Call(context.Background(), "config.zone_valid", map[string]any{"key": k})
		if err != nil && strings.Contains(err.Error(), "IsADirectoryError") && !zoneLoadable(k) {
			continue // DV-31: a tzdata directory name raises in Python (HTTP 500); Go rejects it
		}
		if err != nil {
			t.Fatalf("%q: %v", k, err)
		}
		if py, go_ := string(raw) == "true", zoneLoadable(k); py != go_ {
			t.Errorf("%q: py %v go %v", k, py, go_)
		}
	}
}

func TestOracleParsePolicy(t *testing.T) {
	o := seededPool(t)
	for i, raw := range policyCases() {
		var py struct {
			Enabled bool    `json:"enabled"`
			Rules   [][]any `json:"rules"`
		}
		err := o.CallInto(context.Background(), "config.parse_policy", map[string]any{"raw": raw}, &py)
		p, gerr := memorydefense.ParsePolicy(mustLoads(raw))
		if err != nil || gerr != nil {
			if pe, ge := errText(err), errText(gerr); pe != ge {
				t.Errorf("case %d %s:\n py %s\n go %s", i, raw, pe, ge)
			}
			continue
		}
		var rules [][]any
		for _, r := range p.Rules {
			ex := make([]any, len(r.Exclude))
			for j, e := range r.Exclude {
				ex[j] = e
			}
			rules = append(rules, []any{r.On, r.Action, ex})
		}
		if fmt.Sprint(py.Enabled, py.Rules) != fmt.Sprint(p.Enabled, rules) {
			t.Errorf("case %d %s:\n py %v %v\n go %v %v", i, raw, py.Enabled, py.Rules, p.Enabled, rules)
		}
	}
}

func policyCases() []string {
	return []string{
		`null`, `{}`, `{"enabled": true}`, `{"enabled": 0, "rules": []}`, `{"enabled": "yes", "rules": null}`,
		`{"rules": [{"on": "sensitive_data", "action": "redact"}]}`,
		`{"rules": [{"on": "sensitive_data", "action": "block", "exclude": ["credit_card", "jwt", "jwt"]}]}`,
		`{"rules": [{"on": "sensitive_data", "action": "allow", "exclude": ["nope", "credit_card", "abc"]}]}`,
		`{"rules": [{"on": "custom", "action": "allow", "exclude": ["nope"]}]}`,
		`{"rules": [{"on": "", "action": "allow"}]}`, `{"rules": [{"action": "allow"}]}`, `{"rules": [{"on": 5}]}`,
		`{"rules": [{"on": "x", "action": "nope"}]}`, `{"rules": [{"on": "x", "action": ["redact"]}]}`,
		`{"rules": [{"on": "x", "action": {"a": 1}}]}`, `{"rules": [{"on": "x", "action": null}]}`,
		`{"rules": [{"on": "x", "action": "redact", "exclude": "credit_card"}]}`,
		`{"rules": [{"on": "x", "action": "redact", "exclude": [1]}]}`,
		`{"rules": [{"on": "x", "action": "redact", "exclude": ""}]}`,
		`{"rules": [{"on": "x", "action": "redact", "exclude": {}}]}`,
		`{"rules": [{"on": "x", "action": "redact", "exclude": {"a": 1}}]}`,
		`{"rules": "ab"}`, `{"rules": {"on": "x"}}`, `{"rules": 5}`, `{"rules": true}`, `{"rules": 1.5}`,
		`{"rules": ["x"]}`, `{"rules": [null]}`, `{"rules": [[1]]}`, `[]`, `[1]`, `"x"`, `5`, `true`, `2.5`,
		`{"rules": [{"on": "sensitive_data", "action": "redact"}, {"on": "b", "action": "bad"}]}`,
		`{"rules": [{"on": "a", "action": "allow"}, {"on": "sensitive_data", "action": "allow", "exclude": ["zzz", "aaa", "zzz"]}]}`,
	}
}
