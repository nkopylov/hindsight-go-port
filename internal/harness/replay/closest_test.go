package replay

import (
	"fmt"
	"testing"
)

func closestBody(f1, f2 string) []byte {
	return fmt.Appendf(nil, `{"model":"m","messages":[{"role":"user","content":"[F1] a\n  closest existing observations: %s\n[F2] b\n  closest existing observations: %s\n"}]}`, f1, f2)
}

func TestClosestOrder(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, &fakeUpstream{})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S"})
	rec.chat(closestBody("O18, O23, O15", "O1, O2"))

	for _, c := range []struct {
		name, f1, f2 string
		on           bool
		status       int
	}{
		{"equal", "O18, O23, O15", "O1, O2", true, 200},
		{"swapped", "O18, O15, O23", "O1, O2", true, 200},
		{"both swapped", "O15, O23, O18", "O2, O1", true, 200},
		{"swapped, off", "O18, O15, O23", "O1, O2", false, 403},
		{"other id", "O18, O15, O24", "O1, O2", true, 403},
		{"moved between facts", "O18, O23", "O1, O2, O15", true, 403},
	} {
		h := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay, ClosestOrder: c.on})
		h.ctl("/_ctl/session", map[string]string{"scenario": "S"})
		if status, out := h.chat(closestBody(c.f1, c.f2)); status != c.status {
			t.Errorf("%s: status %d, want %d: %s", c.name, status, c.status, out)
		}
		twin := c.status == 200 && c.name != "equal"
		if (h.p.Stats().ClosestTwins == 1) != twin {
			t.Errorf("%s: closest_twins %d", c.name, h.p.Stats().ClosestTwins)
		}
		if twin { // the twin shares the recording's occurrences
			if status, _ := h.chat(closestBody(c.f1, c.f2)); status != 403 {
				t.Errorf("%s: second occurrence: status %d, want 403", c.name, status)
			}
		}
	}
}
