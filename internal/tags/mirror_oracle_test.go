package tags

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// mirrorMinCases per target; three targets give the plan's 100k.
const mirrorMinCases = 34000

var mirrorVocab = []string{"a", "b", "c", "A", "user:alice", "user:bob", "", " a", "ß", "ss", "日本", `q"t`, "{}"}

func mirrorTags(r *rand.Rand, maxLen int) []string {
	switch r.IntN(7) {
	case 0:
		return nil
	case 1:
		return []string{}
	}
	out := make([]string, 1+r.IntN(maxLen))
	for i := range out {
		if r.IntN(2) == 0 {
			out[i] = mirrorVocab[r.IntN(4)]
		} else {
			out[i] = mirrorVocab[r.IntN(len(mirrorVocab))]
		}
	}
	return out
}

func mirrorRows(r *rand.Rand) [][]string {
	out := make([][]string, r.IntN(9))
	for i := range out {
		out[i] = mirrorTags(r, 4)
	}
	return out
}

// mirrorGroup is a valid JSON tag group of depth <= depth; and/or may be empty.
func mirrorGroup(r *rand.Rand, depth int, allowEmpty bool) map[string]any {
	if depth <= 1 || r.IntN(3) == 0 {
		tags := mirrorTags(r, 3)
		if tags == nil {
			tags = []string{}
		}
		leaf := map[string]any{"tags": tags}
		if r.IntN(5) != 0 {
			leaf["match"] = string(Matches[r.IntN(len(Matches))])
		}
		if r.IntN(6) == 0 {
			leaf["resolve"] = "fuzzy"
		}
		return leaf
	}
	if r.IntN(3) == 0 {
		return map[string]any{"not": mirrorGroup(r, depth-1, allowEmpty)}
	}
	lo := 1
	if allowEmpty {
		lo = 0
	}
	children := make([]any, lo+r.IntN(4-lo))
	for i := range children {
		children[i] = mirrorGroup(r, depth-1, allowEmpty)
	}
	return map[string]any{[]string{"and", "or"}[r.IntN(2)]: children}
}

func mirrorGroups(r *rand.Rand, allowEmpty bool) []any {
	if r.IntN(10) == 0 {
		return nil
	}
	out := make([]any, r.IntN(4))
	for i := range out {
		out[i] = mirrorGroup(r, 1+r.IntN(4), allowEmpty)
	}
	return out
}

func parsedGroups(t testing.TB, v []any) []Group {
	t.Helper()
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	pv, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	g, err := ParseGroups(pv)
	if err != nil {
		t.Fatalf("generated groups %s do not parse: %v", raw, err)
	}
	return g
}

type mirrorRow struct {
	i    int
	tags []string
}

func mirrorRowTags(r mirrorRow) []string { return r.tags }

func toRows(rows [][]string) []mirrorRow {
	out := make([]mirrorRow, len(rows))
	for i, tags := range rows {
		out[i] = mirrorRow{i, tags}
	}
	return out
}

func kept(rows []mirrorRow) []int {
	out := make([]int, len(rows))
	for i, r := range rows {
		out[i] = r.i
	}
	return out
}

func rowsArg(rows [][]string) []any {
	out := make([]any, len(rows))
	for i, tags := range rows {
		out[i] = tagsArgOf(tags)
	}
	return out
}

func tagsArgOf(t []string) any {
	if t == nil {
		return nil
	}
	return t
}

type mirrorCase struct {
	call  oracle.BatchCall
	local func() (any, error)
}

func mirrorTargets(t testing.TB) map[string]func(r *rand.Rand) mirrorCase {
	return map[string]func(r *rand.Rand) mirrorCase{
		"filter_results_by_tags": func(r *rand.Rand) mirrorCase {
			rows, tags := mirrorRows(r), mirrorTags(r, 3)
			match := Matches[r.IntN(len(Matches))]
			if r.IntN(40) == 0 {
				match = "bogus"
			}
			return mirrorCase{oracle.BatchCall{Fn: "tags.filter_results_by_tags", Args: map[string]any{
				"results": rowsArg(rows), "tags": tagsArgOf(tags), "match": match}},
				func() (any, error) {
					out, err := FilterByTags(toRows(rows), mirrorRowTags, tags, match)
					return kept(out), err
				}}
		},
		"filter_results_by_tag_groups": func(r *rand.Rand) mirrorCase {
			rows, gv := mirrorRows(r), mirrorGroups(r, true)
			groups := parsedGroups(t, gv)
			return mirrorCase{oracle.BatchCall{Fn: "tags.filter_results_by_tag_groups", Args: map[string]any{
				"results": rowsArg(rows), "groups": gv}},
				func() (any, error) { return kept(FilterByGroups(toRows(rows), mirrorRowTags, groups)), nil }}
		},
		"match_group": func(r *rand.Rand) mirrorCase {
			tags, gv := mirrorTags(r, 4), mirrorGroup(r, 1+r.IntN(5), true)
			groups := parsedGroups(t, []any{gv})
			return mirrorCase{oracle.BatchCall{Fn: "tags.match_group", Args: map[string]any{"tags": tagsArgOf(tags), "group": gv}},
				func() (any, error) { return MatchGroup(tags, groups[0]), nil }}
		},
	}
}

func compareMirror(want oracle.Result, got any, err error) string {
	if want.Err != nil {
		var ve *ValueError
		if !errors.As(err, &ve) || want.Err.Class != "ValueError" || ve.Msg != want.Err.Msg {
			return fmt.Sprintf("python %s: %q; go %v %v", want.Err.Class, want.Err.Msg, got, err)
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("python %s; go error %v", want.Raw, err)
	}
	var w, g any
	if e := json.Unmarshal(want.Raw, &w); e != nil {
		return e.Error()
	}
	gb, _ := json.Marshal(got)
	if e := json.Unmarshal(gb, &g); e != nil {
		return e.Error()
	}
	if !reflect.DeepEqual(w, g) {
		return fmt.Sprintf("\npython %s\n    go %s", want.Raw, gb)
	}
	return ""
}

func TestOracleMirror(t *testing.T) {
	if os.Getenv("HS_ORACLE") != "1" {
		t.Skip("HS_ORACLE=1 runs it against tools/pyoracle")
	}
	n := max(oracletest.N(), mirrorMinCases)
	if s := os.Getenv("HS_ORACLE_CASES"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("HS_ORACLE_CASES=%q: %v", s, err)
		}
		n = v
	}
	pool := oracletest.Pool(t, oracle.Options{})
	total := 0
	for _, name := range []string{"filter_results_by_tags", "filter_results_by_tag_groups", "match_group"} {
		gen := mirrorTargets(t)[name]
		t.Run(name, func(t *testing.T) {
			r := oracletest.Rand(t)
			cases := make([]mirrorCase, n)
			calls := make([]oracle.BatchCall, n)
			for i := range cases {
				cases[i] = gen(r)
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
				got, gerr := cases[i].local()
				if msg := compareMirror(want, got, gerr); msg != "" {
					mismatches++
					if mismatches <= 20 {
						a, _ := json.Marshal(cases[i].call.Args)
						t.Errorf("case %d args %s: %s", i, a, msg)
					}
				}
			}
			t.Logf("target %s: %d cases, %d mismatches; python outcomes %v", name, n, mismatches, outcomes)
		})
		total += n
	}
	t.Logf("%d cases in all", total)
}
