package refresh

import (
	"strings"
	"testing"

	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
)

// TestRefreshContextGivesTimeAdviceToFullRefreshOnly ports 705c34aa0
// (test_structured_delta_prompt_budget.py): a delta synthesis is told nothing about time.
func TestRefreshContextGivesTimeAdviceToFullRefreshOnly(t *testing.T) {
	full := reflectp.MentalModelRefreshContext("Ownership", false)
	delta := reflectp.MentalModelRefreshContext("Ownership", true)
	for _, c := range []string{full, delta} {
		if !strings.HasPrefix(c, `You are writing a document called "Ownership".`) {
			t.Fatalf("%.80q", c)
		}
	}
	if !strings.Contains(full, "say since when it has been true") || !strings.HasPrefix(full, delta) {
		t.Fatal(full)
	}
	for _, phrase := range []string{"current", "latest", "did not happen", "dated events"} {
		if strings.Contains(strings.ToLower(delta), phrase) {
			t.Errorf("delta context says %q", phrase)
		}
	}
}
