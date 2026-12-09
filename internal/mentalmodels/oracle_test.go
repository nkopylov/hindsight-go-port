//go:build oracle

package mentalmodels

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

var (
	tagVocab   = []string{"user:dan", "user:kate", "project:x", "type:note", "type:", "Тег", "a", "b"}
	matchVocab = []string{"any", "all", "any_strict", "all_strict", "exact"}
	factTypes  = []string{"world", "experience", "observation", "mental_model"}
)

func sample(r *rand.Rand, pool []string, n int) []any {
	out := []any{}
	for _, i := range r.Perm(len(pool))[:n] {
		out = append(out, pool[i])
	}
	return out
}

func genTagGroup(r *rand.Rand, depth int) any {
	hi := 9
	if depth >= 2 {
		hi = 5
	}
	switch k := r.IntN(hi + 1); {
	case k <= 5:
		g := map[string]any{"tags": sample(r, tagVocab, r.IntN(4))}
		if r.Float64() < 0.7 {
			g["match"] = matchVocab[r.IntN(len(matchVocab))]
		}
		if r.IntN(20) == 0 {
			g["resolve"] = "exact"
		}
		return g
	case k == 6 || k == 7:
		var fs []any
		for range 1 + r.IntN(3) {
			fs = append(fs, genTagGroup(r, depth+1))
		}
		return map[string]any{[]string{"and", "or"}[k-6]: fs}
	case k == 8:
		return map[string]any{"not": genTagGroup(r, depth+1)}
	}
	return map[string]any{"bogus": 1}
}

func genGroups(r *rand.Rand, lo, hi int) []any {
	out := []any{}
	for range lo + r.IntN(hi-lo+1) {
		out = append(out, genTagGroup(r, 0))
	}
	return out
}

func genTrigger(r *rand.Rand) map[string]any {
	if r.Float64() < 0.1 {
		return nil
	}
	keys := []string{"mode", "fact_types", "exclude_mental_models", "refresh_after_consolidation", "refresh_cron", "tags_match",
		"tag_groups", "scope_tag_groups", "min_refresh_interval_seconds", "max_tokens"}
	t := map[string]any{}
	for _, i := range r.Perm(len(keys))[:r.IntN(6)] {
		switch k := keys[i]; k {
		case "mode":
			t[k] = []any{"delta", "full", nil}[r.IntN(3)]
		case "fact_types":
			if r.Float64() < 0.9 {
				t[k] = sample(r, factTypes, r.IntN(4))
			} else {
				t[k] = nil
			}
		case "exclude_mental_models", "refresh_after_consolidation":
			t[k] = []any{true, false, nil}[r.IntN(3)]
		case "refresh_cron":
			t[k] = []any{"0 * * * *", "", nil}[r.IntN(3)]
		case "tags_match":
			t[k] = append([]any{"", nil}, sample(r, matchVocab, len(matchVocab))...)[r.IntN(7)]
		case "tag_groups", "scope_tag_groups":
			if r.Float64() < 0.9 {
				t[k] = genGroups(r, 0, 2)
			} else {
				t[k] = nil
			}
		case "min_refresh_interval_seconds":
			t[k] = []any{0, 30, -5, "45", "abc", 2.7, nil, []any{1}}[r.IntN(8)]
		default:
			t[k] = []any{1024, nil}[r.IntN(2)]
		}
	}
	return t
}

// toPy is v as the decoded-JSON value the engine receives.
func toPy(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pyjson.Loads(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func trigMap(t *testing.T, v any) *pyjson.OrderedMap {
	if v == nil {
		return nil
	}
	m, _ := toPy(t, v).(*pyjson.OrderedMap)
	return m
}

func raised(err error) any {
	switch err.(type) {
	case *ValidationError:
		return oracletest.Raised{Class: "ValidationError"}
	case *TriggerTypeError:
		return oracletest.Raised{Class: "AttributeError"}
	}
	return oracletest.Raised{Class: fmt.Sprintf("go:%T", err)}
}

// plain is a pyjson value as encoding/json values, for comparison.
func plain(t *testing.T, v any) any {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func groupsOut(t *testing.T, gs []tags.Group) any {
	if gs == nil {
		return nil
	}
	out := make([]any, len(gs))
	for i, g := range gs {
		out[i] = plain(t, GroupDump(g))
	}
	return out
}

func tzName(at time.Time) any {
	if at.Location() == pyfmt.Naive {
		return nil
	}
	_, off := at.Zone()
	if off == 0 {
		return "UTC"
	}
	sign := '+'
	if off < 0 {
		sign, off = '-', -off
	}
	return fmt.Sprintf("UTC%c%02d:%02d", sign, off/3600, off/60%60)
}

func dtOut(at time.Time) any {
	var off any
	if at.Location() != pyfmt.Naive {
		_, o := at.Zone()
		off = float64(o)
	}
	return map[string]any{"y": at.Year(), "mo": int(at.Month()), "d": at.Day(), "h": at.Hour(), "mi": at.Minute(),
		"s": at.Second(), "us": at.Nanosecond() / 1000, "utcoffset_s": off, "tzname": tzName(at), "iso": pyfmt.Isoformat(at)}
}

func parseISO(t *testing.T, s any) *time.Time {
	str, ok := s.(string)
	if !ok {
		return nil
	}
	at, err := time.Parse(time.RFC3339, str)
	if err != nil {
		if at, err = time.ParseInLocation("2006-01-02T15:04:05", str, pyfmt.Naive); err != nil {
			t.Fatal(err)
		}
		return &at
	}
	if _, off := at.Zone(); off == 0 {
		at = at.UTC()
	} else {
		at = at.In(time.FixedZone("", off))
	}
	return &at
}

func strList(v any) []string {
	if v == nil {
		return nil
	}
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func scopeTriggerCase(t *testing.T, r *rand.Rand) oracletest.Case {
	trig := genTrigger(r)
	var scope []any
	switch r.IntN(3) {
	case 0:
		scope = nil
	case 1:
		scope = []any{}
	default:
		scope = genGroups(r, 1, 2)
	}
	args := map[string]any{"trigger": trig, "tag_scope": scope}
	return oracletest.Case{Fn: "mm.scope_mental_model_trigger", Args: args, Want: func() any {
		var groups []tags.Group
		if scope != nil {
			var err error
			if groups, err = validateGroups(toPy(t, scope)); err != nil {
				return raised(err)
			}
		}
		out, err := ScopeTrigger(trigMap(t, trig), groups)
		if err != nil {
			return raised(err)
		}
		if out == nil {
			return nil
		}
		return plain(t, out)
	}}
}

func staleScopeCase(t *testing.T, r *rand.Rand) oracletest.Case {
	var mmTags any
	switch r.IntN(3) {
	case 0:
	case 1:
		mmTags = []any{}
	default:
		mmTags = sample(r, tagVocab, 2)
	}
	var trig any
	switch r.IntN(3) {
	case 0:
		trig = genTrigger(r)
	case 1:
		b, _ := json.Marshal(genTrigger(r))
		trig = string(b)
	default:
		trig = "{bad"
	}
	seen := []any{nil, "2026-03-07T12:00:00+00:00", "2026-03-07T12:00:00"}[r.IntN(3)]
	refreshed := []any{nil, "2026-01-01T00:00:00+01:00"}[r.IntN(2)]
	args := map[string]any{"key": "mm-1", "tags": mmTags, "trigger": trig, "last_memory_seen_at": seen, "last_refreshed_at": refreshed}
	return oracletest.Case{Fn: "mm.mental_model_stale_scope", Args: args, Want: func() any {
		var goTrig any
		if s, ok := trig.(string); ok {
			goTrig = s
		} else if trig != nil {
			goTrig = toPy(t, trig)
		}
		if m, ok := trig.(map[string]any); ok && m == nil {
			goTrig = nil
		}
		sc, err := MentalModelStaleScope("mm-1", strList(mmTags), goTrig, parseISO(t, seen), parseISO(t, refreshed))
		if err != nil {
			return raised(err)
		}
		if sc == nil {
			return nil
		}
		var tagsOut any
		if sc.Tags != nil {
			tagsOut = sc.Tags
		}
		return map[string]any{"key": sc.Key, "since": dtOut(sc.Since), "fact_types": sc.FactTypes, "tags": tagsOut,
			"tags_match": sc.TagsMatch, "tag_groups": groupsOut(t, sc.TagGroups)}
	}}
}

func pageRowsCase(t *testing.T, r *rand.Rand) oracletest.Case {
	n := r.IntN(8)
	ids := make([]any, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("n%d", i)
	}
	rows := make([]map[string]any, n)
	for i := range rows {
		parents := append(append([]any{nil, nil}, ids...), "ghost")
		var mmTags any
		if r.IntN(2) == 0 {
			mmTags = sample(r, tagVocab, r.IntN(4))
		}
		rows[i] = map[string]any{"id": ids[i], "kind": []string{"page", "page", "folder"}[r.IntN(3)],
			"parent_id": parents[r.IntN(len(parents))], "mm_tags": mmTags,
			"name": []any{nil, "x y", "a", "B"}[r.IntN(4)], "sort_order": []any{nil, 0, 1, 2, -1}[r.IntN(5)]}
	}
	scope := genGroups(r, 1, 2)
	args := map[string]any{"rows": rows, "tag_scope": scope}
	return oracletest.Case{Fn: "pages.page_rows_in_tag_scope", Args: args, Want: func() any {
		groups, err := validateGroups(toPy(t, scope))
		if err != nil {
			return raised(err)
		}
		in := make([]PageRow, n)
		index := map[string]int{}
		for i, row := range rows {
			pr := PageRow{ID: row["id"].(string), Kind: row["kind"].(string), MMTags: strList(row["mm_tags"])}
			if p, ok := row["parent_id"].(string); ok {
				pr.ParentID = &p
			}
			in[i] = pr
			index[pr.ID] = i
		}
		out := []any{}
		for _, pr := range PageRowsInTagScope(in, groups) {
			out = append(out, rows[index[pr.ID]])
		}
		return out
	}}
}

func mergeTriggerCase(t *testing.T, r *rand.Rand) oracletest.Case {
	trig := genTrigger(r)
	args := map[string]any{"trigger": trig}
	var base map[string]any
	if r.Float64() < 0.6 {
		base = genTrigger(r)
		args["base"] = base
	}
	return oracletest.Case{Fn: "mm.merge_trigger", Args: args, Want: func() any {
		out, err := MergeTrigger(trigMap(t, trig), trigMap(t, base))
		if err != nil {
			return oracletest.Raised{Class: "ValueError"}
		}
		return plain(t, out)
	}}
}

func TestOracle(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	pool := oracletest.Pool(t, oracle.Options{Procs: 2})
	for _, tc := range []struct {
		name string
		gen  func(*testing.T, *rand.Rand) oracletest.Case
	}{
		{"ScopeTrigger", scopeTriggerCase},
		{"StaleScope", staleScopeCase},
		{"PageRowsInTagScope", pageRowsCase},
		{"MergeTrigger", mergeTriggerCase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cases := make([]oracletest.Case, n)
			for i := range cases {
				cases[i] = tc.gen(t, r)
			}
			oracletest.Run(t, pool, cases)
		})
	}
}
