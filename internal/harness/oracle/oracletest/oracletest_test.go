package oracletest

import (
	"context"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

func TestRandRepeatsWithSeed(t *testing.T) {
	old := *seed
	t.Cleanup(func() { *seed = old })
	*seed = 42
	a, b := Rand(t), Rand(t)
	for range 100 {
		if a.Uint64() != b.Uint64() {
			t.Fatal("same -oracle.seed gave different sequences")
		}
	}
	if N() <= 0 {
		t.Fatalf("N() = %d", N())
	}
}

func TestPoolAnswers(t *testing.T) {
	p := Pool(t, oracle.Options{})
	res, err := p.CallMany(context.Background(), []oracle.BatchCall{
		{Fn: "pyiso.parse_iso_datetime", Args: map[string]any{"value": nil}},
		{Fn: "tags.where_simple", Args: map[string]any{"tags": []string{"a"}, "param_num": 1}},
		{Fn: "config.configurable_fields"},
		{Fn: "routing.compile_path", Args: map[string]any{"path": "/x/{id}"}},
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range res {
		if r.Err != nil {
			t.Errorf("call %d: %v", i, r.Err)
		}
	}
	if got := string(res[1].Raw); got != `"AND (tags IS NULL OR tags = '{}' OR tags && $1)"` {
		t.Errorf("tags.where_simple: %s", got)
	}
}
