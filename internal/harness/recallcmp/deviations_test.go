package recallcmp

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	return filepath.Join("..", "..", "..", filepath.FromSlash(rel))
}

// TestAcceptedHaveDeviation is gate G3-J: every accepted window class, volatile key and ULP allowance
// cites a row of docs/deviations.md.
func TestAcceptedHaveDeviation(t *testing.T) {
	dev, err := os.ReadFile(repoFile(t, "docs/deviations.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\| ([A-Za-z0-9-]+) \|`).FindAllSubmatch(dev, -1) {
		rows[string(m[1])] = true
	}
	check := func(source, id string) {
		if !rows[id] {
			t.Errorf("%s cites %s, which has no row in docs/deviations.md", source, id)
		}
	}
	vol, err := LoadVolatile(repoFile(t, "harness/recall/volatile.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range vol.Keys {
		check("volatile.yaml "+k.Path, k.Deviation)
	}
	for _, d := range vol.Drops {
		check("volatile.yaml drop_elements "+d.Path, d.Deviation)
	}
	acc, err := LoadAccepted(repoFile(t, "testdata/temporal/accepted.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range acc.Lines {
		check("accepted.jsonl class "+a.Class, a.Deviation)
	}
	ulp, err := os.ReadFile(repoFile(t, "internal/recall/scoring/ulp_allow.txt"))
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile(`P3-D[0-9]+`).FindAll(ulp, -1)
	if len(ids) == 0 {
		t.Error("ulp_allow.txt cites no deviation row")
	}
	for _, id := range ids {
		check("ulp_allow.txt", string(id))
	}
	t.Logf("%d volatile keys, %d accepted windows, %d ulp citations", len(vol.Keys), len(acc.Lines), len(ids))
}
