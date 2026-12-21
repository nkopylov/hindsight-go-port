package configresolver

import (
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestApplyStrategy(t *testing.T) {
	cfg, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS=5000"})
	if err != nil {
		t.Fatal(err)
	}
	r := New(cfg, nil, fq.Names{})
	strategies, err := pyjson.LoadsString(`{"deep": {"retain_extraction_mode": "verbose", "retain_chunk_size": 1200, "HINDSIGHT_API_X": 1, "llm_provider": "x"},
		"inert": {"llm_provider": "x"}, "odd": 3, "huge": {"retain_chunk_size": 20000}, "fits": {"retain_chunk_size": 19996}, "edge": {"retain_chunk_size": 19997}, "zero": {"retain_chunk_size": 0}}`)
	if err != nil {
		t.Fatal(err)
	}
	overrides := pyjson.NewOrderedMap()
	overrides.Set("retain_strategies", strategies)
	base := &Resolved{Static: r.static, values: withOverrides(r.global, overrides)}

	got, err := r.ApplyStrategy(base, "deep")
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("retain_extraction_mode") != "verbose" || got.Get("retain_chunk_size") != int64(1200) {
		t.Fatalf("deep: mode %v size %v", got.Get("retain_extraction_mode"), got.Get("retain_chunk_size"))
	}
	if _, ok := got.values["HINDSIGHT_API_X"]; ok {
		t.Fatal("non-configurable key applied")
	}
	if base.Get("retain_extraction_mode") == "verbose" {
		t.Fatal("base modified")
	}
	for _, name := range []string{"nope", "inert", "odd", ""} {
		if same, err := r.ApplyStrategy(base, name); err != nil || same != base {
			t.Fatalf("%q: want base unchanged, got %v %v", name, same, err)
		}
	}
	if _, err := r.ApplyStrategy(base, "huge"); err == nil || !strings.HasPrefix(err.Error(), "Invalid configuration: retain_max_completion_tokens (5000) must be greater than retain_chunk_size (20000 chars ≈ 5000 tokens).") {
		t.Fatalf("huge: %v", err)
	}
	if _, err := r.ApplyStrategy(base, "fits"); err != nil {
		t.Fatalf("fits: %v", err)
	}
	if _, err := r.ApplyStrategy(base, "edge"); err == nil || !strings.Contains(err.Error(), "(19997 chars ≈ 5000 tokens)") {
		t.Fatalf("edge: %v", err)
	}
	if _, err := r.ApplyStrategy(base, "zero"); err == nil || err.Error() != "retain_chunk_size must be >= 1, got 0" {
		t.Fatalf("zero: %v", err)
	}
	if !Configurable("retain_mission") || Configurable("llm_output_language") {
		t.Fatal("Configurable")
	}
}
