package main

import (
	"slices"
	"testing"
)

func TestHybridEnv(t *testing.T) {
	py := []string{"HINDSIGHT_API_PORT=1000", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_DATABASE_URL=postgresql://x"}
	got := hybridEnv(py, 2000)
	want := []string{"HINDSIGHT_API_PORT=2000", "HINDSIGHT_API_WORKER_POLL_INTERVAL_MS=50", "HINDSIGHT_API_DATABASE_URL=postgresql://x",
		"HINDSIGHT_API_WORKER_ID=" + hybridGoWorker, "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY=true"}
	if !slices.Equal(got, want) {
		t.Fatalf("go env\n got %v\nwant %v", got, want)
	}
	if py[0] != "HINDSIGHT_API_PORT=1000" || len(py) != 3 {
		t.Fatalf("python env changed: %v", py)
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
