package main

import (
	"strings"
	"testing"
)

func h8st(exec map[string]int) *h8State {
	return &h8State{Ops: map[string]int{"retain:completed:0": 1, "consolidation:completed:0": 1},
		Facts: map[string]int{"d|world|a": 1}, Obs: map[string]int{"a": 1}, Exec: exec, Notes: map[string]string{}}
}

func TestJudgeHandover8(t *testing.T) {
	def := h8Defs[0] // H1: the Go worker takes over Python's rows
	goRan := map[string]int{"go:retain": 1, "go:consolidation": 1}
	pyCons := map[string]int{"go:retain": 1, "python:consolidation": 1}
	for _, c := range []struct {
		name     string
		ctl, mix *h8State
		claim    []string
		problem  string
	}{
		{"after: Go ran retain and consolidation", h8st(nil), h8st(goRan), []string{"retain", "consolidation"}, ""},
		{"before: Python ran the consolidation", h8st(nil), h8st(pyCons), []string{"retain"}, ""},
		{"after: Go claims consolidation but Python ran it", h8st(nil), h8st(pyCons), []string{"retain", "consolidation"}, "Go ran none"},
		{"before: Go ran consolidation without claiming it", h8st(nil), h8st(goRan), []string{"retain"}, "without claiming it"},
		{"observations differ", h8st(nil), func() *h8State { s := h8st(goRan); s.Obs = map[string]int{"b": 1}; return s }(),
			[]string{"retain", "consolidation"}, "observations differ"},
		{"executed twice", h8st(nil), func() *h8State { s := h8st(goRan); s.Double = []string{"retain x2"}; return s }(),
			[]string{"retain", "consolidation"}, "more than once"},
		{"control not completed", func() *h8State { s := h8st(nil); s.NonTerm = []string{"retain x pending"}; return s }(), h8st(goRan),
			[]string{"retain", "consolidation"}, "control: not completed"},
		{"reads differ", h8st(nil), func() *h8State {
			s := h8st(goRan)
			s.Reads = map[string][]string{"stats": {`{"a":1}`, `{"a":2}`}}
			return s
		}(), []string{"retain", "consolidation"}, "answer differently"},
	} {
		got := judge(def, c.ctl, c.mix, c.claim)
		msg := strings.Join(got.Problems, "; ")
		if c.problem == "" && !got.OK {
			t.Errorf("%s: %s", c.name, msg)
		}
		if c.problem != "" && (got.OK || !strings.Contains(msg, c.problem)) {
			t.Errorf("%s: problems %q, want one with %q", c.name, msg, c.problem)
		}
	}
}

func TestCanonJSON(t *testing.T) {
	if canonJSON([]byte(`{"b": 1, "a": [1, 2]}`)) != canonJSON([]byte(`{"a":[1,2],"b":1}`)) {
		t.Error("key order or spacing changes the canonical form")
	}
	if canonJSON([]byte(`{"a":1}`)) == canonJSON([]byte(`{"a":2}`)) {
		t.Error("different values compare equal")
	}
}
