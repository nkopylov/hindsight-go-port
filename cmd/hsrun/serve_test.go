package main

import (
	"slices"
	"testing"
)

func TestServeGoEnv(t *testing.T) {
	py := []string{"HINDSIGHT_API_PORT=1000", "HINDSIGHT_API_DATABASE_URL=postgresql://x", "HINDSIGHT_API_WORKER_ENABLED=true"}
	got := serveGoEnv(py, 2000)
	want := []string{"HINDSIGHT_API_PORT=2000", "HINDSIGHT_API_DATABASE_URL=postgresql://x", "HINDSIGHT_API_WORKER_ENABLED=false",
		"HINDSIGHT_API_WORKER_ID=" + serveGoWorker}
	if !slices.Equal(got, want) {
		t.Fatalf("go env\n got %v\nwant %v", got, want)
	}
	if py[0] != "HINDSIGHT_API_PORT=1000" || py[2] != "HINDSIGHT_API_WORKER_ENABLED=true" || len(py) != 3 {
		t.Fatalf("python env changed: %v", py)
	}
}
