package main

import (
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	conruntime "github.com/nkopylov/hindsight-go-port/internal/consolidation/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	retainruntime "github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
)

// LLM_MAX_CONCURRENT bounds the process: a refresh queues behind a held extraction.
func TestOneLLMCapForAllOperations(t *testing.T) {
	e := &engine.Engine{Config: loadCfg(t, "HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_LLM_MAX_CONCURRENT=1")}
	retain, rec, err := retainruntime.RetainLLM(e, clock.Real{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	consolidation, err := conruntime.LLM(e, clock.Real{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	refl, err := reflect.NewLLM(&e.Config.Static, clock.Real{}, rec)
	if err != nil {
		t.Fatal(err)
	}
	if retain.Permits != consolidation.Permits || retain.Permits != refl.Permits {
		t.Fatal("the retain, consolidation and reflect LLMs do not share their permits")
	}
	other := &engine.Engine{Config: loadCfg(t, "HINDSIGHT_API_LLM_PROVIDER=mock")}
	if l, _, err := retainruntime.RetainLLM(other, clock.Real{}, nil); err != nil || l.Permits == retain.Permits {
		t.Fatalf("another config shares the permits (err %v)", err)
	}
}
