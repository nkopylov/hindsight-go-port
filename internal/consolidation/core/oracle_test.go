//go:build oracle

package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var (
	tagVocab   = []string{"a", "b", "c", "user:alice", "user:bob", "company:acme", "company:globex", "team:exec", "session:1", "seed:x", "builtin-memory:user", "é", "日本", "x*y", "[a]", "a?"}
	globVocab  = []string{"*", "user:*", "company:*", "team:*", "*:1", "a*", "*a*", "[ab]*", "u?er:*", "[!a]*", "session:[0-9]", "[z-a]*", "missing:*"}
	modeVocab  = []string{"per_tag", "all_combinations", "shared", "combined"}
	textVocab  = []string{"", " ", "Ana lives in Porto", "Ana lives in Porto.", "TLS is on", "tls  is\ton", "x\x01y", "end!", "（注）", "line\nbreak", " nbsp ", "Ana cycles.", "repeat"}
	isoVocab   = []string{"2026-03-05T09:00:00+00:00", "2026-03-05T09:00:00Z", "2026-03-05T10:00:00+01:00", "2026-03-05T09:00:00", "2026-03-05", "2026-03-05T09:00:00.123456-08:00", "2026-03-06T00:00:00+05:30", "0001-01-01T00:00:00", "9999-12-31T23:59:59+00:00", "0001-01-01T05:00:00+05:00", "2026-03-05T09:00:00+00:00:30", "garbage", "2026-02-30", "2025-12-31T23:59:59.999999+00:00"}
	factIDPool = []string{"F1", "F2", "F3", "u-1", " F1 "}
	obsIDPool  = []string{"O1", "O2", "o-x", "O9"}
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func some[T any](r *rand.Rand, l []T, n int) []T {
	out := make([]T, r.IntN(n+1))
	for i := range out {
		out[i] = pick(r, l)
	}
	return out
}

// py is v as Python decodes it from the JSON the oracle receives.
func py(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	out, err := pyjson.Loads(b)
	if err != nil {
		panic(err)
	}
	return out
}

func genTags(r *rand.Rand) []string { return some(r, tagVocab, 4) }

func genScopeList(r *rand.Rand) []any {
	out := make([]any, r.IntN(4))
	for i := range out {
		scope := make([]any, r.IntN(3))
		for k := range scope {
			if r.IntN(2) == 0 {
				scope[k] = pick(r, globVocab)
			} else {
				scope[k] = pick(r, tagVocab)
			}
		}
		out[i] = scope
	}
	return out
}

// genSpec is an observation_scopes value as the column holds it, decoded or as JSON text.
func genSpec(r *rand.Rand, explicitOnly bool) any {
	var v any
	switch r.IntN(5) {
	case 0:
		v = nil
	case 1:
		v = pick(r, modeVocab)
	default:
		v = genScopeList(r)
	}
	if !explicitOnly && r.IntN(8) == 0 {
		v = pick(r, []any{"bogus", "a*", "[[\"a\"]", "null", "5"})
	}
	if v != nil && r.IntN(3) == 0 {
		b, _ := json.Marshal(v)
		return string(b)
	}
	return v
}

func raised(err error) any {
	var e *pyval.Exception
	if errors.As(err, &e) {
		return oracletest.Raised{Class: e.Class}
	}
	panic(err)
}

func orRaise(v any, err error) any {
	if err != nil {
		return raised(err)
	}
	return v
}

func dtOut(d *pyiso.DateTime) any {
	if d == nil {
		return nil
	}
	off := float64(d.OffsetUS) / 1e6
	return map[string]any{"y": d.Year, "mo": d.Month, "d": d.Day, "h": d.Hour, "mi": d.Minute, "s": d.Second,
		"us": d.Microsecond, "utcoffset_s": off, "tzname": d.TZName(), "iso": d.Isoformat()}
}

func memArgs(tags []string, spec any) map[string]any {
	return map[string]any{"tags": tags, "observation_scopes": spec}
}

func genPattern(r *rand.Rand) any {
	switch r.IntN(10) {
	case 0:
		return "company:*"
	case 1:
		return map[string]any{"tags": []any{}}
	case 2:
		return map[string]any{"tags": []any{"company:*", 3}}
	case 3:
		return map[string]any{"tags": []any{"", "a"}}
	}
	p := map[string]any{"tags": some(r, append(slices.Clone(globVocab), tagVocab...), 3)}
	if len(p["tags"].([]string)) == 0 {
		p["tags"] = []string{pick(r, globVocab)}
	}
	switch r.IntN(6) {
	case 0:
		p["tags_match"] = "exact"
	case 1:
		p["tags_match"] = "all"
	case 2:
		p["tags_match"] = pick(r, []any{"exat", nil, 1, true})
	case 3:
		if r.IntN(20) == 0 {
			p["tags_match"] = []any{"exact"}
		}
	}
	return p
}

func genIntSetting(r *rand.Rand) any {
	return pick(r, []any{0, 3, 20, -1, 1024, true, "20", json.Number("3.0"), nil})
}

func genStrategy(r *rand.Rand) any {
	switch r.IntN(12) {
	case 0:
		return "junk"
	case 1:
		return nil
	case 2:
		return map[string]any{"scopes": "company:*", "observations_mission": "m"}
	}
	e := map[string]any{}
	if r.IntN(8) != 0 {
		scopes := make([]any, r.IntN(3)+1)
		for i := range scopes {
			scopes[i] = genPattern(r)
		}
		e["scopes"] = scopes
	}
	if r.IntN(2) == 0 {
		e["observations_mission"] = pick(r, []any{"Generic brief.", "", "   ", 42, "Team brief."})
	}
	for _, k := range []string{"max_observations_per_scope", "consolidation_source_facts_max_tokens", "consolidation_source_facts_max_tokens_per_observation"} {
		if r.IntN(3) == 0 {
			e[k] = genIntSetting(r)
		}
	}
	return e
}

func genStrategies(r *rand.Rand) any {
	if r.IntN(15) == 0 {
		return pick(r, []any{nil, "not-a-list", map[string]any{}})
	}
	out := make([]any, r.IntN(4))
	for i := range out {
		out[i] = genStrategy(r)
	}
	return out
}

func genScopeLimits(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return nil
	}
	out := make([]any, r.IntN(3))
	for i := range out {
		switch r.IntN(6) {
		case 0:
			out[i] = "x"
		case 1:
			out[i] = map[string]any{"scope": []any{}, "limit": 1}
		default:
			out[i] = map[string]any{"scope": some(r, globVocab, 2), "limit": genIntSetting(r)}
		}
	}
	return out
}

func genConfig(r *rand.Rand) map[string]any {
	return map[string]any{"consolidation_strategies": genStrategies(r), "observation_scope_limits": genScopeLimits(r),
		"max_observations_per_scope": pick(r, []int{-1, 0, 50})}
}

func scopeConfig(c map[string]any) *ScopeConfig {
	return &ScopeConfig{ConsolidationStrategies: py(c["consolidation_strategies"]),
		ObservationScopeLimits: py(c["observation_scope_limits"]), MaxObservationsPerScope: int64(c["max_observations_per_scope"].(int))}
}

func genNoteText(r *rand.Rand) string {
	var b strings.Builder
	b.WriteString(pick(r, textVocab))
	for range r.IntN(4) {
		b.WriteString(pick(r, []string{" ", "  ", "\n", " ", "", "\t"}))
		b.WriteString(pick(r, []string{"(2026-01-02 10:00: Ana lived in Lyon.)", "(2025-12-31 23:59: older.)",
			"(٢٠٢٦-٠١-٠٢ ١٠:٠٠: digits.)", "(2026-01-02 10:00 no colon)", "(2026-01-02: short)", "(2026-01-02 10:00: Ana lived in Lyon.)", "tail"}))
	}
	return b.String()
}

func genNotes(r *rand.Rand) []string {
	return some(r, []string{"(2026-01-02 10:00: Ana lived in Lyon.)", "(2026-02-01 08:00: b.)", "(2024-05-05 05:05: c.)", "(2026-01-02 10:00: Ana lived in Lyon.)", "x"}, 4)
}

func ptr(s string) *string { return &s }

func genResponse(r *rand.Rand) FactBatchResponse {
	resp := FactBatchResponse{Facts: []FactDecision{}, Deletes: []DeleteAction{}}
	for range r.IntN(5) {
		f := FactDecision{
			FactID: pick(r, append([]string{""}, factIDPool...)),
			About:  pick(r, []string{"Ana", "", "it's \"q\"", "lunch"}),
			Kind:   pick(r, []string{"lasting", "momentary", "", "durable"}),
			Adds:   pick(r, []string{"yes", "no", ""}),
			New:    some(r, textVocab, 3),
		}
		if f.New == nil {
			f.New = []string{}
		}
		f.Existing = []ObservationChange{}
		for range r.IntN(4) {
			f.Existing = append(f.Existing, ObservationChange{
				ObservationID:    pick(r, append(slices.Clone(obsIDPool), factIDPool...)),
				ObservationAbout: pick(r, []string{"", "Ana"}),
				Effect:           pick(r, []string{"repeats", "changes", "ends", "unrelated", "", "bogus"}),
				ObservationText:  pick(r, textVocab),
				Text:             pick(r, textVocab),
			})
		}
		switch r.IntN(4) {
		case 0:
			f.SameAsFact = ptr(pick(r, append([]string{""}, factIDPool...)))
		}
		resp.Facts = append(resp.Facts, f)
	}
	for range r.IntN(3) {
		d := DeleteAction{ObservationID: pick(r, obsIDPool), Reason: pick(r, []string{"", "dup"})}
		if r.IntN(2) == 0 {
			d.MergedInto = ptr(pick(r, append([]string{""}, obsIDPool...)))
		}
		resp.Deletes = append(resp.Deletes, d)
	}
	return resp
}

func clone(resp FactBatchResponse) *FactBatchResponse {
	b, _ := json.Marshal(resp)
	var out FactBatchResponse
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	out.ApplyValidators()
	return &out
}

func genRealID(r *rand.Rand) map[string]string {
	m := map[string]string{}
	for range r.IntN(5) {
		k := pick(r, []string{"F1", "F2", "O1", "O2", "F3"})
		m[k] = pick(r, []string{"u-1", "u-2", "o-1", "o-2"})
	}
	return m
}

func genPairs(r *rand.Rand) [][]string {
	out := [][]string{}
	for range r.IntN(5) {
		out = append(out, []string{pick(r, factIDPool), pick(r, obsIDPool)})
	}
	return out
}

func pairSet(ps [][]string) func(f, o string) bool {
	return func(f, o string) bool {
		return slices.ContainsFunc(ps, func(p []string) bool { return p[0] == f && p[1] == o })
	}
}

func genTimes(r *rand.Rand) []any {
	out := make([]any, r.IntN(5))
	for i := range out {
		if r.IntN(4) == 0 {
			out[i] = nil
		} else {
			out[i] = pick(r, isoVocab)
		}
	}
	return out
}

func genISO(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return nil
	}
	v := pick(r, isoVocab)
	if v == "garbage" || v == "2026-02-30" {
		if r.IntN(4) != 0 {
			return nil
		}
	}
	return v
}

var targets = map[string]func(r *rand.Rand) oracletest.Case{
	"batch_key": func(r *rand.Rand) oracletest.Case {
		tags, spec := genTags(r), genSpec(r, false)
		return oracletest.Case{Fn: "consolidation.batch_key", Args: map[string]any{"memory": memArgs(tags, spec)},
			Want: func() any { return orRaise(BatchKey(tags, py(spec))) }}
	},
	"resolve_obs_tags_list": func(r *rand.Rand) oracletest.Case {
		tags, spec := genTags(r), genSpec(r, true)
		return oracletest.Case{Fn: "consolidation.resolve_obs_tags_list", Args: map[string]any{"memory": memArgs(tags, spec)},
			Want: func() any { return orRaise(ResolveObsTagsList(tags, py(spec))) }}
	},
	"expand_scope_globs": func(r *rand.Rand) oracletest.Case {
		scopes, tags := genScopeList(r), genTags(r)
		return oracletest.Case{Fn: "consolidation.expand_scope_globs", Args: map[string]any{"scopes": scopes, "tags": tags},
			Want: func() any {
				s, err := explicitScopes(py(scopes))
				if err != nil {
					return raised(err)
				}
				return orRaise(ExpandScopeGlobs(s, tags))
			}}
	},
	"resolve_write_scopes": func(r *rand.Rand) oracletest.Case {
		tags, spec := genTags(r), genSpec(r, false)
		return oracletest.Case{Fn: "consolidation.resolve_write_scopes", Args: map[string]any{"memory": memArgs(tags, spec)},
			Want: func() any { return orRaise(ResolveWriteScopes(tags, py(spec))) }}
	},
	"scope_sort_key": func(r *rand.Rand) oracletest.Case {
		scope := genTags(r)
		return oracletest.Case{Fn: "consolidation.scope_sort_key", Args: map[string]any{"scope": scope},
			Want: func() any { return ScopeSortKey(scope) }}
	},
	"fair_group_slice": func(r *rand.Rand) oracletest.Case {
		type mem struct {
			id   string
			tags []string
			spec any
		}
		var mems []mem
		args := []any{}
		for i := range r.IntN(12) {
			m := mem{fmt.Sprint(i), some(r, tagVocab[:6], 2), genSpec(r, false)}
			if r.IntN(3) == 0 {
				m.spec = nil
			}
			mems = append(mems, m)
			args = append(args, map[string]any{"unit_id": m.id, "tags": m.tags, "observation_scopes": m.spec})
		}
		limit, quota := r.IntN(10)-1, r.IntN(4)
		return oracletest.Case{Fn: "consolidation.fair_group_slice",
			Args: map[string]any{"memories": args, "limit": limit, "quota": quota},
			Want: func() any {
				taken, err := FairGroupSlice(mems, func(m mem) ([]string, any) { return m.tags, py(m.spec) }, limit, quota)
				if err != nil {
					return raised(err)
				}
				ids := []string{}
				for _, m := range taken {
					ids = append(ids, m.id)
				}
				return ids
			}}
	},
	"parse_strategies": func(r *rand.Rand) oracletest.Case {
		raw := genStrategies(r)
		return oracletest.Case{Fn: "consolidation.parse_strategies", Args: map[string]any{"raw": raw},
			Want: func() any {
				s, err := ParseStrategies(py(raw))
				if s == nil {
					s = []Strategy{}
				}
				return orRaise(s, err)
			}}
	},
	"strategy_for_scope": func(r *rand.Rand) oracletest.Case {
		c, tags := genConfig(r), genTags(r)
		return oracletest.Case{Fn: "consolidation.strategy_for_scope", Args: map[string]any{"config": c, "fact_tags": tags},
			Want: func() any { return orRaise(StrategyForScope(scopeConfig(c), tags)) }}
	},
	"effective_scope_limit": func(r *rand.Rand) oracletest.Case {
		c, tags := genConfig(r), genTags(r)
		return oracletest.Case{Fn: "consolidation.effective_scope_limit", Args: map[string]any{"config": c, "fact_tags": tags},
			Want: func() any { return orRaise(EffectiveScopeLimit(scopeConfig(c), tags)) }}
	},
	"norm_obs_text": func(r *rand.Rand) oracletest.Case {
		text := strings.Join(some(r, textVocab, 3), pick(r, []string{" ", " ", "\x1c", "\r\n"}))
		return oracletest.Case{Fn: "consolidation.norm_obs_text", Args: map[string]any{"text": text},
			Want: func() any { return NormObsText(text) }}
	},
	"latest_time": func(r *rand.Rand) oracletest.Case {
		values := genTimes(r)
		return oracletest.Case{Fn: "consolidation.latest_time", Args: map[string]any{"values": values},
			Want: func() any {
				d, err := LatestTime(values...)
				if err != nil {
					return raised(err)
				}
				return dtOut(d)
			}}
	},
	"fact_sentence": func(r *rand.Rand) oracletest.Case {
		text := strings.Join(some(r, append(slices.Clone(textVocab), " | When: 2026", "|", " | "), 3), pick(r, []string{"", " | ", " |"}))
		return oracletest.Case{Fn: "consolidation.fact_sentence", Args: map[string]any{"fact": map[string]any{"text": text}},
			Want: func() any { return FactSentence(text) }}
	},
	"with_earlier_states": func(r *rand.Rand) oracletest.Case {
		text, notes := genNoteText(r), genNotes(r)
		return oracletest.Case{Fn: "consolidation.with_earlier_states", Args: map[string]any{"text": text, "notes": notes},
			Want: func() any { return WithEarlierStates(text, notes) }}
	},
	"with_real_ids": func(r *rand.Rand) oracletest.Case {
		resp, realID := genResponse(r), genRealID(r)
		return oracletest.Case{Fn: "consolidation.with_real_ids", Args: map[string]any{"response": resp, "real_id": realID},
			Want: func() any { return clone(resp).WithRealIDs(realID) }}
	},
	"to_actions": func(r *rand.Rand) oracletest.Case {
		resp := genResponse(r)
		pool := map[string]string{}
		for _, id := range some(r, obsIDPool[:3], 3) {
			pool[id] = genNoteText(r)
		}
		states := map[string]string{}
		var notes []FactNote
		for _, id := range some(r, factIDPool[:4], 4) {
			states[id] = pick(r, []string{"2026-01-02 10:00: Ana lived in Lyon.", "Ana moved.", "2025-12-31 23:59: older."})
		}
		for _, id := range slices.Sorted(maps.Keys(states)) {
			notes = append(notes, FactNote{id, states[id]})
		}
		after, marked := genPairs(r), genPairs(r)
		return oracletest.Case{Fn: "consolidation.to_actions",
			Args: map[string]any{"response": resp, "pool_text": pool, "earlier_states": states, "stated_after": after, "marked": marked},
			Want: func() any { return orRaise(clone(resp).ToActions(pool, notes, pairSet(after), pairSet(marked))) }}
	},
	"aggregate_source_fields": func(r *rand.Rand) oracletest.Case {
		var sources []SourceFields
		args := []any{}
		for range r.IntN(4) {
			s := SourceFields{EventDate: genISO(r), OccurredStart: genISO(r), OccurredEnd: genISO(r), MentionedAt: genISO(r)}
			a := map[string]any{"event_date": s.EventDate, "occurred_start": s.OccurredStart, "occurred_end": s.OccurredEnd, "mentioned_at": s.MentionedAt}
			if r.IntN(3) != 0 {
				s.Tags = genTags(r)
				a["tags"] = s.Tags
			}
			sources = append(sources, s)
			args = append(args, a)
		}
		var tags []string
		argTags := any(nil)
		if r.IntN(2) == 0 {
			tags = genTags(r)
			if tags == nil {
				tags = []string{}
			}
			argTags = tags
		}
		return oracletest.Case{Fn: "consolidation.aggregate_source_fields", Args: map[string]any{"sources": args, "tags": argTags},
			Want: func() any {
				agg, err := AggregateSourceFields(sources, tags)
				if err != nil {
					return raised(err)
				}
				return map[string]any{"event_date": dtOut(agg.EventDate), "occurred_start": dtOut(agg.OccurredStart),
					"occurred_end": dtOut(agg.OccurredEnd), "mentioned_at": dtOut(agg.MentionedAt), "tags": agg.Tags}
			}}
	},
	"preview_strategies": func(r *rand.Rand) oracletest.Case {
		raw := make([]any, r.IntN(4))
		for i := range raw {
			raw[i] = genStrategy(r)
		}
		var scopes []ScopeCount
		args := []any{}
		for range r.IntN(8) {
			sc := ScopeCount{Tags: genTags(r), Count: r.IntN(10)}
			if sc.Tags == nil {
				sc.Tags = []string{}
			}
			scopes = append(scopes, sc)
			args = append(args, []any{sc.Tags, sc.Count})
		}
		limit, complete := r.IntN(6)-2, r.IntN(2) == 0
		return oracletest.Case{Fn: "consolidation.preview_strategies",
			Args: map[string]any{"raw": raw, "scopes": args, "sample_limit": limit, "complete": complete},
			Want: func() any {
				rawPy, _ := py(raw).([]any)
				if rawPy == nil {
					rawPy = []any{}
				}
				return orRaise(PreviewStrategies(rawPy, scopes, limit, complete))
			}}
	},
}

func TestOracleCore(t *testing.T) {
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		t.Run(name, func(t *testing.T) {
			cases := make([]oracletest.Case, n)
			for i := range cases {
				cases[i] = targets[name](r)
			}
			oracletest.Run(t, pool, cases)
		})
	}
}
