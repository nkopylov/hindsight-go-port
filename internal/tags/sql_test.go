package tags

import (
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestWhereClauseGoldens(t *testing.T) {
	c, err := WhereClause([]string{"user_a"}, 3, "mu.", AnyStrict)
	if err != nil {
		t.Fatal(err)
	}
	want := Clause{"AND mu.tags IS NOT NULL AND mu.tags != '{}' AND mu.tags && $3", []any{[]string{"user_a"}}, 4}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("got %#v", c)
	}
	c, _ = WhereClause(nil, 2, "", Exact)
	if c.SQL != "AND (tags IS NULL OR tags = '{}')" || c.Next != 2 || len(c.Params) != 0 {
		t.Fatalf("exact empty: %#v", c)
	}
	if _, err := WhereClause([]string{"a"}, 1, "", "it's"); err == nil ||
		err.Error() != `Unknown tags_match "it's"; expected one of ('any', 'all', 'any_strict', 'all_strict', 'exact')` {
		t.Fatalf("err %v", err)
	}
}

func TestGroupsWhereClauseGolden(t *testing.T) {
	v, err := pyjson.LoadsString(`[{"tags": ["user:alice"], "match": "all_strict"},
		{"or": [{"tags": ["a"], "match": "any"}, {"not": {"tags": [], "match": "exact"}}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := ParseGroups(v)
	if err != nil {
		t.Fatal(err)
	}
	c, err := GroupsWhereClause(groups, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "AND (tags IS NOT NULL AND tags != '{}' AND tags @> $3) AND " +
		"((tags IS NULL OR tags = '{}' OR tags && $4) OR NOT (tags IS NULL OR tags = '{}'))"
	if c.SQL != want || c.Next != 5 || len(c.Params) != 2 {
		t.Fatalf("got %#v", c)
	}
}

func TestParseGroupLeftToRight(t *testing.T) {
	v, _ := pyjson.LoadsString(`{"and": [{"tags": 1}], "or": [{"tags": ["x"]}]}`)
	g, err := ParseGroup(v)
	if err != nil || g.Kind != Or || g.Filters[0].Match != AnyStrict || g.Filters[0].Resolve != ResolveExact {
		t.Fatalf("got %#v, %v", g, err)
	}
	v, _ = pyjson.LoadsString(`{"tags": "x"}`)
	if _, err := ParseGroup(v); err == nil {
		t.Fatal("string tags accepted")
	}
}
