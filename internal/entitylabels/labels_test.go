package entitylabels

import (
	"slices"
	"testing"
)

// test_relabelled_unit_tags_rule (upstream 14d512b0f).
func TestRelabelledUnitTagsRule(t *testing.T) {
	unit := []string{"scope:first", "category:durable", "plain"}
	none, category := map[string]bool{}, map[string]bool{"category": true}
	cases := []struct {
		existing, newTags, prev []string
		keys                    map[string]bool
		want                    []string
	}{
		{unit, []string{"plain"}, []string{"scope:first", "plain"}, none, []string{"category:durable", "plain"}},
		{unit, []string{"plain"}, []string{"category:durable", "scope:first", "plain"}, category, []string{"category:durable", "plain"}},
		{[]string{"hr"}, []string{"public"}, []string{"public"}, none, []string{"hr"}},
		{[]string{}, []string{"public"}, []string{"public"}, none, []string{}},
		{[]string{"hr"}, []string{"team"}, []string{"public"}, none, []string{"hr", "team"}},
		{[]string{"public", "hr"}, []string{"team"}, []string{"public"}, none, []string{"hr", "team"}},
		{unit, []string{"t2"}, nil, category, []string{"t2", "category:durable"}},
		{unit, []string{"t2"}, nil, none, []string{"t2"}},
	}
	for i, c := range cases {
		if got := RelabelledUnitTags(c.existing, c.newTags, c.prev, c.keys); !slices.Equal(got, c.want) {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}
