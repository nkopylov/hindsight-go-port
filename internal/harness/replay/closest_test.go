package replay

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

type answerUpstream struct{ content string }

func (u answerUpstream) Do(context.Context, string, []byte) (*UpstreamResponse, error) {
	out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": u.content}}}})
	return &UpstreamResponse{Status: 200, Headers: map[string]string{"content-type": "application/json"}, Body: out}, nil
}

// consolidationBody is a prompt with facts F1, F2 under their closest observations and the list obs (id -> text).
func consolidationBody(f1, f2 string, obs ...[2]string) []byte {
	var b strings.Builder
	b.WriteString("### New facts\n\n[F1] a\n  closest existing observations: " + f1 + "\n[F2] b\n  closest existing observations: " + f2 + "\n\n")
	b.WriteString(obsSection + "\n\n[\n")
	for i, o := range obs {
		if i > 0 {
			b.WriteString(",\n")
		}
		b.WriteString(`{"id": "` + o[0] + `", "text": "` + o[1] + `"}`)
	}
	b.WriteString("\n]\n")
	body, _ := json.Marshal(map[string]any{"model": "m", "messages": []any{
		map[string]any{"role": "system", "content": "example:\n  closest existing observations: O1\n"},
		map[string]any{"role": "user", "content": b.String()}}})
	return body
}

func TestObservationOrder(t *testing.T) {
	store := Store{Root: t.TempDir(), Corpus: "synthetic"}
	rec := newHarness(t, store, ModeRecord, answerUpstream{`{"facts": [{"fact_id": "F1", "existing": [{"observation_id": "O1"}, {"observation_id": "O3"}]}]}`})
	rec.ctl("/_ctl/session", map[string]string{"scenario": "S"})
	rec.chat(consolidationBody("O1, O3, O2", "O2", [2]string{"O1", "gate"}, [2]string{"O2", "tools"}, [2]string{"O3", "water"}))

	recorded := `{"facts": [{"fact_id": "F1", "existing": [{"observation_id": "O1"}, {"observation_id": "O3"}]}]}`
	swapped := `{"facts": [{"fact_id": "F1", "existing": [{"observation_id": "O3"}, {"observation_id": "O1"}]}]}`
	for _, c := range []struct {
		name, f1, f2 string
		obs          [][2]string
		on           bool
		status       int
		answer       string
	}{
		{"equal", "O1, O3, O2", "O2", [][2]string{{"O1", "gate"}, {"O2", "tools"}, {"O3", "water"}}, true, 200, recorded},
		{"closest order", "O3, O1, O2", "O2", [][2]string{{"O1", "gate"}, {"O2", "tools"}, {"O3", "water"}}, true, 200, recorded},
		{"renumbered", "O3, O1, O2", "O2", [][2]string{{"O1", "water"}, {"O2", "tools"}, {"O3", "gate"}}, true, 200, swapped},
		{"renumbered, off", "O3, O1, O2", "O2", [][2]string{{"O1", "water"}, {"O2", "tools"}, {"O3", "gate"}}, false, 403, ""},
		{"other closest", "O1, O2", "O2, O3", [][2]string{{"O1", "gate"}, {"O2", "tools"}, {"O3", "water"}}, true, 403, ""},
		{"other observation", "O1, O3, O2", "O2", [][2]string{{"O1", "gate"}, {"O2", "tools"}, {"O3", "pond"}}, true, 403, ""},
	} {
		h := newHarnessOpts(t, Options{Store: store, Mode: ModeReplay, ObservationOrder: c.on})
		h.ctl("/_ctl/session", map[string]string{"scenario": "S"})
		status, out := h.chat(consolidationBody(c.f1, c.f2, c.obs...))
		if status != c.status {
			t.Errorf("%s: status %d, want %d: %s", c.name, status, c.status, out)
			continue
		}
		if status == 200 && content(t, out) != c.answer {
			t.Errorf("%s: answer %s, want %s", c.name, content(t, out), c.answer)
		}
		twin := status == 200 && c.name != "equal"
		if (h.p.Stats().ObsTwins == 1) != twin {
			t.Errorf("%s: obs_twins %d", c.name, h.p.Stats().ObsTwins)
		}
		if twin { // the twin shares the recording's occurrences
			if status, _ := h.chat(consolidationBody(c.f1, c.f2, c.obs...)); status != 403 {
				t.Errorf("%s: second occurrence: status %d, want 403", c.name, status)
			}
		}
	}
}
