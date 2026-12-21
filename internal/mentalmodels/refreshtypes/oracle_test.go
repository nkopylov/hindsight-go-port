//go:build oracle

package refreshtypes

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

var pieces = []string{"a", "Привет", "Grüße", "日本", " ", "\n", "\r\n", "\u00a0", "\u2028", "\x1c", "\"", "\\", "é",
	"💡", "\x00", "world", "observation", "{x}", "<b>", "—"}

func text(r *rand.Rand, max int) string {
	var b strings.Builder
	for range r.IntN(max + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func strPtr(r *rand.Rand) *string {
	if r.IntN(3) == 0 {
		return nil
	}
	s := text(r, 4)
	return &s
}

func strs(r *rand.Rand, nullable bool) []string {
	if nullable && r.IntN(3) == 0 {
		return nil
	}
	out := []string{}
	for range r.IntN(4) {
		out = append(out, text(r, 3))
	}
	return out
}

var locs = []*time.Location{time.UTC, time.FixedZone("", 0), time.FixedZone("", 5*3600+45*60), time.FixedZone("", -3*3600),
	time.FixedZone("", -30*60), pyfmt.Naive}

func genTime(r *rand.Rand) time.Time {
	return time.Date(1+r.IntN(9998), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60),
		r.IntN(2)*r.IntN(1000000)*1000, locs[r.IntN(len(locs))])
}

func timePtr(r *rand.Rand) *time.Time {
	if r.IntN(3) == 0 {
		return nil
	}
	t := genTime(r)
	return &t
}

func pick[T ~string](r *rand.Rand, valid []T, bad bool) T {
	if bad && r.IntN(25) == 0 {
		return T([]string{"bogus", "", "FULL", "content_written "}[r.IntN(4)])
	}
	return valid[r.IntN(len(valid))]
}

func optPick[T ~string](r *rand.Rand, valid []T, bad bool) *T {
	if r.IntN(2) == 0 {
		return nil
	}
	v := pick(r, valid, bad)
	return &v
}

func jsonObj(r *rand.Rand, depth int) *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		k := []string{"op", "id", "reason", "content", "n", "nested", "list", "z", "a"}[r.IntN(9)]
		switch r.IntN(6) {
		case 0:
			o.Set(k, int64(r.IntN(100)-50))
		case 1:
			o.Set(k, r.IntN(2) == 0)
		case 2:
			o.Set(k, nil)
		case 3:
			if depth < 2 {
				o.Set(k, jsonObj(r, depth+1))
				continue
			}
			o.Set(k, "x")
		case 4:
			o.Set(k, []any{text(r, 2), int64(1)})
		default:
			o.Set(k, text(r, 3))
		}
	}
	return o
}

func counts(r *rand.Rand) *pyjson.OrderedMap {
	if r.IntN(4) == 0 {
		return nil
	}
	o := pyjson.NewOrderedMap()
	for _, k := range r.Perm(4)[:r.IntN(5)] {
		o.Set([]string{"world", "experience", "observation", "mental-models"}[k], int64(r.IntN(20)))
	}
	return o
}

func group(r *rand.Rand, depth int) tags.Group {
	if depth > 2 || r.IntN(2) == 0 {
		return tags.Group{Kind: tags.Leaf, Tags: strs(r, false), Match: tags.Matches[r.IntN(len(tags.Matches))],
			Resolve: []tags.Resolution{tags.ResolveExact, tags.ResolveFuzzy}[r.IntN(2)]}
	}
	switch r.IntN(3) {
	case 0, 1:
		g := tags.Group{Kind: []tags.GroupKind{tags.And, tags.Or}[r.IntN(2)]}
		for range 1 + r.IntN(2) {
			g.Filters = append(g.Filters, group(r, depth+1))
		}
		return g
	}
	f := group(r, depth+1)
	return tags.Group{Kind: tags.Not, Filter: &f}
}

func genScope(r *rand.Rand) Scope {
	s := Scope{Tags: strs(r, true), TagsMatch: tags.Matches[r.IntN(len(tags.Matches))], FactTypes: strs(r, true),
		ExcludeMentalModels: r.IntN(2) == 0, ExcludeMentalModelIDs: strs(r, true)}
	if r.IntN(2) == 0 {
		s.TagGroups = []tags.Group{}
		for range r.IntN(3) {
			s.TagGroups = append(s.TagGroups, group(r, 0))
		}
	}
	return s
}

func genWindow(r *rand.Rand) Window {
	return Window{CreatedAfter: timePtr(r), CreatedBefore: genTime(r), Watermark: timePtr(r)}
}

func genDelta(r *rand.Rand) *DeltaOperations {
	if r.IntN(2) == 0 {
		return nil
	}
	d := &DeltaOperations{}
	for range r.IntN(3) {
		d.Applied = append(d.Applied, jsonObj(r, 0))
	}
	for range r.IntN(3) {
		d.Skipped = append(d.Skipped, jsonObj(r, 0))
	}
	return d
}

func genRetraction(r *rand.Rand) *Retraction {
	if r.IntN(2) == 0 {
		return nil
	}
	return &Retraction{FactIDs: strs(r, true), FactTexts: strs(r, true), Applied: r.IntN(2) == 0, DeferredReason: strPtr(r)}
}

func genToolCall(r *rand.Rand) TraceToolCall {
	c := TraceToolCall{Tool: text(r, 2), Reason: strPtr(r), UpdatedAt: timePtr(r), DurationMs: int64(r.IntN(100000)),
		Iteration: int64(r.IntN(20)), StartedAtMs: r.Int64N(1 << 42)}
	if r.IntN(3) > 0 {
		c.Input = jsonObj(r, 0)
	}
	if r.IntN(2) == 0 {
		c.Output = jsonObj(r, 0)
	}
	if r.IntN(2) == 0 {
		n := int64(r.IntN(30))
		c.ResultCount = &n
	}
	return c
}

func genUsage(r *rand.Rand) llm.TokenUsage {
	return llm.TokenUsage{InputTokens: r.Int64N(1e6), OutputTokens: r.Int64N(1e5), TotalTokens: r.Int64N(1e6),
		CachedTokens: r.Int64N(1e3), ThoughtsTokens: r.Int64N(1e3)}
}

func genTrace(r *rand.Rand) Trace {
	t := Trace{RecordedAt: timePtr(r), EffectiveMode: pick(r, RefreshModes, true),
		ModeFallbackReason: optPick(r, ModeFallbackReasons, true), Outcome: pick(r, RefreshOperationOutcomes, true),
		DeltaOperations: genDelta(r), Retraction: genRetraction(r), DurationMs: int64(r.IntN(1e6)), Warnings: strs(r, true)}
	for range r.IntN(3) {
		t.ToolCalls = append(t.ToolCalls, genToolCall(r))
	}
	for range r.IntN(3) {
		t.LLMCalls = append(t.LLMCalls, LLMCallTrace{Scope: text(r, 2), DurationMs: int64(r.IntN(9999)), StartedAtMs: r.Int64N(1 << 42),
			InputTokens: r.Int64N(1 << 40), OutputTokens: r.Int64N(1 << 40)})
	}
	if r.IntN(2) == 0 {
		u := genUsage(r)
		t.Usage = &u
	}
	return t
}

func traceValid(t Trace) bool {
	return t.EffectiveMode.Valid() && t.Outcome.Valid() && (t.ModeFallbackReason == nil || t.ModeFallbackReason.Valid())
}

func genBasedOn(r *rand.Rand) *pyjson.OrderedMap {
	if r.IntN(3) == 0 {
		return nil
	}
	o := pyjson.NewOrderedMap()
	for range r.IntN(3) {
		var l []any
		for range r.IntN(3) {
			l = append(l, jsonObj(r, 0))
		}
		if l == nil {
			l = []any{}
		}
		o.Set([]string{"world", "observation", "mental-models"}[r.IntN(3)], l)
	}
	return o
}

type modelCase struct {
	cls   string
	dump  *pyjson.OrderedMap
	valid bool
	args  json.RawMessage
}

func genCase(r *rand.Rand) modelCase {
	switch r.IntN(10) {
	case 0:
		d := OperationDetails{Outcome: pick(r, RefreshOperationOutcomes, true), FailureReason: optPick(r, RefreshFailureReasons, true)}
		return modelCase{"RefreshMentalModelOperationDetails", d.ModelDump(),
			d.Outcome.ValidOperationOutcome() && (d.FailureReason == nil || d.FailureReason.Valid()), nil}
	case 1:
		return modelCase{"MentalModelRefreshScope", genScope(r).ModelDump(), true, nil}
	case 2:
		w := genWindow(r)
		return modelCase{"MentalModelRefreshWindow", w.ModelDump(), true, windowArgs(w)}
	case 3:
		return modelCase{"MentalModelFactCounts", FactCounts{counts(r), counts(r)}.ModelDump(), true, nil}
	case 4:
		d := genDelta(r)
		if d == nil {
			d = &DeltaOperations{}
		}
		return modelCase{"MentalModelDeltaOperations", d.ModelDump(), true, nil}
	case 5:
		rt := genRetraction(r)
		if rt == nil {
			rt = &Retraction{}
		}
		return modelCase{"MentalModelRetraction", rt.ModelDump(), true, nil}
	case 6:
		return modelCase{"MentalModelTraceToolCall", genToolCall(r).ModelDump(), true, nil}
	case 7, 8:
		t := genTrace(r)
		return modelCase{"MentalModelRefreshTrace", t.ModelDump(), traceValid(t) && t.Outcome.Valid(), nil}
	}
	res := DryRunResult{MentalModelID: text(r, 3), Name: text(r, 3), RequestedMode: pick(r, RefreshModes, true),
		EffectiveMode: pick(r, RefreshModes, true), ModeFallbackReason: optPick(r, ModeFallbackReasons, true),
		Outcome: pick(r, RefreshOutcomes, true), WouldPersist: r.IntN(2) == 0, Scope: genScope(r), Window: genWindow(r),
		Facts: FactCounts{counts(r), counts(r)}, BasedOn: genBasedOn(r), CurrentContent: text(r, 8),
		CandidateContent: text(r, 8), PreviewContent: text(r, 8), Diff: text(r, 8), DeltaOperations: genDelta(r),
		Retraction: genRetraction(r), Trace: genTrace(r), Usage: genUsage(r), DurationMs: int64(r.IntN(1e6)),
		Warnings: strs(r, true)}
	valid := res.RequestedMode.Valid() && res.EffectiveMode.Valid() && res.Outcome.Valid() &&
		(res.ModeFallbackReason == nil || res.ModeFallbackReason.Valid()) && traceValid(res.Trace) && res.Trace.Outcome.Valid()
	return modelCase{"MentalModelDryRunRefreshResult", res.ModelDump(), valid, nil}
}

func windowArgs(w Window) json.RawMessage {
	dt := func(t *time.Time) any {
		if t == nil {
			return nil
		}
		return map[string]any{"$datetime": oracletest.DateTime(*t)}
	}
	b, _ := json.Marshal(map[string]any{"created_after": dt(w.CreatedAfter), "created_before": dt(&w.CreatedBefore), "watermark": dt(w.Watermark)})
	return b
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func callAll(t *testing.T, fn string, args []json.RawMessage) []oracle.Result {
	t.Helper()
	p := oracletest.Pool(t, oracle.Options{Procs: 2})
	calls := make([]oracle.BatchCall, len(args))
	for i, a := range args {
		calls[i] = oracle.BatchCall{Fn: fn, Args: a}
	}
	res, err := p.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestOracle checks every model's dump byte for byte (in key order) against
// mm.refresh_model_dump, and that the enum values Go accepts are the ones pydantic accepts.
func TestOracle(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	cases := make([]modelCase, n)
	args := make([]json.RawMessage, n)
	for i := range cases {
		c := genCase(r)
		value := c.args
		if value == nil {
			value = json.RawMessage(dumps(t, c.dump))
		}
		cases[i] = c
		args[i] = json.RawMessage(`{"cls":"` + c.cls + `","value":` + string(value) + `}`)
	}
	res := callAll(t, "mm.refresh_model_dump", args)
	bad := 0
	for i, c := range cases {
		got := ""
		switch {
		case res[i].Err != nil && res[i].Err.Class == "ValidationError" && !c.valid:
			continue
		case res[i].Err != nil:
			t.Errorf("case %d %s: python raised %v, go valid=%v\nargs %s", i, c.cls, res[i].Err, c.valid, args[i])
			bad++
		case !c.valid:
			t.Errorf("case %d %s: go rejects, python accepted\nargs %s", i, c.cls, args[i])
			bad++
		default:
			py, err := pyjson.Loads(res[i].Raw)
			if err != nil {
				t.Fatal(err)
			}
			want := dumps(t, py)
			if got = dumps(t, c.dump); got != want {
				t.Errorf("case %d %s:\n Go     %s\n Python %s", i, c.cls, got, want)
				bad++
			}
		}
		if bad >= 10 {
			t.Fatal("stopping after 10 mismatches")
		}
	}
	t.Logf("%d cases, %d mismatches", n, bad)
}

// TestOracleOutcomeMetadata checks RefreshMentalModelOutcomeMetadata, the refresh writer's
// result_metadata, against operation_metadata.
func TestOracleOutcomeMetadata(t *testing.T) {
	r := oracletest.Rand(t)
	n := oracletest.N()
	gos := make([]*pyjson.OrderedMap, n)
	args := make([]json.RawMessage, n)
	for i := range n {
		m := operations.RefreshMentalModelOutcomeMetadata{ContentLen: r.Int64N(1 << 20), PopulatedContent: r.IntN(2) == 0}
		kw := map[string]any{"content_len": m.ContentLen, "populated_content": m.PopulatedContent}
		if r.IntN(2) == 0 {
			m.BasedOnCounts = counts(r)
			if m.BasedOnCounts != nil {
				kw["based_on_counts"] = json.RawMessage(dumps(t, m.BasedOnCounts))
			}
		}
		if r.IntN(2) == 0 {
			m.DeltaOpsApplied, m.DeltaOpsSkipped = int64(r.IntN(9)), int64(r.IntN(9))
			kw["delta_ops_applied"], kw["delta_ops_skipped"] = m.DeltaOpsApplied, m.DeltaOpsSkipped
		}
		if o := optPick(r, RefreshOperationOutcomes, false); o != nil {
			s := string(*o)
			m.Outcome = &s
			kw["outcome"] = s
		}
		if f := optPick(r, RefreshFailureReasons, false); f != nil {
			s := string(*f)
			m.FailureReason = &s
			kw["failure_reason"] = s
		}
		gos[i] = m.ToMap()
		b, _ := json.Marshal(map[string]any{"cls": "RefreshMentalModelOutcomeMetadata", "kwargs": kw})
		args[i] = b
	}
	res := callAll(t, "operations.metadata", args)
	bad := 0
	for i := range n {
		if res[i].Err != nil {
			t.Fatalf("case %d: %v", i, res[i].Err)
		}
		py, err := pyjson.Loads(res[i].Raw)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := dumps(t, gos[i]), dumps(t, py); got != want {
			t.Errorf("case %d:\n Go     %s\n Python %s", i, got, want)
			if bad++; bad >= 10 {
				t.FailNow()
			}
		}
	}
	t.Logf("%d cases, %d mismatches", n, bad)
}

func TestOperationOutcomesSuperset(t *testing.T) {
	for _, o := range RefreshOutcomes {
		if !slices.Contains(RefreshOperationOutcomes, o) {
			t.Errorf("%s missing from the operation outcomes", o)
		}
	}
}
