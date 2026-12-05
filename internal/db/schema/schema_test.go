package schema

import (
	"slices"
	"strings"
	"testing"
)

func TestLockID(t *testing.T) {
	if got := LockID("public"); got != 1466012922 {
		t.Errorf("LockID(public) = %d, want 1466012922", got)
	}
}

func TestOlderRevisions(t *testing.T) {
	if len(olderRevisions) != 121 || olderRevisions[headRevision] || !olderRevisions["5a366d414dce"] {
		t.Errorf("olderRevisions: %d entries, head %v, base %v", len(olderRevisions), olderRevisions[headRevision], olderRevisions["5a366d414dce"])
	}
}

func TestBankIndexName(t *testing.T) {
	if got := BankIndexName("worl", "e6fe8661-1516-4bbc-8000-000000000000"); got != "idx_mu_emb_worl_e6fe866115164bbc" {
		t.Errorf("got %s", got)
	}
}

// headFingerprint is a fingerprint of a schema at head built from the embedded expectation.
func headFingerprint(t *testing.T, e expected, optional []string, routines bool) string {
	t.Helper()
	lines := slices.Clone(e.required)
	lines = append(lines, optional...)
	if routines {
		lines = append(lines, e.routines...)
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestDiffFingerprint(t *testing.T) {
	e, err := parseExpected(expectedText)
	if err != nil {
		t.Fatal(err)
	}
	var opts []string
	for l := range e.optional {
		opts = append(opts, l)
	}
	slices.Sort(opts)
	retyped := strings.Replace(headFingerprint(t, e, nil, true), "vector(N)", "vector(768)", 1)
	firstConstraint := slices.IndexFunc(e.required, func(l string) bool { return strings.HasPrefix(l, "constraint\t") })
	for _, c := range []struct {
		name  string
		fp    string
		diffs int
	}{
		{"all optional, routines", headFingerprint(t, e, opts, true), 0},
		{"no optional, no routines", headFingerprint(t, e, nil, false), 0},
		{"other dimension", retyped, 0},
		{"one routine missing", headFingerprint(t, e, nil, false) + e.routines[0] + "\n", len(e.routines) - 1},
		{"extra index", headFingerprint(t, e, nil, false) + "index\tx\tCREATE INDEX x ON banks USING btree (name)\n", 1},
		{"missing constraint", strings.Replace(headFingerprint(t, e, nil, false), e.required[firstConstraint]+"\n", "", 1), 1},
		{"restored from pg_dump", strings.NewReplacer(
			"memory_units_bank_id_not_null\tNOT NULL", "memory_units_bank_id_not_null1\tNOT NULL",
			"ANY ((ARRAY['folder'::character varying, 'page'::character varying])::text[])", "ANY (ARRAY[('folder'::character varying)::text, ('page'::character varying)::text])",
		).Replace(headFingerprint(t, e, nil, true)), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if d := diffFingerprint(e, c.fp); len(d) != c.diffs {
				t.Errorf("%d diff lines, want %d: %v", len(d), c.diffs, d)
			}
		})
	}
	swapped := slices.Clone(e.required)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if d := diffFingerprint(e, strings.Join(swapped, "\n")); len(d) != 1 {
		t.Errorf("column order change: %v", d)
	}
}

func TestRevisionErrorTexts(t *testing.T) {
	for _, c := range []struct {
		versions []string
		older    bool
		want     string
	}{
		{[]string{"b6d2f8a4c1e7"}, true, "run hindsight-api 1.3.0 once"},
		{[]string{"ffff00001111"}, false, "does not know"},
		{[]string{"a", "b"}, false, "has 2 rows"},
	} {
		e := &RevisionError{Schema: "public", Versions: c.versions}
		if e.Older() != c.older || !strings.Contains(e.Error(), c.want) {
			t.Errorf("%v: older=%v %q", c.versions, e.Older(), e.Error())
		}
	}
}
