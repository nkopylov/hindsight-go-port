package main

import (
	"path/filepath"
	"testing"
)

func TestPerturbation(t *testing.T) {
	f := runFlags{hashSeed: "1", permuteInsert: "perm:7"}
	env, err := f.perturbation("/r")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"PYTHONHASHSEED": "1", "HSRUN_PERMUTE_INSERT_ORDER": "perm:7",
		"PYTHONPATH": filepath.Join("/r", "harness", "refpatch", "perturb")}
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
	for _, bad := range []runFlags{{hashSeed: "-1"}, {hashSeed: "x"}, {permuteInsert: "sideways"}} {
		if _, err := bad.perturbation("/r"); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	got := applyOverrides([]string{"PYTHONHASHSEED=0", "TZ=UTC"}, map[string]string{"PYTHONHASHSEED": "1"})
	if got[0] != "PYTHONHASHSEED=1" || len(got) != 2 {
		t.Errorf("applyOverrides = %v", got)
	}
}
