//go:build oracle

package consolidation

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

var (
	textVocab = []string{"", " ", "\t\n", "Ana lives in Porto.", "x\x01y\x7f", "Маша — «врач»", "{x}", "{{y}}", "}{",
		"5", "1.5", "null", "true", "F1", "O1", "lasting", "momentary", "yes", "no", "unrelated", "repeats", "changes",
		"ends", "LASTING", " F2 ", "Jörg ✅", "line\nbreak", " ", "a\x00b"}
	keyExtra   = []string{"extra", "id", "observation_id", "facts", "deletes", "Facts", ""}
	falsyVocab = []any{nil, int64(0), false, 0.0, []any{}, pyjson.NewOrderedMap()}
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

// scalar is a value of any JSON type, truthy non-strings rare enough that most replies validate
// or fail on shape.
func scalar(r *rand.Rand) any {
	switch r.IntN(10) {
	case 0:
		return pick(r, falsyVocab)
	case 1:
		return []any{pick(r, textVocab)}
	case 2:
		return pick(r, []any{int64(7), -1.25, true, int64(1) << 62})
	}
	return pick(r, textVocab)
}

// strField is a value for a str field: mostly a string, otherwise any JSON type.
func strField(r *rand.Rand) any {
	if r.IntN(8) == 0 {
		return scalar(r)
	}
	return pick(r, textVocab)
}

// textField is a value for a sanitized text field: a non-string truthy value raises TypeError.
func textField(r *rand.Rand) any {
	switch r.IntN(25) {
	case 0:
		return pick(r, []any{int64(3), true, []any{"a"}})
	case 1, 2:
		return pick(r, falsyVocab)
	}
	return pick(r, textVocab)
}

func object(r *rand.Rand, fields map[string]func(*rand.Rand) any, order []string) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	keys := append([]string{}, order...)
	r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	for _, k := range keys {
		if r.IntN(3) > 0 {
			m.Set(k, fields[k](r))
		}
	}
	if r.IntN(6) == 0 {
		m.Set(pick(r, keyExtra), scalar(r))
	}
	return m
}

func list(r *rand.Rand, n int, item func(*rand.Rand) any) any {
	if r.IntN(10) == 0 {
		return scalar(r)
	}
	out := make([]any, r.IntN(n+1))
	for i := range out {
		if r.IntN(12) == 0 {
			out[i] = scalar(r)
		} else {
			out[i] = item(r)
		}
	}
	return out
}

func genChange(r *rand.Rand) any {
	return object(r, map[string]func(*rand.Rand) any{
		"observation_id": strField, "observation_about": strField, "effect": strField, "observation_text": strField,
		"text": textField,
	}, []string{"observation_id", "observation_about", "effect", "observation_text", "text", "observation_id"})
}

func genFact(r *rand.Rand) any {
	return object(r, map[string]func(*rand.Rand) any{
		"fact_id": strField, "about": strField, "kind": strField, "adds": strField,
		"existing":     func(r *rand.Rand) any { return list(r, 3, genChange) },
		"new":          func(r *rand.Rand) any { return list(r, 3, textField) },
		"same_as_fact": func(r *rand.Rand) any { return pick(r, []any{nil, strField(r)}) },
	}, []string{"fact_id", "about", "kind", "existing", "adds", "new", "same_as_fact"})
}

func genDelete(r *rand.Rand) any {
	return object(r, map[string]func(*rand.Rand) any{
		"observation_id": strField, "id": strField, "reason": strField,
		"merged_into": func(r *rand.Rand) any { return pick(r, []any{nil, strField(r)}) },
	}, []string{"observation_id", "id", "merged_into", "reason"})
}

func genReply(r *rand.Rand) any {
	if r.IntN(12) == 0 {
		return list(r, 2, func(r *rand.Rand) any { return genReplyObject(r) })
	}
	if r.IntN(15) == 0 {
		return scalar(r)
	}
	return genReplyObject(r)
}

func genReplyObject(r *rand.Rand) *pyjson.OrderedMap {
	return object(r, map[string]func(*rand.Rand) any{
		"facts":   func(r *rand.Rand) any { return list(r, 4, genFact) },
		"deletes": func(r *rand.Rand) any { return list(r, pick(r, []int{3, 3, 3, 14}), genDelete) },
	}, []string{"facts", "deletes"})
}

var baseMessages = []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "U"}}

func messagesValue(msgs []llm.Message) []map[string]string {
	out := make([]map[string]string, len(msgs))
	for i, m := range msgs {
		out[i] = map[string]string{"role": m.Role, "content": m.Content}
	}
	return out
}

type replyModel struct{}

func (replyModel) Validate(v any) (any, error) { return ValidateReply(v) }

func reaskWant(reply any, incomplete []string) any {
	v, err := llm.ValidateReply(replyModel{}, reply)
	var te *TypeError
	var ve *pyerrors.ValidationError
	switch {
	case err == nil && len(incomplete) > 0:
		corr, err := ReaskCorrection(WhyIncomplete, strings.Join(incomplete, "\n"))
		if err != nil {
			panic(err)
		}
		msgs, err := llm.ReaskMessages(baseMessages, reply, corr)
		if err != nil {
			panic(err)
		}
		return map[string]any{"outcome": "reask", "messages": messagesValue(msgs)}
	case err == nil:
		return map[string]any{"outcome": "accepted", "response": v}
	case errors.As(err, &te):
		return map[string]any{"outcome": "type_error", "message": te.Msg}
	case errors.As(err, &ve):
		msgs, err := ReaskMessages(baseMessages, reply, ve)
		if err != nil {
			panic(err)
		}
		return map[string]any{"outcome": "reask", "messages": messagesValue(msgs)}
	}
	panic(err)
}

func TestOracleReask(t *testing.T) {
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	cases := make([]oracletest.Case, n)
	outcomes := map[string]int{}
	for i := range cases {
		reply := genReply(r)
		text, err := pyjson.Dumps(reply, pyjson.Options{})
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := pyjson.LoadsString(text)
		if err != nil {
			t.Fatal(err)
		}
		var incomplete []string
		if r.IntN(4) == 0 {
			incomplete = []string{"- fact F1, observation O1: effect is 'changes' but text is empty; write the observation's full new text"}
		}
		want := reaskWant(decoded, incomplete)
		outcomes[want.(map[string]any)["outcome"].(string)]++
		args := map[string]any{"reply_json": text}
		if incomplete != nil {
			args["incomplete"] = incomplete
		}
		cases[i] = oracletest.Case{Fn: "consolidation.call_with_one_reask", Args: args,
			Want: func() any { return want }}
	}
	t.Logf("outcomes: %v", outcomes)
	oracletest.Run(t, pool, cases)
}

var (
	idPool   = []string{"1f0e0000-0000-4000-8000-000000000001", "1f0e0000-0000-4000-8000-000000000002", "m3", "m4", "o1", "o2", "o3", "s1", "s2", "F1", "O1"}
	timeVals = []string{"2026-10-21T09:48:00.010000+00:00", "2026-11-08T14:35:59+00:00", "2026-11-08T14:35:00",
		"2026-11-08T06:35:59Z", "0001-01-01T00:00:00", "9999-12-31T23:59:59+00:00", "2026-03-29T01:30:00+00:00",
		"2026-10-25T00:59:00+00:00", "2026-11-08T14:35:00-03:30", "2026-07-01T22:30:00+02:00", "1950-06-01T00:00:00+00:00",
		"2026-11-08T14:35:00.999999+05:45"}
	zones    = []any{nil, "UTC", "Asia/Shanghai", "Europe/Berlin", "America/New_York", "Etc/GMT-8", "Asia/Kathmandu", "Australia/Lord_Howe"}
	missions = []any{nil, "", "Track jobs.", "Use {x} and {{y}}.", "{{{c}}}", "lone { brace", "{0}", "Маша"}
	langs    = []any{nil, "", "German", "{{x}}", "{x}", "}"}
)

func genTimes(r *rand.Rand, asDT bool) (map[string]any, Times) {
	args := map[string]any{}
	var tm Times
	for k, key := range timeKeys {
		if r.IntN(2) == 0 {
			continue
		}
		s := pick(r, timeVals)
		var v any = s
		var arg any = s
		if asDT {
			d, err := pyiso.FromISOFormat(s)
			if err != nil {
				panic(err)
			}
			v, arg = d, map[string]any{"$dt": s}
		}
		args[key] = arg
		switch k {
		case 0:
			tm.OccurredStart = v
		case 1:
			tm.OccurredEnd = v
		case 2:
			tm.MentionedAt = v
		}
	}
	return args, tm
}

func genBatch(r *rand.Rand) (map[string]any, BatchInput) {
	in := BatchInput{SourceFacts: map[string]SourceFact{}}
	args := map[string]any{}
	var mems, obs []any
	for range 1 + r.IntN(5) {
		ta, tm := genTimes(r, true)
		m := Memory{ID: pick(r, idPool), Text: pick(r, textVocab), Times: tm}
		ta["id"], ta["text"] = m.ID, m.Text
		mems = append(mems, ta)
		in.Memories = append(in.Memories, m)
	}
	seen := map[string]bool{}
	for range r.IntN(5) {
		id := pick(r, idPool)
		if seen[id] {
			continue
		}
		seen[id] = true
		ta, tm := genTimes(r, false)
		o := Observation{ID: id, Text: pick(r, textVocab), Times: tm}
		ta["id"], ta["text"] = o.ID, o.Text
		if r.IntN(4) > 0 {
			o.SourceFactIDs = []string{}
			for range r.IntN(4) {
				o.SourceFactIDs = append(o.SourceFactIDs, pick(r, []string{"s1", "s2", "s3", "s1"}))
			}
			ta["source_fact_ids"] = o.SourceFactIDs
		}
		obs = append(obs, ta)
		in.Observations = append(in.Observations, o)
	}
	sources := map[string]any{}
	for _, id := range []string{"s1", "s2"} {
		if r.IntN(3) > 0 {
			ta, tm := genTimes(r, false)
			sf := SourceFact{Text: pick(r, textVocab), Times: tm}
			ta["text"] = sf.Text
			sources[id] = ta
			in.SourceFacts[id] = sf
		}
	}
	cfg := map[string]any{"llm_output_language": pick(r, langs), "observations_mission": pick(r, missions),
		"default_timezone": pick(r, zones)}
	in.Config = BatchConfig{OutputLanguage: strOf(cfg["llm_output_language"]),
		ObservationsMission: strOf(cfg["observations_mission"]), DefaultTimezone: strOf(cfg["default_timezone"])}
	args["remaining_observation_slots"] = nil
	if r.IntN(2) == 0 {
		n := pick(r, []int{0, 1, 2, 5, 50})
		in.RemainingSlots = &n
		args["remaining_observation_slots"] = n
	}
	in.MaxObservations = pick(r, []int{-1, 0, 5, 10})
	args["closest"] = nil
	if r.IntN(2) == 0 {
		closest := map[string]any{}
		in.Closest = map[string][]string{}
		for _, m := range in.Memories {
			if r.IntN(2) == 0 {
				var ids []string
				for range r.IntN(4) {
					ids = append(ids, pick(r, idPool))
				}
				in.Closest[m.ID], closest[m.ID] = ids, ids
				if ids == nil {
					in.Closest[m.ID], closest[m.ID] = []string{}, []string{}
				}
			}
		}
		args["closest"] = closest
	}
	args["memories"], args["observations"], args["source_facts"] = mems, obs, sources
	if obs == nil {
		args["observations"] = []any{}
	}
	args["config"], args["max_observations_per_scope"] = cfg, in.MaxObservations
	return args, in
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func batchWant(in BatchInput) any {
	b, err := BuildBatch(in)
	if err != nil {
		var fe *pyfmt.Error
		var pe *pyval.Exception
		switch {
		case errors.As(err, &fe):
			return oracletest.Raised{Class: fe.Class}
		case errors.As(err, &pe):
			return oracletest.Raised{Class: pe.Class}
		}
		panic(fmt.Sprintf("%T %v", err, err))
	}
	return map[string]any{"messages": messagesValue(b.Messages())}
}

func TestOracleBatch(t *testing.T) {
	n := oracletest.Cases(t)
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	cases := make([]oracletest.Case, n)
	for i := range cases {
		args, in := genBatch(r)
		cases[i] = oracletest.Case{Fn: "consolidation.render_batch", Args: args, Want: func() any { return batchWant(in) }}
	}
	oracletest.Run(t, pool, cases)
}
