package main

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

func TestPerturbation(t *testing.T) {
	f := runFlags{hashSeed: "1", permuteInsert: "perm:7", reverseUnordered: "spreading,obs-sources"}
	env, err := f.perturbation("/r")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PYTHONHASHSEED": "1", "HSRUN_PERMUTE_INSERT_ORDER": "perm:7",
		"HSRUN_REVERSE_UNORDERED": "spreading,obs-sources", "PYTHONPATH": filepath.Join("/r", "harness", "refpatch", "perturb")}
	if len(env) != len(want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if env, err := (&runFlags{}).perturbation("/r"); err != nil || len(env) != 0 {
		t.Errorf("no flags: env = %v, err = %v", env, err)
	}
	for _, bad := range []runFlags{{hashSeed: "-1"}, {hashSeed: "x"}, {permuteInsert: "sideways"}, {reverseUnordered: "links"}} {
		if _, err := bad.perturbation("/r"); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	got := applyOverrides([]string{"PYTHONHASHSEED=0", "TZ=UTC"}, map[string]string{"PYTHONHASHSEED": "1"})
	if got[0] != "PYTHONHASHSEED=1" || len(got) != 2 {
		t.Errorf("applyOverrides = %v", got)
	}
}

func TestRecordNeedsBudget(t *testing.T) {
	t.Setenv("HSRUN_BUDGET_USD", "10")
	var f runFlags
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	f.register(fs)
	if err := fs.Parse(nil); err != nil || f.budgetUSD != 10 {
		t.Fatalf("default from HSRUN_BUDGET_USD: %v %v", f.budgetUSD, err)
	}
	ledger := filepath.Join(t.TempDir(), "spend.json")
	prep := func(up string, budget float64) (*session, error) {
		s := &session{flags: runFlags{upstream: up, budgetUSD: budget, budgetLedger: ledger}, mode: replay.ModeRecord,
			outDir: filepath.Join(t.TempDir(), "out")}
		return s, s.prepare(t.Context())
	}
	if _, err := prep("https://openrouter.ai/api/v1", 0); err == nil || !strings.Contains(err.Error(), "spend cap") {
		t.Fatalf("paid upstream without a cap: %v", err)
	}
	s, err := prep("https://openrouter.ai/api/v1", 10)
	if b, ok := s.upstream.(*replay.BudgetUpstream); err != nil || !ok || b.CapUSD != 10 || b.Ledger.Path != ledger {
		t.Fatalf("paid upstream with a cap: %v %#v", err, s.upstream)
	}
	if s, err := prep("http://127.0.0.1:9/v1", 0); err != nil {
		t.Fatalf("loopback upstream: %v", err)
	} else if _, ok := s.upstream.(*replay.HTTPUpstream); !ok {
		t.Fatalf("loopback upstream is charged: %#v", s.upstream)
	}
}
