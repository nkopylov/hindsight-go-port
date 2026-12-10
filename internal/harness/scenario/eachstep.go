package scenario

import "github.com/nkopylov/hindsight-go-port/internal/harness/invariants"

// seenExpectations is what Runner.InvariantsEachStep allows after a step: the violations of rep that
// an invariants step of sc expects. An expected violation that is absent there is not required.
func seenExpectations(sc *Scenario, rep invariants.Report) map[string]string {
	rows := map[string]bool{}
	for _, res := range rep.Results {
		rows[res.Name] = rows[res.Name] || res.Rows > 0
	}
	out := map[string]string{}
	for _, st := range sc.Steps {
		if st.Kind != KindInvariants || st.Invariants == nil {
			continue
		}
		for name, id := range st.Invariants.ExpectViolations {
			if rows[name] {
				out[name] = id
			}
		}
	}
	return out
}
