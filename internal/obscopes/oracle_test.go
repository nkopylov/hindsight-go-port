//go:build oracle

package obscopes_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/obscopes"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	vocab     = []string{"a", "b", "c", "topic:x", "topic:y", "user:alice", "user:bob", "session:1", "é", "日本", "x*", "[a]", "-", "a-b"}
	globs     = []string{"topic:*", "user:*", "*", "missing:*", "*:x", "a*", "*a*", "[ab]*", "t?pic:*", "[!a]", "session:[0-9]"}
	modes     = []string{"per_tag", "all_combinations", "shared", "combined"}
	patAlpha  = []rune("abc-z!^[]*?\\:é&~|")
	nameAlpha = []rune("abc-z:é]![\\^")
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func genTags(r *rand.Rand) []any {
	out := make([]any, r.IntN(5))
	for i := range out {
		out[i] = pick(r, vocab)
	}
	return out
}

func genScopes(r *rand.Rand) any {
	switch r.IntN(8) {
	case 0:
		return nil
	case 1, 2:
		return pick(r, modes)
	case 3:
		return pick(r, []string{"bogus", "a*", ""})
	}
	out := make([]any, r.IntN(4))
	for i := range out {
		s := make([]any, r.IntN(3))
		for k := range s {
			if r.IntN(2) == 0 {
				s[k] = pick(r, globs)
			} else {
				s[k] = pick(r, vocab)
			}
		}
		out[i] = s
	}
	return out
}

func genString(r *rand.Rand, alpha []rune, n int) string {
	rs := make([]rune, r.IntN(n+1))
	for i := range rs {
		rs[i] = pick(r, alpha)
	}
	return string(rs)
}

func strs(l []any) []string {
	if l == nil {
		return nil
	}
	out := make([]string, len(l))
	for i, x := range l {
		out[i] = x.(string)
	}
	return out
}

type answer struct {
	Value any
	Err   bool
}

type tcase struct {
	call oracle.BatchCall
	got  func() answer
}

func goAnswer(v any, err error) answer {
	if err != nil {
		return answer{Err: true}
	}
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return answer{Value: out}
}

var targets = map[string]func(r *rand.Rand) tcase{
	"fnmatchcase": func(r *rand.Rand) tcase {
		pat := genString(r, patAlpha, 8)
		name := genString(r, nameAlpha, 6)
		if r.IntN(3) == 0 {
			name = pick(r, vocab)
			pat = pick(r, globs)
		}
		return tcase{oracle.BatchCall{Fn: "obscopes.fnmatchcase", Args: map[string]any{"name": name, "pat": pat}},
			func() answer { return goAnswer(obscopes.FnmatchCase(name, pat)) }}
	},
	"write_scopes_changed": func(r *rand.Rand) tcase {
		ot, os, nt, ns := genTags(r), genScopes(r), genTags(r), genScopes(r)
		if r.IntN(3) == 0 {
			nt = ot
		}
		return tcase{oracle.BatchCall{Fn: "obscopes.write_scopes_changed",
			Args: map[string]any{"old_tags": ot, "old_scopes": os, "new_tags": nt, "new_scopes": ns}},
			func() answer { return goAnswer(obscopes.WriteScopesChanged(strs(ot), os, strs(nt), ns)) }}
	},
	"renamed": func(r *rand.Rand) tcase {
		scopes, old, nw := genScopes(r), genTags(r), genTags(r)
		if r.IntN(2) == 0 && len(old) > 0 {
			nw = append(slices.Clone(old[1:]), pick(r, vocab))
		}
		args := map[string]any{"scopes": scopes, "old_tags": old, "new_tags": nw}
		oldS := strs(old)
		if r.IntN(6) == 0 {
			args["old_tags"], oldS = nil, nil
		}
		return tcase{oracle.BatchCall{Fn: "obscopes.renamed", Args: args},
			func() answer { return goAnswer(obscopes.Renamed(scopes, oldS, strs(nw))) }}
	},
	"relabelled_unit_tags": func(r *rand.Rand) tcase {
		existing, newTags, prev := genTags(r), genTags(r), genTags(r)
		if r.IntN(3) == 0 && len(existing) > 0 {
			prev = append(slices.Clone(existing[1:]), pick(r, vocab))
		}
		keys := map[string]bool{}
		keyList := []any{}
		for range r.IntN(3) {
			k := pick(r, []string{"topic", "user", "session", "a"})
			keys[k] = true
			keyList = append(keyList, k)
		}
		args := map[string]any{"existing": existing, "new_document_tags": newTags, "previous_document_tags": prev, "keys": keyList}
		prevS := strs(prev)
		if r.IntN(4) == 0 {
			args["previous_document_tags"], prevS = nil, nil
		}
		return tcase{oracle.BatchCall{Fn: "obscopes.relabelled_unit_tags", Args: args},
			func() answer {
				return goAnswer(entitylabels.RelabelledUnitTags(strs(existing), strs(newTags), prevS, keys), nil)
			}}
	},
	"label_tag_keys": func(r *rand.Rand) tcase {
		groups := make([]any, r.IntN(4))
		goGroups := make([]any, len(groups))
		for i := range groups {
			key := pick(r, []string{"Topic", "MOOD", "", "user", "İx"})
			tag := pick(r, []any{true, false, "yes", "off", int64(1), int64(0)})
			jsTag := tag
			if n, ok := tag.(int64); ok {
				jsTag = int(n)
			}
			groups[i] = map[string]any{"key": key, "tag": jsTag, "type": "text"}
			m := pyjson.NewOrderedMap()
			m.Set("key", key)
			m.Set("tag", tag)
			m.Set("type", "text")
			goGroups[i] = m
		}
		var labels, goLabels any = groups, goGroups
		if r.IntN(3) == 0 {
			labels = map[string]any{"attributes": groups}
			m := pyjson.NewOrderedMap()
			m.Set("attributes", goGroups)
			goLabels = m
		}
		if len(groups) == 0 && r.IntN(2) == 0 {
			labels, goLabels = nil, nil
		}
		return tcase{oracle.BatchCall{Fn: "obscopes.label_tag_keys", Args: map[string]any{"labels": labels}},
			func() answer {
				keys, err := entitylabels.TagKeys(goLabels)
				out := []string{}
				for k := range keys {
					out = append(out, k)
				}
				slices.Sort(out)
				return goAnswer(out, err)
			}}
	},
}

func TestOracleScopes(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{Script: filepath.Join(dbtest.RepoRoot(), "tools", "pyoracle", "obscopes_server.py")})
	r := oracletest.Rand(t)
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		cases := make([]tcase, oracletest.N())
		calls := make([]oracle.BatchCall, len(cases))
		for i := range cases {
			cases[i] = targets[name](r)
			calls[i] = cases[i].call
		}
		res, err := pool.CallMany(context.Background(), calls, 500)
		if err != nil {
			t.Fatal(err)
		}
		diffs := 0
		for i, c := range cases {
			want := answer{Err: res[i].Err != nil}
			if res[i].Err == nil {
				_ = json.Unmarshal(res[i].Raw, &want.Value)
			}
			if got := c.got(); !reflect.DeepEqual(got, want) {
				if diffs < 5 {
					a, _ := json.Marshal(c.call.Args)
					t.Errorf("%s %s: python %+v (%v), go %+v", name, a, want, res[i].Err, got)
				}
				diffs++
			}
		}
		t.Logf("%s: %d cases, %d differing", name, len(cases), diffs)
	}
}
