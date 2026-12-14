package main

import (
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

func TestHybridEnv(t *testing.T) {
	py := []string{"HINDSIGHT_API_PORT=1000", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_DATABASE_URL=postgresql://x"}
	got := hybridEnv(py, 2000, claimPorted)
	want := []string{"HINDSIGHT_API_PORT=2000", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_DATABASE_URL=postgresql://x",
		"HINDSIGHT_API_WORKER_ID=" + hybridGoWorker, "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true"}
	if !slices.Equal(got, want) {
		t.Fatalf("go env\n got %v\nwant %v", got, want)
	}
	if py[0] != "HINDSIGHT_API_PORT=1000" || len(py) != 3 {
		t.Fatalf("python env changed: %v", py)
	}
	got = hybridEnv(py, 2000, claimExecutable)
	want = []string{"HINDSIGHT_API_PORT=2000", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_DATABASE_URL=postgresql://x",
		"HINDSIGHT_API_WORKER_ID=" + hybridGoWorker, "HSSTRESS_GO_CLAIM=executable"}
	if !slices.Equal(got, want) {
		t.Fatalf("go env, executable claim\n got %v\nwant %v", got, want)
	}
}

func TestHybridGoClaims(t *testing.T) {
	ported := worker.PortedOnly().OperationTypes
	if got := hybridGoClaims(claimPorted); !slices.Equal(got, ported) {
		t.Fatalf("ported claim %v, want %v", got, ported)
	}
	got := hybridGoClaims(claimExecutable)
	if !slices.Contains(got, "consolidation") || !slices.Equal(got[:len(ported)], ported) {
		t.Fatalf("executable claim %v: want %v plus consolidation", got, ported)
	}
	if n := len(slices.Compact(slices.Sorted(slices.Values(got)))); n != len(got) {
		t.Fatalf("executable claim %v has duplicates", got)
	}
	for _, c := range []string{claimPorted, claimExecutable} {
		if err := checkHybridClaim(c); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	if checkHybridClaim("all") == nil {
		t.Error("claim all accepted")
	}
}

func TestCheckRunKind(t *testing.T) {
	for _, k := range []string{kindPython, kindGo, kindHybrid} {
		if err := checkRunKind(k); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	if checkRunKind("golden") == nil {
		t.Error("golden accepted")
	}
	if checkKind(kindHybrid) == nil {
		t.Error("pair and drive must not accept hybrid")
	}
}

func TestHybridPythonEnv(t *testing.T) {
	env := []string{"HINDSIGHT_API_PORT=1", "HINDSIGHT_API_WORKER_ENABLED=true"}
	if got := hybridPythonEnv(env, true); !slices.Equal(got, env) {
		t.Fatalf("worker on: %v", got)
	}
	if got := hybridPythonEnv(env, false); !slices.Equal(got, []string{"HINDSIGHT_API_PORT=1", "HINDSIGHT_API_WORKER_ENABLED=false"}) ||
		env[1] != "HINDSIGHT_API_WORKER_ENABLED=true" {
		t.Fatalf("worker off: %v (input %v)", got, env)
	}
	if !slices.Contains(hybridGoClaims(claimExecutable), "webhook_delivery") || !slices.Contains(hybridGoClaims(claimPorted), "webhook_delivery") {
		t.Fatal("claims")
	}
}
