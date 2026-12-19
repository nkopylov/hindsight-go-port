package sessions

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/feedback.json is thought_feedback and _without_note_lines of the 1.3.3 reference over the
// lines of test_sessions.py.
func TestThoughtFeedbackMatchesTheReference(t *testing.T) {
	raw, err := os.ReadFile("testdata/feedback.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text     string  `json:"text"`
		Feedback [][]any `json:"feedback"`
		Without  string  `json:"without"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got, order := feedbackOf(c.Text)
		if len(order) != len(c.Feedback) {
			t.Errorf("%q: got %v, want %v", c.Text, got, c.Feedback)
			continue
		}
		for i, want := range c.Feedback {
			n := int(want[0].(float64))
			if order[i] != n || got[n].Verdict != want[1] || got[n].Reason != want[2] {
				t.Errorf("%q: #%d = %+v, want %v", c.Text, order[i], got[order[i]], want)
			}
		}
		if w := withoutNoteLines(c.Text); w != c.Without {
			t.Errorf("withoutNoteLines(%q) = %q, want %q", c.Text, w, c.Without)
		}
	}
}
