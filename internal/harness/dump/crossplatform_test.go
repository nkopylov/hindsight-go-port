package dump

import (
	"strings"
	"testing"
)

// TestDiffCrossPlatform is D-XPLAT (H-31): float_tol columns within 1e-6 absolute, only in cross-platform mode;
// ids and exact columns stay exact.
func TestDiffCrossPlatform(t *testing.T) {
	line := func(to, w string) string {
		return `{"from_unit_id":"MU2","link_type":"semantic","to_unit_id":"` + to + `","weight":` + w + `}`
	}
	links := func(to, w string) *Result { return result(map[string][]string{"memory_links": {line(to, w)}}, nil) }
	cross := repoConfig(t)
	cross.CrossPlatform = true
	diff := func(cfg *Config, a, b *Result) string {
		t.Helper()
		rep, err := Diff(a, b, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return rep.String()
	}
	// S10's link weight: Mac record run vs Linux replay (P0.27)
	mac, linux := links("MU3", "0.8924285818690056"), links("MU3", "0.8924285277380404")
	if d := diff(repoConfig(t), mac, linux); !strings.Contains(d, "weight") {
		t.Errorf("same-platform: 5e-8 on weight not reported:\n%s", d)
	}
	if d := diff(cross, mac, linux); d != "" {
		t.Errorf("cross-platform: 5e-8 on weight reported:\n%s", d)
	}
	if d := diff(cross, mac, links("MU3", "0.8924305818690056")); !strings.Contains(d, "weight") {
		t.Errorf("cross-platform: 2e-6 on weight not reported:\n%s", d)
	}
	if d := diff(cross, mac, links("MU4", "0.8924285277380404")); !strings.Contains(d, "MU4") {
		t.Errorf("cross-platform: other link target not reported:\n%s", d)
	}
	mu := func(v string) *Result {
		return result(map[string][]string{"memory_units": {`{"id":"MU1","proof_count":` + v + `}`}}, nil)
	}
	if d := diff(cross, mu("0.1"), mu("0.1000001")); !strings.Contains(d, "proof_count") {
		t.Errorf("cross-platform: exact column widened:\n%s", d)
	}
}

// TestCompareResponsesCrossPlatform is D-XPLAT (H-31): tolerance fields within 1e-6 absolute in cross-platform
// mode; order and ids stay exact.
func TestCompareResponsesCrossPlatform(t *testing.T) {
	cross := repoConfig(t)
	cross.CrossPlatform = true
	cmp := func(cfg *Config, a, b string) string {
		return strings.Join(CompareResponses(recallEP, norm(t, a), norm(t, b), cfg), "\n")
	}
	a := recall(fact("MU1", 0.9), fact("MU2", 0.5), fact("MU3", 0.1))
	near := recall(fact("MU1", 0.9+2e-7), fact("MU2", 0.5-5e-7), fact("MU3", 0.1))
	if d := cmp(repoConfig(t), a, near); !strings.Contains(d, "beyond 1e-09") {
		t.Errorf("same-platform: 2e-7 not reported: %q", d)
	}
	if d := cmp(cross, a, near); d != "" {
		t.Errorf("cross-platform: 5e-7 reported: %q", d)
	}
	if d := cmp(cross, a, recall(fact("MU1", 0.9+2e-6), fact("MU2", 0.5), fact("MU3", 0.1))); !strings.Contains(d, "beyond 1e-06") {
		t.Errorf("cross-platform: 2e-6 not reported: %q", d)
	}
	if d := cmp(cross, a, recall(fact("MU1", 0.9), fact("MU3", 0.1), fact("MU2", 0.5))); !strings.Contains(d, "$.results") {
		t.Errorf("cross-platform: order change not reported: %q", d)
	}
	if d := cmp(cross, a, recall(fact("MU1", 0.9), fact("MU4", 0.5), fact("MU3", 0.1))); !strings.Contains(d, "MU4") {
		t.Errorf("cross-platform: other id not reported: %q", d)
	}
}
