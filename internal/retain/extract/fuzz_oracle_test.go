//go:build oracle

package extract

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func fuzzCompare(t *testing.T, pool *oracle.Pool, call oracle.BatchCall, check func(testing.TB, oracle.Result) (string, string)) {
	res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{call})
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Err != nil && (res[0].Err.Class == "OracleArgError" || res[0].Err.Class == "OracleEncodeError") {
		return
	}
	if want, got := check(t, res[0]); want != got {
		a, _ := json.Marshal(call.Args)
		t.Errorf("args %.1500s\npython %.1500s\n    go %.1500s", a, want, got)
	}
}

// fuzzBySeed drives a generated target from the fuzzer's seed.
func fuzzBySeed(f *testing.F, name string) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	var tg target
	for _, x := range targets() {
		if x.name == name {
			tg = x
		}
	}
	for s := range uint64(8) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		call, check := tg.gen(rand.New(rand.NewPCG(seed, seed)))
		fuzzCompare(t, pool, call, check)
	})
}

func jsonListText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return false
	}
	_, ok := v.([]any)
	return ok && !hasSurrogate(text) && !strings.Contains(text, "NaN") && !strings.Contains(text, "Infinity")
}

func hasSurrogate(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '\\' && i+5 < len(s) && s[i+1] == 'u' && (s[i+2] == 'd' || s[i+2] == 'D') && s[i+3] >= '8' {
			return true
		}
	}
	return false
}

func FuzzDiffParseFacts(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	f.Add(`[{"what": "a", "when": "yesterday", "fact_kind": "event", "causal_relations": [{"target_index": 0, "relation_type": "caused_by"}]}]`, uint8(0), uint8(3))
	f.Add(`[{"what": 1}, {"text": "N/A"}, {"x": 1}, 2]`, uint8(1), uint8(1))
	f.Add(`[{"what": "x", "entities": "ab", "labels": {"topic": "empathy", "person": {"name": "Bob"}}}]`, uint8(2), uint8(2))
	f.Fuzz(func(t *testing.T, text string, mode, flags uint8) {
		if !jsonListText(text) {
			return
		}
		pc := parseCase{text: text, labels: labelConfigs[int(flags>>2)%len(labelConfigs)],
			opts: ParseOptions{Mode: []string{"concise", "verbatim", "verbose", "custom"}[mode%4], Causal: flags&1 == 1, AllowFreeForm: flags&2 == 2}}
		ed := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 10, Aware: true, OffsetUS: 7200e6}}
		var arg any
		if mode&4 == 4 {
			pc.opts.EventDate, arg = &ed, ed.Isoformat()
		}
		call := oracle.BatchCall{Fn: "extract.parse_facts", Args: map[string]any{"raw_facts_json": text, "mode": pc.opts.Mode,
			"causal": pc.opts.Causal, "event_date": arg, "entity_labels": json.RawMessage(pc.labels), "free_form": pc.opts.AllowFreeForm}}
		fuzzCompare(t, pool, call, func(t testing.TB, py oracle.Result) (string, string) { return pyAnswer(t, py), localParse(t, pc) })
	})
}

func fuzzJSONValue(f *testing.F, fn, arg string, local func(any) any) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	for _, s := range []string{`{"facts": []}`, `[{"a": 1}, 2]`, `["x", {"text": "y"}, 1.5, true, null, 123456789012345678901234567890]`, `"s"`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !utf8.ValidString(text) || hasSurrogate(text) || strings.Contains(text, "NaN") || strings.Contains(text, "Infinity") {
			return
		}
		if _, err := pyjson.LoadsString(text); err != nil {
			return
		}
		call := oracle.BatchCall{Fn: fn, Args: map[string]any{arg: json.RawMessage(text)}}
		fuzzCompare(t, pool, call, func(t testing.TB, py oracle.Result) (string, string) {
			got := local(loads(t, []byte(text)))
			if got == nil {
				return pyAnswer(t, py), "null"
			}
			return pyAnswer(t, py), dumps(t, got)
		})
	})
}

func FuzzDiffCoerceFactResponse(f *testing.F) {
	fuzzJSONValue(f, "retain.coerce_fact_response", "response", func(v any) any {
		if m := CoerceFactResponse(v); m != nil {
			return m
		}
		return nil
	})
}

func FuzzDiffCoerceEntityStrings(f *testing.F) {
	fuzzJSONValue(f, "retain.coerce_entity_strings", "value", CoerceEntityStrings)
}

func FuzzDiffInferTemporalDate(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	f.Add("we met last night", uint64(1))
	f.Add("ÉTONIGHT tonit", uint64(2))
	f.Fuzz(func(t *testing.T, text string, seed uint64) {
		if !utf8.ValidString(text) {
			return
		}
		ed := genDate(rand.New(rand.NewPCG(seed, seed)), true)
		call := oracle.BatchCall{Fn: "retain.infer_temporal_date", Args: map[string]any{"fact_text": text, "event_date": ed.arg}}
		fuzzCompare(t, pool, call, func(t testing.TB, py oracle.Result) (string, string) {
			s, err := InferTemporalDate(text, ed.z)
			switch {
			case err != nil:
				return pyAnswer(t, py), errText(err)
			case s == nil:
				return pyAnswer(t, py), "null"
			}
			return pyAnswer(t, py), dumps(t, *s)
		})
	})
}

func FuzzDiffIsoparse(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	for _, s := range []string{"2024-06-05T24:00", "2024W101T10", "2024-159 10:00,5+0530", "1_999-01-01", " 202-01-01", "2024-06-05T10:00:00.1234567z"} {
		f.Add(s, uint64(0))
	}
	f.Fuzz(func(t *testing.T, s string, seed uint64) {
		if !utf8.ValidString(s) {
			return
		}
		spec, tz := genTZ(rand.New(rand.NewPCG(seed, seed)))
		call := oracle.BatchCall{Fn: "retain.parse_datetime", Args: map[string]any{"date_str": s, "default_tz": spec}}
		fuzzCompare(t, pool, call, func(t testing.TB, py oracle.Result) (string, string) {
			if py.Err != nil {
				return pyAnswer(t, py), ""
			}
			return isoOf(t, py.Raw), zIso(ParseDatetime(s, tz))
		})
	})
}

func FuzzDiffFromISOFormat(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	for _, s := range []string{"2024-06-05T10:00:00Z", "0001-01-01", "2024-06-05 10:00+05:30", "2024-W10-3"} {
		f.Add(s, uint64(0))
	}
	f.Fuzz(func(t *testing.T, s string, seed uint64) {
		if !utf8.ValidString(s) {
			return
		}
		spec, tz := genTZ(rand.New(rand.NewPCG(seed, seed)))
		call := oracle.BatchCall{Fn: "retain.parse_datetime_flexible", Args: map[string]any{"value": s, "default_tz": spec}}
		fuzzCompare(t, pool, call, func(t testing.TB, py oracle.Result) (string, string) {
			z, err := ParseDatetimeFlexible(s, tz)
			if py.Err != nil || err != nil {
				got := "ok"
				if err != nil {
					got = errText(err)
				}
				return pyAnswer(t, py), got
			}
			return isoOf(t, py.Raw), z.Isoformat()
		})
	})
}

func FuzzDiffAddTemporalOffsets(f *testing.F)     { fuzzBySeed(f, "AddTemporalOffsets") }
func FuzzDiffConvertCausalRelations(f *testing.F) { fuzzBySeed(f, "ConvertCausalRelations") }
func FuzzDiffAssemble(f *testing.F)               { fuzzBySeed(f, "Assemble") }
func FuzzDiffExtractChunks(f *testing.F)          { fuzzBySeed(f, "ExtractChunks") }
