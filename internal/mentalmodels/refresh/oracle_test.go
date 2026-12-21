//go:build oracle

package refresh

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels"
	"github.com/nkopylov/hindsight-go-port/internal/mentalmodels/refreshtypes"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

var (
	tagVocab   = []string{"user:dan", "user:kate", "project:x", "type:note", "type:", "Тег", "a", "b"}
	matchVocab = []string{"any", "all", "any_strict", "all_strict", "exact"}
	factTypes  = []string{"world", "experience", "observation", "opinion"}
	uuids      = []string{"3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
		"DEADBEEF-0000-4000-8000-0000000000AA", "11111111-2222-4333-8444-555555555555"}
	words    = []string{"alpha", "Привет", "日本語", "🧠", "{x}", "\t", " ", "naïve", "\x00", "'q'", `"dq"`}
	outcomes = append(append([]string{}, stringsOf(refreshtypes.RefreshOperationOutcomes)...), "bogus_outcome")
	failures = []string{"empty_candidate", "structured_doc_unreadable", "delta_ops_failed", "delta_ops_all_skipped",
		"delta_not_applied", "structured_output_failed", "candidate_rejected", "retrieval_failed", "no_answer",
		"unexpected_error", "no_baseline_content", "source_query_changed", "grounding_gone", "bogus"}
	instants = []any{nil, "2026-03-07T12:00:00+00:00", "2026-03-07T13:00:00+01:00", "2026-03-07T12:00:00.000001+00:00",
		"2026-01-01T00:00:00-05:00", "2026-03-07T12:00:00.5+05:45"}
)

func stringsOf[T ~string](l []T) []string {
	out := make([]string, len(l))
	for i, x := range l {
		out[i] = string(x)
	}
	return out
}

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func sample(r *rand.Rand, pool []string, n int) []any {
	out := []any{}
	for _, i := range r.Perm(len(pool))[:n] {
		out = append(out, pool[i])
	}
	return out
}

func text(r *rand.Rand, hi int) string {
	s := ""
	for i := range r.IntN(hi + 1) {
		if i > 0 {
			s += " "
		}
		s += pick(r, append(append([]string{}, words...), uuids...))
	}
	return s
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
			g["match"] = pick(r, matchVocab)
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
			t[k] = pick(r, []any{"delta", "full", nil})
		case "fact_types":
			if r.Float64() < 0.9 {
				t[k] = sample(r, factTypes, r.IntN(4))
			} else {
				t[k] = nil
			}
		case "exclude_mental_models", "refresh_after_consolidation":
			t[k] = pick(r, []any{true, false, nil})
		case "refresh_cron":
			t[k] = pick(r, []any{"0 * * * *", "", nil})
		case "tags_match":
			t[k] = pick(r, append([]any{"", nil}, sample(r, matchVocab, len(matchVocab))...))
		case "tag_groups", "scope_tag_groups":
			if r.Float64() < 0.9 {
				t[k] = genGroups(r, 0, 2)
			} else {
				t[k] = nil
			}
		case "min_refresh_interval_seconds":
			t[k] = pick(r, []any{0, 30, -5, "45", "abc", 2.7, nil, []any{1}})
		default:
			t[k] = pick(r, []any{1024, nil})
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

func toMap(t *testing.T, v any) *pyjson.OrderedMap {
	if v == nil {
		return nil
	}
	m, _ := toPy(t, v).(*pyjson.OrderedMap)
	return m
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

func raised(err error) any {
	var ve *mentalmodels.ValidationError
	var te *mentalmodels.TriggerTypeError
	var pe *pyval.Exception
	switch {
	case errors.As(err, &ve):
		return oracletest.Raised{Class: "ValidationError"}
	case errors.As(err, &te):
		return oracletest.Raised{Class: "AttributeError"}
	case errors.As(err, &pe):
		return oracletest.Raised{Class: pe.Class}
	}
	return oracletest.Raised{Class: fmt.Sprintf("go:%T", err)}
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

func parseISO(t *testing.T, s any) *time.Time {
	str, ok := s.(string)
	if !ok {
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, str)
	if err != nil {
		t.Fatal(err)
	}
	if _, off := at.Zone(); off == 0 {
		at = at.UTC()
	} else {
		at = at.In(time.FixedZone("", off))
	}
	return &at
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

func dtOut(at *time.Time) any {
	if at == nil {
		return nil
	}
	_, o := at.Zone()
	return map[string]any{"y": at.Year(), "mo": int(at.Month()), "d": at.Day(), "h": at.Hour(), "mi": at.Minute(),
		"s": at.Second(), "us": at.Nanosecond() / 1000, "utcoffset_s": float64(o), "tzname": tzName(*at),
		"iso": pyfmt.Isoformat(*at)}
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
		out, err := mentalmodels.MergeTrigger(toMap(t, trig), toMap(t, base))
		if err != nil {
			return oracletest.Raised{Class: "ValueError"}
		}
		return plain(t, out)
	}}
}

func tagFilteringCase(t *testing.T, r *rand.Rand) oracletest.Case {
	modelTags := pick(r, []any{nil, []any{}, sample(r, tagVocab, 2), sample(r, tagVocab, 1)})
	trig := genTrigger(r)
	if trig == nil {
		trig = map[string]any{}
	}
	args := map[string]any{"model_tags": modelTags, "trigger": trig}
	return oracletest.Case{Fn: "mm.resolve_refresh_tag_filtering", Args: args, Want: func() any {
		tf, err := mentalmodels.ResolveRefreshTagFiltering(strList(modelTags), toMap(t, trig))
		if err != nil {
			return raised(err)
		}
		var groups any
		if tf.TagGroups != nil {
			gs := make([]any, len(tf.TagGroups))
			for i, g := range tf.TagGroups {
				gs[i] = plain(t, mentalmodels.GroupDump(g))
			}
			groups = gs
		}
		var tagsOut any
		if tf.Tags != nil {
			tagsOut = tf.Tags
		}
		return map[string]any{"tags": tagsOut, "tags_match": tf.TagsMatch, "tag_groups": groups}
	}}
}

func watermarkCase(t *testing.T, r *rand.Rand) oracletest.Case {
	newest, current, floor := pick(r, instants), pick(r, instants), pick(r, instants)
	return oracletest.Case{Fn: "mm.scope_watermark", Args: map[string]any{"newest": newest, "current": current, "floor": floor},
		Want: func() any {
			n, w := Watermark(parseISO(t, newest), parseISO(t, current), parseISO(t, floor))
			return map[string]any{"newest_in_scope": dtOut(n), "watermark": dtOut(w)}
		}}
}

func genItem(r *rand.Rand) map[string]any {
	m := map[string]any{"text": text(r, 3)}
	switch r.IntN(6) {
	case 0:
	case 1:
		m["id"] = nil
	case 2:
		m["id"] = r.IntN(3)
	case 3:
		m["id"] = ""
	default:
		m["id"] = pick(r, uuids)
	}
	return m
}

func genOutput(r *rand.Rand, tool string) map[string]any {
	items := func(n int, f func() any) []any {
		out := []any{}
		for range n {
			out = append(out, f())
		}
		return out
	}
	out := map[string]any{}
	switch r.IntN(10) {
	case 0:
		return out
	case 1:
		for _, k := range []string{"memories", "observations", "mental_models", "chunks", "results"} {
			if (tool == "recall" && k == "memories") || (tool == "expand" && k == "results") {
				continue
			}
			if r.IntN(3) == 0 {
				out[k] = pick(r, []any{"x", 3, nil, map[string]any{}, []any{1, 2}})
			}
		}
		return out
	}
	switch tool {
	case "recall":
		out["memories"] = items(r.IntN(5), func() any {
			m := genItem(r)
			if r.IntN(10) > 0 {
				m["fact_type"] = pick(r, factTypes[:3])
			}
			if r.IntN(12) == 0 {
				m["context"] = 5
			}
			return m
		})
	case "expand":
		out["results"] = items(r.IntN(4), func() any {
			if r.IntN(5) == 0 {
				return map[string]any{"error": "not found"}
			}
			return map[string]any{"memory": map[string]any{"id": pick(r, uuids), "type": pick(r, factTypes[:3]), "text": text(r, 2)}}
		})
	case "search_observations":
		out["observations"] = items(r.IntN(5), func() any { return genItem(r) })
		if r.IntN(15) == 0 {
			out["observations"] = pick(r, []any{nil, []any{}, "ab", map[string]any{"k": 1}})
		}
	case "search_mental_models":
		out["mental_models"] = items(r.IntN(4), func() any { return genItem(r) })
	default:
		out["model"] = map[string]any{"id": pick(r, uuids)}
	}
	return out
}

func genTrace(r *rand.Rand) []any {
	out := []any{}
	for range r.IntN(5) {
		tool := pick(r, []string{"recall", "expand", "search_observations", "search_mental_models", "get_mental_model", "done"})
		e := map[string]any{"tool": tool, "input": map[string]any{"query": text(r, 2)}, "output": genOutput(r, tool),
			"duration_ms": r.IntN(5000), "iteration": r.IntN(6), "started_at_ms": r.Int64N(1 << 41)}
		if r.IntN(2) == 0 {
			e["reason"] = text(r, 3)
		} else {
			e["reason"] = nil
		}
		out = append(out, e)
	}
	return out
}

func goTrace(t *testing.T, trace []any) []reflect.ToolCall {
	out := make([]reflect.ToolCall, len(trace))
	for i, e := range trace {
		m := e.(map[string]any)
		tc := reflect.ToolCall{Tool: m["tool"].(string), Input: toMap(t, m["input"]), Output: toMap(t, m["output"]),
			DurationMS: int64(m["duration_ms"].(int)), Iteration: m["iteration"].(int), StartedAtMS: m["started_at_ms"].(int64)}
		if s, ok := m["reason"].(string); ok {
			tc.Reason = &s
		}
		out[i] = tc
	}
	return out
}

func countRetrievedCase(t *testing.T, r *rand.Rand) oracletest.Case {
	trace := genTrace(r)
	return oracletest.Case{Fn: "mm.count_retrieved_facts", Args: map[string]any{"tool_trace": trace}, Want: func() any {
		counts, err := CountRetrievedFacts(goTrace(t, trace))
		if err != nil {
			return raised(err)
		}
		return plain(t, counts)
	}}
}

func summarizeCase(t *testing.T, r *rand.Rand) oracletest.Case {
	trace := genTrace(r)
	after := pick(r, instants)
	return oracletest.Case{Fn: "mm.summarize_refresh_tool_calls", Args: map[string]any{"tool_trace": trace, "created_after": after},
		Want: func() any {
			out := []any{}
			for _, c := range SummarizeToolCalls(goTrace(t, trace), parseISO(t, after)) {
				out = append(out, plain(t, c.ModelDump()))
			}
			return out
		}}
}

func operationDetailsCase(t *testing.T, r *rand.Rand) oracletest.Case {
	opType := pick(r, []string{"refresh_mental_model", "refresh_mental_model", "retain", "consolidation"})
	md := map[string]any{}
	if r.Float64() < 0.85 {
		md["outcome"] = pick(r, append(append([]any{}, sample(r, outcomes, 1)...), nil, 3))
	}
	if r.Float64() < 0.85 {
		md["failure_reason"] = pick(r, append(append([]any{}, sample(r, failures, 1)...), nil))
	}
	return oracletest.Case{Fn: "mm.operation_details", Args: map[string]any{"operation_type": opType, "result_metadata": md},
		Want: func() any {
			d := OperationDetails(opType, toMap(t, md))
			if d == nil {
				return nil
			}
			return plain(t, d)
		}}
}

func deltaFailureCase(t *testing.T, r *rand.Rand) oracletest.Case {
	fallback := pick(r, append(append([]any{}, sample(r, failures, 1)...), nil))
	return oracletest.Case{Fn: "mm.delta_failure_reason", Args: map[string]any{"fallback": fallback}, Want: func() any {
		var f *refreshtypes.ModeFallbackReason
		if s, ok := fallback.(string); ok {
			v := refreshtypes.ModeFallbackReason(s)
			f = &v
		}
		return string(DeltaFailureReason(f))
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
		{"MergeTrigger", mergeTriggerCase},
		{"TagFiltering", tagFilteringCase},
		{"Watermark", watermarkCase},
		{"CountRetrieved", countRetrievedCase},
		{"SummarizeToolCalls", summarizeCase},
		{"OperationDetails", operationDetailsCase},
		{"DeltaFailureReason", deltaFailureCase},
		{"MinRefreshInterval", minIntervalCase},
		{"RefreshDueAt", refreshDueAtCase},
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

func minIntervalCase(t *testing.T, r *rand.Rand) oracletest.Case {
	var trigger any = genTrigger(r)
	if tm, ok := trigger.(map[string]any); ok && tm != nil && r.Float64() < 0.7 {
		tm["min_refresh_interval_seconds"] = pick(r, []any{0, 30, -5, "45", " 1_000 ", "1.5", "abc", "", 2.7, -0.5, nil, true, []any{1}, map[string]any{}})
	}
	switch r.IntN(4) {
	case 0:
		b, _ := json.Marshal(trigger)
		trigger = string(b)
	case 1:
		trigger = pick(r, []any{"{bad", "null", ""})
	}
	bank := map[string]any{}
	if r.Float64() < 0.7 {
		bank[minRefreshIntervalBankKey] = pick(r, []any{0, 60, "30", "x", nil, -4, 1.9, false, "٣"})
	}
	return oracletest.Case{Fn: "mm.resolve_min_refresh_interval", Args: map[string]any{"trigger": trigger, "bank_config": bank},
		Want: func() any {
			n, err := ResolveMinRefreshInterval(toPy(t, trigger), toMap(t, bank))
			if err != nil {
				return raised(err)
			}
			return n
		}}
}

func refreshDueAtCase(t *testing.T, r *rand.Rand) oracletest.Case {
	last := time.Date(1970+r.IntN(8030), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60),
		pick(r, []int{0, r.IntN(1_000_000)})*1000, time.UTC)
	var interval int64
	switch r.IntN(4) {
	case 0:
		interval = int64(math.Pow(10, r.Float64()*16))
	case 1:
		interval = pick(r, []int64{1, 86399999999999, 86400000000000, 185542587187199, 185542587187200,
			math.MaxInt64 / int64(time.Second), math.MaxInt64/int64(time.Second) + 1, math.MaxInt64})
	case 2:
		end := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		interval = end.Unix() - last.Unix() + int64(r.IntN(3)-1)
	default:
		interval = r.Int64N(1 << 40)
	}
	iso := pyfmt.Isoformat(last)
	return oracletest.Case{Fn: "mm.refresh_due_at", Args: map[string]any{"last": iso, "interval": interval}, Want: func() any {
		due, err := refreshDueAt(last, interval)
		if err != nil {
			return map[string]any{pyerrors.Class(err): pyerrors.Str(err)}
		}
		return pyfmt.Isoformat(due)
	}}
}
