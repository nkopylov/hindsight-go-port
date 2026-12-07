//go:build oracle

package tags

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const minCases = 10000

var (
	vocab   = []string{"a", "b", "user:alice", "project:x", "", "it's", `q"uote`, "日本", "ß", "{}", "$1", "AND", " sp "}
	badKind = []Match{"bogus", "ANY", "", "it's", `a"b`, "any "}
	aliases = []string{"", "mu.", "u.", "d."}
)

func genTags(r *rand.Rand) []string {
	switch r.IntN(6) {
	case 0:
		return nil
	case 1:
		return []string{}
	}
	out := make([]string, 1+r.IntN(4))
	for i := range out {
		out[i] = vocab[r.IntN(len(vocab))]
	}
	return out
}

func genMatch(r *rand.Rand) Match {
	if r.IntN(12) == 0 {
		return badKind[r.IntN(len(badKind))]
	}
	return Matches[r.IntN(len(Matches))]
}

func tagsArg(t []string) any {
	if t == nil {
		return nil
	}
	return t
}

// genGroup builds a JSON tag group of depth <= depth; with bad set it may plant shapes the union
// rejects or accepts only through a later member.
func genGroup(r *rand.Rand, depth int, bad bool) any {
	if bad && r.IntN(25) == 0 {
		return []any{nil, 1, "x", []any{}, true}[r.IntN(5)]
	}
	if depth <= 1 || r.IntN(3) == 0 {
		tags := genTags(r)
		if tags == nil {
			tags = []string{}
		}
		leaf := map[string]any{"tags": tags}
		if r.IntN(2) == 0 {
			leaf["match"] = string(Matches[r.IntN(len(Matches))])
		}
		if r.IntN(4) == 0 {
			leaf["resolve"] = []string{"exact", "fuzzy"}[r.IntN(2)]
		}
		if r.IntN(10) == 0 {
			leaf["extra"] = 1
		}
		if bad {
			switch r.IntN(12) {
			case 0:
				leaf["tags"] = "x"
			case 1:
				leaf["tags"] = []any{"a", 1}
			case 2:
				leaf["match"] = "bogus"
			case 3:
				leaf["resolve"] = nil
			case 4:
				leaf["tags"] = nil
			case 5:
				leaf["and"] = []any{genGroup(r, depth-1, bad)}
			}
		}
		return leaf
	}
	children := func() []any {
		out := make([]any, r.IntN(4))
		for i := range out {
			out[i] = genGroup(r, depth-1, bad)
		}
		return out
	}
	g := map[string]any{}
	switch r.IntN(3) {
	case 0:
		g[[]string{"and", "and", "filters"}[r.IntN(3)]] = children()
	case 1:
		g["or"] = children()
	default:
		g[[]string{"not", "not", "filter"}[r.IntN(3)]] = genGroup(r, depth-1, bad)
	}
	if bad && r.IntN(6) == 0 {
		g[[]string{"and", "or", "not", "filters", "filter"}[r.IntN(5)]] = genGroup(r, depth-1, bad)
	}
	return g
}

func genGroups(r *rand.Rand, bad bool) any {
	if r.IntN(8) == 0 {
		return nil
	}
	out := make([]any, r.IntN(4))
	for i := range out {
		out[i] = genGroup(r, 1+r.IntN(4), bad)
	}
	return out
}

// goGroups decodes the JSON the oracle receives, so both sides validate the same value.
func goGroups(raw json.RawMessage) ([]Group, error) {
	v, err := pyjson.Loads(raw)
	if err != nil || v == nil {
		return nil, err
	}
	return ParseGroups(v)
}

type answer struct {
	class, msg string
	value      any
}

func errAnswer(err error) answer {
	var ve *ValueError
	var ge *GroupError
	switch {
	case errors.As(err, &ve):
		return answer{class: "ValueError", msg: ve.Msg}
	case errors.As(err, &ge):
		return answer{class: "ValidationError"}
	}
	return answer{class: "go-error", msg: err.Error()}
}

func clauseAnswer(c Clause, err error) answer {
	if err != nil {
		return errAnswer(err)
	}
	return answer{value: map[string]any{"sql": c.SQL, "params": c.Params, "next": c.Next}}
}

type testCase struct {
	call  oracle.BatchCall
	local func() answer
}

type target struct {
	name string
	gen  func(r *rand.Rand) testCase
}

var targets = []target{
	{"where_simple", func(r *rand.Rand) testCase {
		tags, num, alias, match := genTags(r), 1+r.IntN(20), aliases[r.IntN(len(aliases))], genMatch(r)
		return testCase{oracle.BatchCall{Fn: "tags.where_simple", Args: map[string]any{
			"tags": tagsArg(tags), "param_num": num, "table_alias": alias, "match": match}},
			func() answer {
				s, err := WhereClauseSimple(tags, num, alias, match)
				if err != nil {
					return errAnswer(err)
				}
				return answer{value: s}
			}}
	}},
	{"where", func(r *rand.Rand) testCase {
		tags, off, alias, match := genTags(r), 1+r.IntN(20), aliases[r.IntN(len(aliases))], genMatch(r)
		args := map[string]any{"tags": tagsArg(tags), "param_offset": off, "table_alias": alias, "match": match}
		if r.IntN(4) == 0 {
			args["value_expr"] = "s.tags"
			return testCase{oracle.BatchCall{Fn: "tags.where", Args: args},
				func() answer { return clauseAnswer(WhereClauseExpr(tags, off, alias, match, "s.tags")) }}
		}
		return testCase{oracle.BatchCall{Fn: "tags.where", Args: args},
			func() answer { return clauseAnswer(WhereClause(tags, off, alias, match)) }}
	}},
	{"parse_groups", func(r *rand.Rand) testCase {
		raw, _ := json.Marshal(genGroups(r, true))
		if string(raw) == "null" {
			raw = []byte("[]")
		}
		return testCase{oracle.BatchCall{Fn: "tags.parse_groups", Args: map[string]any{"groups": json.RawMessage(raw)}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				return answer{value: g}
			}}
	}},
	{"groups_where", func(r *rand.Rand) testCase {
		raw, _ := json.Marshal(genGroups(r, r.IntN(5) == 0))
		off, alias := 1+r.IntN(20), aliases[r.IntN(len(aliases))]
		return testCase{oracle.BatchCall{Fn: "tags.groups_where", Args: map[string]any{
			"groups": json.RawMessage(raw), "param_offset": off, "table_alias": alias}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				return clauseAnswer(GroupsWhereClause(g, off, alias))
			}}
	}},
	{"filter_clause", func(r *rand.Rand) testCase {
		raw, _ := json.Marshal(genGroups(r, false))
		tags, match, off := genTags(r), genMatch(r), 1+r.IntN(20)
		return testCase{oracle.BatchCall{Fn: "tags.filter_clause", Args: map[string]any{
			"tags": tagsArg(tags), "match": match, "groups": json.RawMessage(raw), "param_offset": off}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				return clauseAnswer(FilterClause(tags, match, g, off))
			}}
	}},
	{"filter_active", func(r *rand.Rand) testCase {
		raw, _ := json.Marshal(genGroups(r, false))
		tags, match := genTags(r), genMatch(r)
		return testCase{oracle.BatchCall{Fn: "tags.filter_active", Args: map[string]any{
			"tags": tagsArg(tags), "match": match, "groups": json.RawMessage(raw)}},
			func() answer {
				g, err := goGroups(raw)
				if err != nil {
					return errAnswer(err)
				}
				return answer{value: FilterActive(tags, match, g)}
			}}
	}},
	{"index_only", func(r *rand.Rand) testCase {
		tags, match := genTags(r), genMatch(r)
		return testCase{oracle.BatchCall{Fn: "tags.index_only", Args: map[string]any{"tags": tagsArg(tags), "match": match}},
			func() answer {
				b, err := IndexOnly(tags, match)
				if err != nil {
					return errAnswer(err)
				}
				return answer{value: b}
			}}
	}},
}

func canonical(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}

func compare(want oracle.Result, got answer) string {
	if want.Err != nil {
		if got.class != want.Err.Class || (got.class != "ValidationError" && got.msg != want.Err.Msg) {
			return fmt.Sprintf("python %s: %q; go %s: %q %v", want.Err.Class, want.Err.Msg, got.class, got.msg, got.value)
		}
		return ""
	}
	if got.class != "" {
		return fmt.Sprintf("python %s; go %s: %q", want.Raw, got.class, got.msg)
	}
	var w any
	if err := json.Unmarshal(want.Raw, &w); err != nil {
		return err.Error()
	}
	g, err := canonical(got.value)
	if err != nil {
		return err.Error()
	}
	if !reflect.DeepEqual(w, g) {
		gb, _ := json.Marshal(g)
		return fmt.Sprintf("\npython %s\n    go %s", want.Raw, gb)
	}
	return ""
}

func TestOracleSQL(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.name, func(t *testing.T) {
			r, n := oracletest.Rand(t), max(oracletest.N(), minCases)
			cases := make([]testCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range cases {
				cases[i] = tg.gen(r)
				calls[i] = cases[i].call
			}
			res, err := pool.CallMany(context.Background(), calls, 500)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			mismatches, outcomes := 0, map[string]int{}
			for i, want := range res {
				if want.Err != nil {
					outcomes[want.Err.Class]++
				} else {
					outcomes["ok"]++
				}
				if msg := compare(want, cases[i].local()); msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(cases[i].call.Args)
						t.Errorf("case %d args %s: %s", i, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; python outcomes %v", tg.name, n, mismatches, outcomes)
		})
	}
}
