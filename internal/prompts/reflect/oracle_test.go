//go:build oracle

package reflect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var (
	words = []string{"alpha", "the", "Anna", "Siemens", "Привет", "мир", "日本語", "naïve", "Straße", "🧠", "{x}", "{{y}}",
		"{{{c}}}", "{", "}", "}{", "`code`", "a|b", "\t", " ", "\ufeff", "\u200b", "'q'", `"dq"`, `back\slash`, "<b>",
		"&amp;", "\x07", "\x7f", "\u2028", "\r\n", "\n", "\x1c", "\u0085", "\u00a0", "f1", "o2", "é", "✅/❌",
		"## Heading", "- item", "**bold**", "3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", "word word word word word word"}
	zones   = []string{"", "UTC", "Etc/UTC", "+05:30", "-03:30", "+00:00", "Europe/Berlin", "Asia/Kolkata", "America/St_Johns", "Asia/Shanghai"}
	budgets = []any{nil, "", "low", "LOW", "Mid", "mid", "high", "HIGH", "junk"}
	langs   = []any{nil, "", "German", "Рус{ский}", "{x}", " "}
	tools_  = []string{"recall", "search_observations", "search_mental_models", "read_mental_models", "expand", "done", "answer_ready"}
	propIDs = []string{"query", "reason", "tags", "answer", "memory_ids", "observation_ids", "mental_model_ids", "markdown", "answer_found"}
)

func pick[T any](r *rand.Rand, l []T) T { return l[r.IntN(len(l))] }

func text(r *rand.Rand, lo, hi int) string {
	n := lo + r.IntN(hi-lo+1)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = pick(r, words)
	}
	sep := " "
	if r.IntN(4) == 0 {
		sep = ""
	}
	return strings.Join(parts, sep)
}

func optText(r *rand.Rand, lo, hi int) any {
	switch r.IntN(5) {
	case 0:
		return nil
	case 1:
		return ""
	}
	return text(r, lo, hi)
}

func optInt(r *rand.Rand) any {
	if r.IntN(2) == 0 {
		return nil
	}
	return int64(pick(r, []int{0, 1, 40, 500, 700, 4000}))
}

func om_(kv ...any) *pyjson.OrderedMap { return om(kv...) }

func genProfile(r *rand.Rand) *pyjson.OrderedMap {
	p := pyjson.NewOrderedMap()
	if r.IntN(4) > 0 {
		p.Set("name", text(r, 0, 3))
	}
	if r.IntN(4) > 0 {
		p.Set("mission", text(r, 0, 6))
	}
	switch r.IntN(5) {
	case 0:
	case 1:
		p.Set("disposition", nil)
	default:
		d := pyjson.NewOrderedMap()
		for _, k := range []string{"skepticism", "literalism", "empathy", "other"} {
			if r.IntN(3) > 0 {
				v := 3
				if r.IntN(2) == 0 {
					v = 1 + r.IntN(5)
				}
				if r.IntN(40) == 0 {
					v = pick(r, []int{0, 6, -1})
				}
				d.Set(k, int64(v))
			}
		}
		p.Set("disposition", d)
	}
	return p
}

func profileOf(m *pyjson.OrderedMap) BankProfile { return profile(m) }

func genDirectives(r *rand.Rand) any {
	switch r.IntN(4) {
	case 0:
		return nil
	case 1:
		return []any{}
	}
	out := make([]any, 1+r.IntN(3))
	for i := range out {
		out[i] = om_("name", pick(r, []string{"", "Tone", "Язык", "{x}"}), "content", pick(r, []string{"", text(r, 1, 6)}))
	}
	return out
}

func genNow(r *rand.Rand) string {
	t := time.Date(2020+r.IntN(10), time.Month(1+r.IntN(12)), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60), r.IntN(1000)*1000, time.UTC)
	return t.Format("2006-01-02T15:04:05.000000+00:00")
}

func zone(t testing.TB, v any) *time.Location {
	if s, _ := v.(string); s == "+00:00" {
		return time.UTC
	}
	return pyTZ(t, v)
}

func jvalue(r *rand.Rand, depth int) any {
	k := r.IntN(8)
	if depth >= 2 {
		k = r.IntN(5)
	}
	switch k {
	case 0:
		return nil
	case 1:
		return r.IntN(2) == 0
	case 2:
		return pick(r, []any{int64(0), int64(-3), int64(1) << 40, 1.5, math.Copysign(0, -1), 1e20, 1e-7, 0.1})
	case 3, 4:
		return text(r, 0, 6)
	case 5:
		l := make([]any, r.IntN(4))
		for i := range l {
			l[i] = jvalue(r, depth+1)
		}
		return l
	}
	m := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		m.Set(pick(r, []string{"a", "id", "text", "k", "ü", "mentioned_at"}), jvalue(r, depth+1))
	}
	return m
}

func genItem(r *rand.Rand) *pyjson.OrderedMap {
	it := om_("id", pick(r, []any{"f1", "o2", "3f2c1a9e-8b7d-4c6e-9a1b-2d3e4f5a6b7c", int64(42)}), "text", text(r, 0, 40))
	if r.IntN(2) == 0 {
		it.Set("mentioned_at", "2026-11-01 10:00")
	}
	return it
}

func genOutput(r *rand.Rand) any {
	switch r.IntN(8) {
	case 0:
		return text(r, 0, 300)
	case 1:
		return jvalue(r, 0)
	case 2:
		return om_("document", text(r, 100, 600))
	}
	key := pick(r, []string{"memories", "observations", "results", "memories"})
	items := make([]any, r.IntN(40))
	for i := range items {
		items[i] = genItem(r)
	}
	out := om_("query", text(r, 0, 3), key, items)
	if r.IntN(3) == 0 {
		ch := pyjson.NewOrderedMap()
		for i := range r.IntN(8) {
			ch.Set(fmt.Sprintf("k%d", i), text(r, 20, 120))
		}
		out.Set("chunks", ch)
	}
	if r.IntN(5) == 0 {
		out.Set("big_list", []any{text(r, 200, 400), text(r, 200, 400)})
	}
	if r.IntN(6) == 0 {
		out.Set("blob", text(r, 300, 900))
	}
	return out
}

func genHistory(r *rand.Rand, n int) ([]any, []HistoryEntry) {
	var raw []any
	var hist []HistoryEntry
	for range r.IntN(n + 1) {
		e := HistoryEntry{Tool: pick(r, tools_), Output: genOutput(r)}
		hist = append(hist, e)
		raw = append(raw, entryValue(e))
	}
	if raw == nil {
		raw = []any{}
	}
	return raw, hist
}

type tcase struct {
	fn   string
	args *pyjson.OrderedMap
	run  func() (any, error)
}

type rawArgs struct{ m *pyjson.OrderedMap }

func (a rawArgs) MarshalJSON() ([]byte, error) { return []byte(dumps(a.m)), nil }

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

func messagesValue(msgs []llm.Message) any {
	out := make([]any, len(msgs))
	for i, m := range msgs {
		out[i] = om_("role", m.Role, "content", m.Content)
	}
	return out
}

func toolsValue(ts []toolschema.Tool) any {
	out := make([]any, len(ts))
	for i, t := range ts {
		out[i] = t
	}
	return out
}

func chunksValue(chunks [][]HistoryEntry) any {
	out := []any{}
	for _, c := range chunks {
		l := []any{}
		for _, e := range c {
			l = append(l, entryValue(e))
		}
		out = append(out, l)
	}
	return out
}

func genSlots(t testing.TB, r *rand.Rand, enc *tokenizer.Encoding) tcase {
	switch r.IntN(10) {
	case 0, 1, 2:
		prof := genProfile(r)
		dirs := genDirectives(r)
		a := om_("bank_profile", prof, "context", optText(r, 0, 6), "directives", dirs,
			"has_mental_models", r.IntN(2) == 0, "include_observations", r.IntN(2) == 0, "budget", pick(r, budgets),
			"answer_as_document", r.IntN(2) == 0, "llm_output_language", pick(r, langs), "answer_ready", r.IntN(2) == 0,
			"include_recall", r.IntN(2) == 0, "include_expand", r.IntN(2) == 0)
		return tcase{"reflectp.system_for_tools", a, func() (any, error) {
			return SystemPromptForTools(ToolsPrompt{
				Profile: profileOf(prof), Context: str(get(a, "context")), Directives: directives(dirs),
				HasMentalModels: get(a, "has_mental_models").(bool), IncludeObservations: get(a, "include_observations").(bool),
				Budget: str(get(a, "budget")), AnswerAsDocument: get(a, "answer_as_document").(bool),
				OutputLanguage: str(get(a, "llm_output_language")), AnswerReady: get(a, "answer_ready").(bool),
				IncludeRecall: get(a, "include_recall").(bool), IncludeExpand: get(a, "include_expand").(bool),
			})
		}}
	case 3:
		tz := pick(r, zones)
		now := genNow(r)
		a := om_("query", text(r, 0, 6), "llm_output_language", pick(r, langs), "mission", optText(r, 0, 6),
			"tz", nilIfEmpty(tz), "now", now)
		return tcase{"reflectp.agent_user", a, func() (any, error) {
			return AgentUserPrompt(str(get(a, "query")), str(get(a, "llm_output_language")), str(get(a, "mission")),
				fixedClock(t, now).Now(), zone(t, tz)), nil
		}}
	case 4:
		tz := pick(r, zones)
		now := genNow(r)
		dirs := genDirectives(r)
		a := om_("mission", optText(r, 0, 6), "llm_output_language", pick(r, langs), "directives", dirs, "tz", nilIfEmpty(tz), "now", now)
		return tcase{"reflectp.final_system", a, func() (any, error) {
			return FinalSystemPrompt(str(get(a, "mission")), str(get(a, "llm_output_language")), directives(dirs), zone(t, tz),
				fixedClock(t, now))
		}}
	case 5:
		raw, hist := genHistory(r, 4)
		prof := genProfile(r)
		a := om_("query", text(r, 0, 6), "context_history", raw, "bank_profile", prof, "additional_context", optText(r, 0, 4),
			"max_context_tokens", int64(pick(r, []int{0, 10, 60, 150, 1000, 4000, 100000})), "max_tokens", optInt(r),
			"llm_output_language", pick(r, langs), "as_document", r.IntN(2) == 0)
		return tcase{"reflectp.final_prompt", a, func() (any, error) {
			return FinalPrompt(enc, str(get(a, "query")), hist, profileOf(prof), str(get(a, "additional_context")),
				int(get(a, "max_context_tokens").(int64)), intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")),
				get(a, "as_document").(bool)), nil
		}}
	case 6:
		a := om_("query", text(r, 0, 6), "max_tokens", optInt(r), "llm_output_language", pick(r, langs), "as_document", r.IntN(2) == 0)
		return tcase{"reflectp.done_request", a, func() (any, error) {
			return DoneRequestPrompt(str(get(a, "query")), intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")),
				get(a, "as_document").(bool)), nil
		}}
	case 7:
		raw, hist := genHistory(r, 3)
		a := om_("query", text(r, 0, 6), "chunk", raw)
		return tcase{"reflectp.claims_prompt", a, func() (any, error) { return ChunkClaimsPrompt(str(get(a, "query")), hist), nil }}
	case 8:
		var sections []string
		raw := []any{}
		for range r.IntN(4) {
			s := text(r, 0, 10)
			sections = append(sections, s)
			raw = append(raw, s)
		}
		prof := genProfile(r)
		a := om_("query", text(r, 0, 6), "claim_sections", raw, "bank_profile", prof, "additional_context", optText(r, 0, 4),
			"max_tokens", optInt(r), "llm_output_language", pick(r, langs), "as_document", r.IntN(2) == 0)
		return tcase{"reflectp.reduce_prompt", a, func() (any, error) {
			return ReducePrompt(str(get(a, "query")), sections, profileOf(prof), str(get(a, "additional_context")),
				intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")), get(a, "as_document").(bool)), nil
		}}
	}
	if r.IntN(2) == 0 {
		prof := genProfile(r)
		return tcase{"reflectp.disposition_line", om_("bank_profile", prof), func() (any, error) {
			return BankDispositionLine(profileOf(prof))
		}}
	}
	a := om_("name", text(r, 0, 4), "delta", r.IntN(2) == 0)
	return tcase{"reflectp.mm_refresh_context", a, func() (any, error) {
		return MentalModelRefreshContext(str(get(a, "name")), get(a, "delta").(bool)), nil
	}}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func genTools(r *rand.Rand) tcase {
	var rules []string
	raw := []any{}
	if r.IntN(2) == 0 {
		for range r.IntN(4) {
			s := text(r, 1, 6)
			rules = append(rules, s)
			raw = append(raw, s)
		}
	}
	f := ToolFlags{DirectiveRules: rules, IncludeMentalModels: r.IntN(2) == 0, IncludeObservations: r.IntN(2) == 0,
		IncludeRecall: r.IntN(2) == 0, IncludeExpand: r.IntN(2) == 0, AnswerAsDocument: r.IntN(2) == 0, AnswerReady: r.IntN(2) == 0}
	lang := pick(r, langs)
	f.OutputLanguage = str(lang)
	var dr any = raw
	if len(raw) == 0 && r.IntN(2) == 0 {
		dr = nil
	}
	a := om_("directive_rules", dr, "include_mental_models", f.IncludeMentalModels, "include_observations", f.IncludeObservations,
		"include_recall", f.IncludeRecall, "include_expand", f.IncludeExpand, "answer_as_document", f.AnswerAsDocument,
		"llm_output_language", lang, "answer_ready", f.AnswerReady)
	return tcase{"reflectp.get_reflect_tools", a, func() (any, error) { return toolsValue(GetReflectTools(f)), nil }}
}

func schemaNode(r *rand.Rand, depth int) any {
	if r.IntN(15) == 0 {
		return pick(r, []any{"bad", int64(3), nil, []any{"x"}})
	}
	n := pyjson.NewOrderedMap()
	types := []any{"string", "integer", "number", "boolean", "array", "object", []any{"string", "null"}, int64(5)}
	if r.IntN(6) > 0 {
		n.Set("type", pick(r, types))
	}
	if typ, _ := get(n, "type").(string); typ == "object" && depth < 2 && r.IntN(2) == 0 {
		props := pyjson.NewOrderedMap()
		for i := range 1 + r.IntN(2) {
			props.Set(fmt.Sprintf("n%d", i), schemaNode(r, depth+1))
		}
		n.Set("properties", props)
	}
	if typ, _ := get(n, "type").(string); typ == "array" && r.IntN(2) == 0 {
		n.Set("items", om_("type", "string"))
	}
	switch r.IntN(4) {
	case 0:
	case 1:
		n.Set("description", pick(r, []any{int64(7), nil, []any{"a"}}))
	default:
		n.Set("description", text(r, 0, 5))
	}
	return n
}

func genStructured(r *rand.Rand) tcase {
	schema := pyjson.NewOrderedMap()
	if r.IntN(3) > 0 {
		schema.Set("type", "object")
	}
	props := pyjson.NewOrderedMap()
	names := []string{"zeta", "alpha", "n", "plain", "f1", "a", "e"}
	for _, i := range r.Perm(len(names))[:r.IntN(5)] {
		props.Set(names[i], schemaNode(r, 0))
	}
	if r.IntN(10) > 0 {
		schema.Set("properties", props)
	}
	switch r.IntN(5) {
	case 0:
	case 1:
		schema.Set("required", pick(r, []any{"zeta", "alpha", []any{}}))
	default:
		var req []any
		for _, k := range props.Keys() {
			if r.IntN(2) == 0 {
				req = append(req, k)
			}
		}
		if req == nil {
			req = []any{}
		}
		schema.Set("required", req)
	}
	answer := text(r, 0, 12)
	a := om_("answer", answer, "response_schema", schema)
	return tcase{"reflectp.structured_output", a, func() (any, error) {
		msgs, err := StructuredOutputMessages(answer, schema)
		if err != nil {
			return om_("error", err.Error()), nil
		}
		return om_("messages", messagesValue(msgs)), nil
	}}
}

func genTool(r *rand.Rand, name string) toolschema.Tool {
	props := pyjson.NewOrderedMap()
	for _, i := range r.Perm(len(propIDs))[:r.IntN(6)] {
		p := propIDs[i]
		switch r.IntN(4) {
		case 0:
			props.Set(p, om_("type", "array", "items", om_("type", "string"), "description", text(r, 0, 3)))
		case 1:
			props.Set(p, om_("anyOf", []any{om_("type", "array"), om_("type", "null")}))
		case 2:
			props.Set(p, om_("type", "array", "maxItems", int64(9), "description", "d"))
		default:
			props.Set(p, om_("type", "string", "description", text(r, 0, 4)))
		}
	}
	fn := om_("name", name, "description", text(r, 0, 4))
	if r.IntN(10) > 0 {
		var req []any
		for _, k := range props.Keys() {
			if r.IntN(2) == 0 {
				req = append(req, k)
			}
		}
		params := om_("type", "object", "properties", props)
		if r.IntN(8) > 0 {
			if req == nil {
				req = []any{}
			}
			params.Set("required", req)
		}
		fn.Set("parameters", params)
	}
	if r.IntN(10) > 0 {
		return om_("type", "function", "function", fn)
	}
	return fn
}

func genCited(r *rand.Rand) tcase {
	var ts []toolschema.Tool
	if r.IntN(3) == 0 {
		ts = GetReflectTools(ToolFlags{IncludeMentalModels: r.IntN(2) == 0, IncludeObservations: true, IncludeRecall: true,
			AnswerAsDocument: r.IntN(2) == 0, AnswerReady: r.IntN(2) == 0, DirectiveRules: []string{"r"}[:r.IntN(2)]})
	} else {
		for _, i := range r.Perm(len(tools_))[:1+r.IntN(4)] {
			ts = append(ts, genTool(r, tools_[i]))
		}
		if r.IntN(2) == 0 {
			ts = append(ts, genTool(r, "done"))
		}
	}
	counts := pyjson.NewOrderedMap()
	for _, p := range []string{"c", "f", "o", "p"} {
		if r.IntN(2) == 0 {
			counts.Set(p, int64(r.IntN(4)))
		}
	}
	a := om_("tools", toolsValue(ts), "counts", counts)
	argsJSON := dumps(a)
	return tcase{"reflect.with_cited_handles", must(pyjson.Loads([]byte(argsJSON))).(*pyjson.OrderedMap), func() (any, error) {
		out, err := WithCitedHandles(ts, func(prefix string) []string {
			n, _ := get(counts, prefix).(int64)
			var h []string
			for i := range n {
				h = append(h, fmt.Sprintf("%s%d", prefix, i+1))
			}
			return h
		})
		if err != nil {
			return nil, err
		}
		return toolsValue(out), nil
	}}
}

func genMessages(r *rand.Rand) []any {
	var out []any
	if r.IntN(10) < 7 {
		out = append(out, om_("role", "system", "content", text(r, 0, 12)))
	}
	for range r.IntN(6) {
		switch r.IntN(7) {
		case 0:
			out = append(out, om_("role", "user", "content", text(r, 0, 12)))
		case 1:
			out = append(out, om_("role", "user", "content", []any{om_("type", "text", "text", text(r, 0, 4)),
				om_("type", "image_url", "image_url", om_("url", "x")), "s", om_("text", int64(3))}))
		case 2:
			calls := make([]any, 1+r.IntN(2))
			for i := range calls {
				args := pick(r, []any{dumps(om_("query", text(r, 0, 3))), "{bad", "", om_("query", "q"), nil, int64(4), []any{"x"}})
				fn := om_("name", pick(r, tools_), "arguments", args)
				if r.IntN(6) == 0 {
					fn = om_("name", "x")
				}
				calls[i] = om_("id", "call_0", "type", "function", "function", fn)
				if r.IntN(12) == 0 {
					calls[i] = pick(r, []any{"s", om_("id", "x"), om_("function", nil)})
				}
			}
			out = append(out, om_("role", "assistant", "content", pick(r, []any{nil, "", text(r, 0, 3)}), "tool_calls", calls))
		case 3:
			out = append(out, om_("role", "tool", "tool_call_id", "call_0", "content", pick(r, []any{nil, text(r, 0, 8)})))
		case 4:
			out = append(out, om_("role", "assistant", "content", pick(r, []any{int64(5), true, 0.0, om_("a", "b"), []any{}})))
		case 5:
			out = append(out, om_("role", "assistant", "tool_calls", pick(r, []any{nil, []any{}, "ab", om_("k", "v"), int64(0)})))
		default:
			out = append(out, om_("role", "user"))
		}
	}
	if out == nil {
		out = []any{}
	}
	return out
}

func genCount(r *rand.Rand, enc *tokenizer.Encoding) tcase {
	msgs := genMessages(r)
	return tcase{"reflect.count_messages_tokens", om_("messages", msgs), func() (any, error) {
		n, err := CountMessagesTokens(enc.Count, msgs)
		return int64(n), err
	}}
}

func genSplit(r *rand.Rand, enc *tokenizer.Encoding) tcase {
	raw, hist := genHistory(r, 4)
	max := int64(pick(r, []int{0, 100, 1000, 1280, 2000, 4000, 20000}))
	return tcase{"reflect.split_context_history", om_("context_history", raw, "max_context_tokens", max), func() (any, error) {
		chunks := SplitContextHistory(enc, hist, int(max))
		n := 0
		for _, c := range chunks {
			n += len(c)
			for _, e := range c {
				if m, ok := e.Output.(*pyjson.OrderedMap); ok {
					if _, cut := m.Get("truncated"); cut {
						splitStats.cut++
					}
				}
			}
		}
		if n > len(hist) {
			splitStats.split++
		}
		if len(chunks) > 1 {
			splitStats.multi++
		}
		return chunksValue(chunks), nil
	}}
}

var splitStats struct{ split, multi, cut int }

var pool *oracle.Pool

// runChunk bounds the cases held in memory at once (1e5 prompts do not fit a small host).
const runChunk = 5000

func run(t *testing.T, gen func(r *rand.Rand) tcase) {
	r, n := oracletest.Rand(t), oracletest.N()
	mismatches, raised := 0, 0
	perFn := map[string]int{}
	for base := 0; base < n; base += runChunk {
		cases := make([]tcase, min(runChunk, n-base))
		calls := make([]oracle.BatchCall, len(cases))
		for i := range cases {
			cases[i] = gen(r)
			calls[i] = oracle.BatchCall{Fn: cases[i].fn, Args: rawArgs{cases[i].args}}
		}
		res, err := pool.CallMany(context.Background(), calls, 200)
		if err != nil {
			t.Fatal(err)
		}
		for j, py := range res {
			i, c := base+j, cases[j]
			perFn[c.fn]++
			gv, gerr := c.run()
			var want, got string
			var oe *oracle.Error
			switch {
			case py.Err != nil && errors.As(py.Err, &oe):
				raised++
				want = "raise " + oe.Class + ": " + oe.Msg
			case py.Err != nil:
				t.Fatalf("case %d: %v", i, py.Err)
			default:
				want = dumps(must(pyjson.Loads(py.Raw)))
			}
			if gerr != nil {
				var e *Error
				if !errors.As(gerr, &e) {
					t.Fatalf("case %d: unclassed error %v", i, gerr)
				}
				got = "raise " + e.Class + ": " + e.Msg
			} else {
				got = dumps(gv)
			}
			if want != got {
				mismatches++
				if mismatches <= 5 {
					t.Errorf("case %d %s\nargs   %.1500s\n%s", i, c.fn, dumps(c.args), firstDiff([]byte(want), []byte(got)))
				}
			}
		}
	}
	b, _ := json.Marshal(perFn)
	t.Logf("%d cases (%s), %d raised in Python, %d mismatches", n, b, raised, mismatches)
}

func TestOracle(t *testing.T) {
	pool = oracletest.Pool(t, oracle.Options{Procs: 2})
	enc := encoding(t)
	t.Run("CitedHandles", func(t *testing.T) { run(t, genCited) })
	t.Run("SplitHistory", func(t *testing.T) {
		run(t, func(r *rand.Rand) tcase { return genSplit(r, enc) })
		t.Logf("entries split in %d cases, several chunks in %d, %d cut entries", splitStats.split, splitStats.multi, splitStats.cut)
	})
	t.Run("CountTokens", func(t *testing.T) { run(t, func(r *rand.Rand) tcase { return genCount(r, enc) }) })
	t.Run("Slots", func(t *testing.T) { run(t, func(r *rand.Rand) tcase { return genSlots(t, r, enc) }) })
	t.Run("Tools", func(t *testing.T) { run(t, genTools) })
	t.Run("StructuredOutput", func(t *testing.T) { run(t, genStructured) })
}
