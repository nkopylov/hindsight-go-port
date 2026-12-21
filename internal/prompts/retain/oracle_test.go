//go:build oracle

package retain

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

var fuzzFor = flag.Duration("retainprompt.for", 0, "keep generating rounds of -oracle.n cases until this much time has passed")

var pieces = []string{
	"a", "Z", " ", "  ", "\t", "\n", "\r", "\r\n", "\n\n", "0", "42", "x y", "ü", "Привет", "東京", "🧠", "👩‍👩‍👧",
	"e\u0301", "\u00a0", "\u2028", "\u2029", "\u3000", "\x1c", "\x1f", "\u0085", "\x00", "\x07", "\x0b", "\x0c", "\x7f",
	"{", "}", "{{", "}}", "{x}", "{{y}}", "{{{c}}}", "{0}", "{x!r}", "{x:>5}", "{}", "%s", "%(x)s", `\`, `"`, "'",
	"N/A", "'N/A'", `"N/A"`, "⟦hs-att:0123456789ab⟧", "⟦hs-att:deadbeefcafe⟧", "⟦hs-att:0123456789AB⟧", "⟦hs-att:01⟧",
	"══", "•", "—", "→", "Context:", "Content:", "IMPORTANT:", "$x",
}

func genText(r *rand.Rand, max int) string {
	var b strings.Builder
	for range r.IntN(max + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func maybeText(r *rand.Rand, max int) string {
	if r.IntN(3) == 0 {
		return ""
	}
	return genText(r, max)
}

func genValues(r *rand.Rand) []any {
	out := make([]any, r.IntN(4))
	for i := range out {
		v := pyjson.NewOrderedMap()
		v.Set("value", []string{"", "a", "b", genText(r, 3)}[r.IntN(4)])
		if r.IntN(2) == 0 {
			v.Set("description", maybeText(r, 4))
		}
		out[i] = v
	}
	return out
}

var names = []string{"topic", "people", "name", "city", "", "_a", "__", "model_config", "model_dump", "model_dump_json",
	"model_validate", "model_validate_json", "model_validate_strings", "model_fields", "model_dumpx", "copy", "a\x00", "\x00"}

func genName(r *rand.Rand) string {
	if r.IntN(3) == 0 {
		return genText(r, 3)
	}
	if r.IntN(3) == 0 {
		return names[r.IntN(len(names))]
	}
	return names[r.IntN(5)]
}

var labelTypes = []string{"value", "multi-values", "text", "multi-text", "map"}

func genFields(r *rand.Rand, depth int) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for range r.IntN(4) {
		f := pyjson.NewOrderedMap()
		if r.IntN(5) > 0 {
			t := labelTypes[r.IntN(len(labelTypes))]
			if depth > 2 && t == "map" {
				t = "text"
			}
			f.Set("type", t)
			if t == "map" {
				f.Set("fields", genFields(r, depth+1))
			}
		}
		if r.IntN(2) == 0 {
			f.Set("description", maybeText(r, 4))
		}
		if r.IntN(2) == 0 {
			f.Set("values", genValues(r))
		}
		m.Set(genName(r), f)
	}
	return m
}

func genGroup(r *rand.Rand) any {
	g := pyjson.NewOrderedMap()
	switch r.IntN(40) {
	case 0:
		return "not a group"
	case 1:
		g.Set("key", int64(3))
		return g
	case 2:
		g.Set("key", "k")
		g.Set("type", "bogus")
		return g
	case 3:
		return g
	}
	g.Set("key", genName(r))
	if r.IntN(3) > 0 {
		g.Set("description", maybeText(r, 5))
	}
	switch r.IntN(4) {
	case 0:
		if r.IntN(2) == 0 {
			g.Set("free_values", r.IntN(2) == 0)
		}
		if r.IntN(2) == 0 {
			g.Set("multi_value", []any{true, false, int64(1), "", "x"}[r.IntN(5)])
		}
	default:
		g.Set("type", labelTypes[r.IntN(len(labelTypes))])
	}
	if r.IntN(3) > 0 {
		g.Set("values", genValues(r))
	}
	if r.IntN(3) == 0 {
		g.Set("fields", genFields(r, 0))
	}
	if r.IntN(4) == 0 {
		g.Set("optional", []any{true, false, "yes", int64(0)}[r.IntN(4)])
	}
	if r.IntN(4) == 0 {
		g.Set("tag", r.IntN(2) == 0)
	}
	return g
}

func genLabels(r *rand.Rand) any {
	switch r.IntN(6) {
	case 0, 1:
		return nil
	case 2:
		groups := make([]any, r.IntN(4))
		for i := range groups {
			groups[i] = genGroup(r)
		}
		return groups
	default:
		m := pyjson.NewOrderedMap()
		if r.IntN(10) > 0 {
			groups := make([]any, r.IntN(4))
			for i := range groups {
				groups[i] = genGroup(r)
			}
			m.Set("attributes", groups)
		}
		return m
	}
}

func genConfig(r *rand.Rand) *pyjson.OrderedMap {
	c := pyjson.NewOrderedMap()
	c.Set("retain_extraction_mode", []string{"concise", "verbose", "verbatim", "custom", "custom", "chunks"}[r.IntN(6)])
	c.Set("retain_extract_causal_links", r.IntN(2) == 0)
	c.Set("llm_supports_string_pattern", r.IntN(4) == 0)
	c.Set("retain_optional_fact_dimensions", r.IntN(3) == 0)
	c.Set("entity_labels", genLabels(r))
	c.Set("entities_allow_free_form", r.IntN(3) > 0)
	c.Set("llm_output_language", nullable(r, []string{"German", "Русский", genText(r, 3)}[r.IntN(3)]))
	c.Set("retain_custom_instructions", nullable(r, genText(r, 12)))
	c.Set("retain_mission", nullable(r, genText(r, 12)))
	return c
}

func nullable(r *rand.Rand, s string) any {
	if r.IntN(2) == 0 {
		return nil
	}
	return s
}

func genEventDate(r *rand.Rand) any {
	if r.IntN(4) == 0 {
		return nil
	}
	year := 1000 + r.IntN(8999)
	if r.IntN(30) == 0 {
		year = []int{1, 9999}[r.IntN(2)]
	}
	s := fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d", year, 1+r.IntN(12), 1+r.IntN(28), r.IntN(24), r.IntN(60), r.IntN(60))
	if r.IntN(2) == 0 {
		s += fmt.Sprintf(".%06d", r.IntN(1000000))
	}
	switch r.IntN(4) {
	case 0:
	case 1:
		s += "+00:00"
	case 2:
		s += fmt.Sprintf("%c%02d:%02d", "+-"[r.IntN(2)], r.IntN(24), []int{0, 30, 45}[r.IntN(3)])
	default:
		s += fmt.Sprintf("%c%02d:%02d:%02d", "+-"[r.IntN(2)], r.IntN(24), r.IntN(60), 1+r.IntN(59))
	}
	return s
}

func genMetadata(r *rand.Rand) any {
	switch r.IntN(4) {
	case 0:
		return nil
	case 1:
		return pyjson.NewOrderedMap()
	}
	m := pyjson.NewOrderedMap()
	for range 1 + r.IntN(4) {
		m.Set([]string{"source", "chat", "k", genText(r, 3)}[r.IntN(4)], genText(r, 6))
	}
	return m
}

type fuzzCase struct {
	config    *pyjson.OrderedMap
	chunk     string
	index     int
	total     int
	eventDate any
	context   string
	metadata  any
	agent     any
	before    string
	after     string
}

func genCase(r *rand.Rand) fuzzCase {
	total := 1 + r.IntN(6)
	index := r.IntN(total)
	if r.IntN(5) == 0 {
		total = 0
	}
	return fuzzCase{
		config:    genConfig(r),
		chunk:     genText(r, 30),
		index:     index,
		total:     total,
		eventDate: genEventDate(r),
		context:   maybeText(r, 8),
		metadata:  genMetadata(r),
		agent:     nullable(r, genText(r, 4)),
		before:    maybeText(r, 8),
		after:     maybeText(r, 8),
	}
}

func rawJSON(t testing.TB, v any) json.RawMessage {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(s)
}

func (c fuzzCase) call(t testing.TB) oracle.BatchCall {
	ns := pyjson.NewOrderedMap()
	ns.Set("$ns", c.config)
	var ed any
	if c.eventDate != nil {
		m := pyjson.NewOrderedMap()
		m.Set("$datetime", c.eventDate)
		ed = m
	}
	kw := pyjson.NewOrderedMap()
	kw.Set("config", ns)
	kw.Set("chunk", c.chunk)
	kw.Set("chunk_index", int64(c.index))
	if c.total == 0 {
		kw.Set("total_chunks", nil)
	} else {
		kw.Set("total_chunks", int64(c.total))
	}
	kw.Set("event_date", ed)
	kw.Set("context", c.context)
	kw.Set("metadata", c.metadata)
	kw.Set("agent_name", c.agent)
	kw.Set("context_before", c.before)
	kw.Set("context_after", c.after)
	return oracle.BatchCall{Fn: "render.call", Args: map[string]any{
		"builder": "retain.build_chunk_prompt_parts",
		"kwargs":  rawJSON(t, kw),
	}}
}

func errClass(err error) string {
	var pe *pyval.Exception
	if errors.As(err, &pe) {
		return pe.Class
	}
	var fe *pyfmt.Error
	if errors.As(err, &fe) {
		return fe.Class
	}
	return "go:" + err.Error()
}

func outcome(system, user, schema string) string {
	b, _ := json.Marshal([]string{system, user, schema})
	return string(b)
}

func (c fuzzCase) local(t testing.TB) string {
	cfg := configFrom(t, c.config)
	ch := Chunk{Text: c.chunk, Index: c.index, Total: c.total, Context: c.context, ContextBefore: c.before,
		ContextAfter: c.after}
	if s, ok := c.agent.(string); ok {
		ch.AgentName = s
	}
	if s, ok := c.eventDate.(string); ok {
		d, err := pyiso.FromISOFormat(s)
		if err != nil {
			t.Fatal(err)
		}
		ch.EventDate = &d
	}
	if m, ok := c.metadata.(*pyjson.OrderedMap); ok {
		for k, v := range m.All() {
			ch.Metadata = append(ch.Metadata, MetadataItem{Key: k, Value: v.(string)})
		}
	}
	parts, err := BuildChunkPromptParts(cfg, ch, nil)
	if err != nil {
		return "error: " + errClass(err)
	}
	return outcome(parts.SystemPrompt, parts.UserMessage, parts.Schema.Name())
}

func pythonOutcome(t testing.TB, res oracle.Result) string {
	if res.Err != nil {
		if strings.HasPrefix(res.Err.Class, "Oracle") || res.Err.Class == "ProtocolError" {
			t.Fatalf("oracle: %v", res.Err)
		}
		return "error: " + res.Err.Class
	}
	var out struct {
		SystemPrompt   string `json:"system_prompt"`
		UserMessage    string `json:"user_message"`
		ResponseSchema struct {
			Type string `json:"$type"`
		} `json:"response_schema"`
	}
	if err := json.Unmarshal(res.Raw, &out); err != nil {
		t.Fatal(err)
	}
	name := out.ResponseSchema.Type[strings.LastIndexByte(out.ResponseSchema.Type, '.')+1:]
	return outcome(out.SystemPrompt, out.UserMessage, name)
}

type shapeCase struct {
	unreadable, total int
	foreign           []string
	expected          []string
}

func genShapeCase(r *rand.Rand) shapeCase {
	keys := []string{"what", "fact", "text", "when", "Text", "ü", "Ä", "z", "a b", "", "{x}", "🧠", "東京"}
	pick := func() []string {
		out := make([]string, r.IntN(5))
		for i := range out {
			if r.IntN(4) == 0 {
				out[i] = genText(r, 3)
			} else {
				out[i] = keys[r.IntN(len(keys))]
			}
		}
		return out
	}
	total := 1 + r.IntN(4)
	return shapeCase{unreadable: r.IntN(total + 1), total: total, foreign: pick(), expected: pick()}
}

func (c shapeCase) call() oracle.BatchCall {
	return oracle.BatchCall{Fn: "render.call", Args: map[string]any{
		"builder": "retain._shape_repair_message", "args": []any{c.unreadable, c.total, c.foreign, c.expected},
	}}
}

func (c shapeCase) local() string {
	msg, ok := ShapeRepairMessage(c.unreadable, c.total, c.foreign, c.expected)
	if !ok {
		return "null"
	}
	b, _ := json.Marshal(msg)
	return string(b)
}

func shapeOutcome(t testing.TB, res oracle.Result) string {
	if res.Err != nil {
		t.Fatalf("oracle: %v", res.Err)
	}
	var v *string
	if err := json.Unmarshal(res.Raw, &v); err != nil {
		t.Fatal(err)
	}
	if v == nil {
		return "null"
	}
	b, _ := json.Marshal(*v)
	return string(b)
}

// TestOracle compares the chunk prompt parts (system prompt, user message, schema variant) and the
// shape-repair turn with the reference builders on generated free-slot values. With
// -retainprompt.for it keeps going for that long.
func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r, n := oracletest.Rand(t), oracletest.N()
	mono := clock.Monotonic{}
	deadline := mono.Now().Add(*fuzzFor)
	total, errorsSeen, mismatches, rounds := 0, map[string]int{}, 0, 0
	for {
		rounds++
		cases := make([]fuzzCase, n)
		calls := make([]oracle.BatchCall, 0, 2*n)
		for i := range cases {
			cases[i] = genCase(r)
			calls = append(calls, cases[i].call(t))
		}
		shapes := make([]shapeCase, n)
		for i := range shapes {
			shapes[i] = genShapeCase(r)
			calls = append(calls, shapes[i].call())
		}
		res, err := pool.CallMany(context.Background(), calls, 200)
		if err != nil {
			t.Fatal(err)
		}
		for i, c := range cases {
			w, g := pythonOutcome(t, res[i]), c.local(t)
			if strings.HasPrefix(w, "error: ") {
				errorsSeen[w]++
			}
			if w != g {
				mismatches++
				if mismatches <= 10 {
					a, _ := json.Marshal(c.call(t).Args)
					t.Errorf("case %.1500s\npython %.1500s\n    go %.1500s\n%s", a, w, g, firstDiff([]byte(w), []byte(g)))
				}
			}
		}
		for i, c := range shapes {
			if w, g := shapeOutcome(t, res[n+i]), c.local(); w != g {
				mismatches++
				if mismatches <= 10 {
					t.Errorf("shape %d/%d %q / %q\npython %s\n    go %s", c.unreadable, c.total, c.foreign, c.expected, w, g)
				}
			}
		}
		total += 2 * n
		if mismatches > 0 || !mono.Now().Before(deadline) {
			break
		}
	}
	t.Logf("%d rounds, %d cases, %d mismatches, error classes on both sides: %v", rounds, total, mismatches, errorsSeen)
}
