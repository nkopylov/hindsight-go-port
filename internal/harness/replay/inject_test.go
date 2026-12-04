package replay

import (
	"slices"
	"strings"
	"testing"
)

// TestInjectRecordThenReplay: the directive fails the first N requests of its endpoint in its step
// only; replay serves the stored errors without the directive; other steps and endpoints are untouched.
func TestInjectRecordThenReplay(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	play := func(h *harness, inject bool) []int {
		var codes []int
		h.p.SetStep("01-a")
		s, _ := h.post("/v1/embeddings", embBody("first text"))
		codes = append(codes, s)
		h.p.SetStep("02-fail")
		if inject {
			h.p.Inject(&Injection{Endpoint: "embeddings", Status: 500, Times: 2})
		}
		for range 3 {
			s, out := h.post("/v1/embeddings", embBody("same text"))
			if s == 500 && !strings.Contains(out, "injected_error") {
				t.Fatalf("injected body %s", out)
			}
			codes = append(codes, s)
		}
		s, _ = h.chat(chatBody("question", ""))
		codes = append(codes, s)
		h.p.SetStep("03-b")
		s, _ = h.post("/v1/embeddings", embBody("other text"))
		return append(codes, s)
	}
	want := []int{200, 500, 500, 200, 200, 200}

	rec := newHarnessOpts(t, Options{Store: store, Mode: ModeRecord,
		Upstream: &mixedUpstream{chat: &fakeUpstream{}, emb: &embUpstream{}}})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "R30"})
	if got := play(rec, true); !slices.Equal(got, want) {
		t.Fatalf("record %v, want %v", got, want)
	}

	rep := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay})
	rep.ctl("/_ctl/session", map[string]string{"scenario": "R30"})
	if got := play(rep, false); !slices.Equal(got, want) {
		t.Fatalf("replay %v, want %v", got, want)
	}
	if m := rep.p.Misses(); len(m) != 0 {
		t.Fatalf("misses %+v", m)
	}

	// replay with other texts at an injected position is a miss, not a silent error
	rep2 := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay})
	rep2.ctl("/_ctl/session", map[string]string{"scenario": "R30"})
	rep2.p.SetStep("02-fail")
	if s, out := rep2.post("/v1/embeddings", embBody("changed text")); s != 403 || !strings.Contains(out, MissInjected) {
		t.Fatalf("%d %s", s, out)
	}
}

// TestInjectChat: a chat directive answers with the error and does not consume the key's occurrence.
func TestInjectChat(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	up := &fakeUpstream{}
	rec := newHarness(t, store, ModeRecord, up)
	rec.ctl("/_ctl/session", map[string]string{"scenario": "R31"})
	rec.p.SetStep("01-x")
	rec.p.Inject(&Injection{Endpoint: "chat", Status: 503, Times: 1})
	s1, _ := rec.chat(chatBody("q", ""))
	s2, out := rec.chat(chatBody("q", ""))
	if s1 != 503 || s2 != 200 || content(t, out) != "answer 1 about " || up.count() != 1 {
		t.Fatalf("%d %d %q calls=%d", s1, s2, out, up.count())
	}
	rep := newHarness(t, store, ModeReplay, nil)
	rep.ctl("/_ctl/session", map[string]string{"scenario": "R31"})
	rep.p.SetStep("01-x")
	s1, _ = rep.chat(chatBody("q", ""))
	s2, out = rep.chat(chatBody("q", ""))
	if s1 != 503 || s2 != 200 || content(t, out) != "answer 1 about " {
		t.Fatalf("replay %d %d %q", s1, s2, out)
	}
}
