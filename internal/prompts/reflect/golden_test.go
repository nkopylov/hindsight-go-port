package reflect

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/doc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

const (
	goldenDir  = "../../../testdata/prompts"
	defaultNow = "2026-11-08T06:35:27.123456+00:00"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func encoding(t testing.TB) *tokenizer.Encoding {
	enc, err := tokenizer.Get("o200k_base")
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func boolOr(a *pyjson.OrderedMap, key string, def bool) bool {
	if v, ok := a.Get(key); ok {
		return v.(bool)
	}
	return def
}

func intPtr(v any) *int {
	n, ok := v.(int64)
	if !ok {
		return nil
	}
	i := int(n)
	return &i
}

// pyTZ is a zone named the way the reference prints it: an IANA key, or "UTC±HH:MM" for a fixed
// offset.
func pyTZ(t testing.TB, v any) *time.Location {
	s, _ := v.(string)
	if s == "" {
		return time.UTC
	}
	if s[0] == '+' || s[0] == '-' {
		var h, m int
		if _, err := fmt.Sscanf(s[1:], "%d:%d", &h, &m); err != nil {
			t.Fatal(err)
		}
		off := (h*60 + m) * 60
		if s[0] == '-' {
			off = -off
		}
		return time.FixedZone("UTC"+s, off)
	}
	loc, err := time.LoadLocation(s)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func fixedClock(t testing.TB, v any) clock.Clock {
	s, _ := v.(string)
	if s == "" {
		s = defaultNow
	}
	now, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return clock.NewFixed(now)
}

func profile(v any) BankProfile {
	m, _ := v.(*pyjson.OrderedMap)
	var p BankProfile
	if m == nil {
		return p
	}
	if n, ok := m.Get("name"); ok {
		s := n.(string)
		p.Name = &s
	}
	p.Mission = str(get(m, "mission"))
	if d, ok := get(m, "disposition").(*pyjson.OrderedMap); ok {
		p.Disposition = map[string]int{}
		for k, x := range d.All() {
			p.Disposition[k] = int(x.(int64))
		}
	}
	return p
}

func directives(v any) []Directive {
	var out []Directive
	l, _ := v.([]any)
	for _, x := range l {
		m := x.(*pyjson.OrderedMap)
		out = append(out, Directive{Name: str(get(m, "name")), Content: str(get(m, "content"))})
	}
	return out
}

type uuidStr string

// decodeValue turns the case encodings {"$dt": iso} and {"$uuid": hex} into a datetime and a UUID.
func decodeValue(t testing.TB, v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		if x.Len() == 1 {
			if s, ok := get(x, "$dt").(string); ok {
				d, err := time.Parse(time.RFC3339Nano, s)
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			if s, ok := get(x, "$uuid").(string); ok {
				return uuidStr(strings.ToLower(s))
			}
		}
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, decodeValue(t, e))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = decodeValue(t, e)
		}
		return out
	}
	return v
}

func history(t testing.TB, v any, decode bool) []HistoryEntry {
	var out []HistoryEntry
	for _, x := range v.([]any) {
		m := x.(*pyjson.OrderedMap)
		out1 := get(m, "output")
		if decode {
			out1 = decodeValue(t, out1)
		}
		e := HistoryEntry{Tool: str(get(m, "tool")), Output: out1}
		if in, ok := m.Get("input"); ok {
			e.Input = in
		}
		out = append(out, e)
	}
	return out
}

func entryValue(e HistoryEntry) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("tool", e.Tool)
	if e.Input != nil {
		m.Set("input", e.Input)
	}
	m.Set("output", e.Output)
	return m
}

func messagesJSON(t testing.TB, msgs []llm.Message) []byte {
	list := make([]any, len(msgs))
	for i, m := range msgs {
		list[i] = map[string]any{"role": m.Role, "content": m.Content}
	}
	b, err := jcs.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// rewriteErrors is why a shortening reply is not a document, nil when it is one.
func rewriteErrors(text string) []string {
	text = pyfmt.Strip(text)
	if text == "" {
		return []string{"(response): empty"}
	}
	v, err := jsonparse.Parse(text)
	var de *pyjson.DecodeError
	if errors.As(err, &de) {
		return []string{"(response): not JSON (" + de.Msg + ")"}
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok || !pyval.Truthy(get(m, "sections")) {
		return []string{"(response): expected an object with a non-empty 'sections' array"}
	}
	d, err := doc.DocumentFromSections(m)
	var se *doc.SectionsInvalidError
	if errors.As(err, &se) {
		return se.Errors
	}
	if pyfmt.Strip(doc.RenderDocument(d)) == "" {
		return []string{"(response): the sections rendered to nothing"}
	}
	return nil
}

func render(t testing.TB, builder string, a *pyjson.OrderedMap) ([]byte, error) {
	enc := encoding(t)
	switch builder {
	case "reflect.system_for_tools":
		s, err := SystemPromptForTools(ToolsPrompt{
			Profile:             profile(get(a, "bank_profile")),
			Context:             str(get(a, "context")),
			Directives:          directives(get(a, "directives")),
			HasMentalModels:     get(a, "has_mental_models").(bool),
			IncludeObservations: get(a, "include_observations").(bool),
			Budget:              str(get(a, "budget")),
			AnswerAsDocument:    get(a, "answer_as_document").(bool),
			OutputLanguage:      str(get(a, "llm_output_language")),
			AnswerReady:         get(a, "answer_ready").(bool),
			IncludeRecall:       boolOr(a, "include_recall", true),
			IncludeExpand:       boolOr(a, "include_expand", true),
		})
		return []byte(s), err
	case "reflect.agent_user":
		return []byte(AgentUserPrompt(str(get(a, "query")), str(get(a, "llm_output_language")), str(get(a, "mission")),
			fixedClock(t, get(a, "now")).Now(), pyTZ(t, get(a, "tz")))), nil
	case "reflect.final_system":
		s, err := FinalSystemPrompt(str(get(a, "mission")), str(get(a, "llm_output_language")), directives(get(a, "directives")),
			pyTZ(t, get(a, "tz")), fixedClock(t, get(a, "now")))
		return []byte(s), err
	case "reflect.final_prompt":
		return []byte(FinalPrompt(enc, str(get(a, "query")), history(t, get(a, "context_history"), true),
			profile(get(a, "bank_profile")), str(get(a, "additional_context")), int(get(a, "max_context_tokens").(int64)),
			intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")), boolOr(a, "as_document", false))), nil
	case "reflect.done_request":
		return []byte(DoneRequestPrompt(str(get(a, "query")), intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")),
			get(a, "as_document").(bool))), nil
	case "reflect.claims_prompt":
		return []byte(ChunkClaimsPrompt(str(get(a, "query")), history(t, get(a, "chunk"), true))), nil
	case "reflect.reduce_prompt":
		var sections []string
		for _, s := range get(a, "claim_sections").([]any) {
			sections = append(sections, s.(string))
		}
		return []byte(ReducePrompt(str(get(a, "query")), sections, profile(get(a, "bank_profile")),
			str(get(a, "additional_context")), intPtr(get(a, "max_tokens")), str(get(a, "llm_output_language")),
			boolOr(a, "as_document", false))), nil
	case "reflect.split_context_history":
		chunks := SplitContextHistory(enc, history(t, get(a, "context_history"), false), int(get(a, "max_context_tokens").(int64)))
		out := []any{}
		for _, c := range chunks {
			l := []any{}
			for _, e := range c {
				l = append(l, entryValue(e))
			}
			out = append(out, l)
		}
		s, err := pyjson.Dumps(out, pyjson.Options{Indent: pyjson.Spaces(1)})
		return []byte(s), err
	case "reflect.mm_refresh_context":
		return []byte(MentalModelRefreshContext(str(get(a, "name")), get(a, "delta").(bool))), nil
	case "reflect.disposition_line":
		s, err := BankDispositionLine(profile(get(a, "bank_profile")))
		return []byte(s), err
	case "reflect.structured_output":
		msgs, err := StructuredOutputMessages(str(get(a, "answer")), get(a, "response_schema").(*pyjson.OrderedMap))
		if err != nil {
			return nil, err
		}
		return messagesJSON(t, msgs), nil
	case "reflect.length_rewrite":
		answer := str(get(a, "answer"))
		maxTokens := int(get(a, "max_tokens").(int64))
		if enc.Count(answer) <= maxTokens {
			t.Fatal("answer within budget: no rewrite call")
		}
		document := get(a, "document") != nil
		msgs := LengthRewriteMessages(answer, str(get(a, "question")), document, maxTokens)
		for _, r := range get(a, "replies").([]any) {
			errs := rewriteErrors(r.(string))
			if errs == nil {
				t.Fatal("reply is a document: no re-ask")
			}
			msgs = append(msgs, LengthRewriteReask(r.(string), errs)...)
		}
		return messagesJSON(t, msgs), nil
	}
	t.Fatalf("unknown builder %s", builder)
	return nil, nil
}

func errorClass(err error) string {
	var e interface{ PyClass() string }
	if errors.As(err, &e) {
		return e.PyClass()
	}
	var fe *pyfmt.Error
	if errors.As(err, &fe) {
		return fe.Class
	}
	return fmt.Sprintf("%T", err)
}

func TestGolden(t *testing.T) {
	f, err := os.Open(filepath.Join(goldenDir, "cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	counts := map[string]int{}
	for sc.Scan() {
		c := must(pyjson.Loads(sc.Bytes())).(*pyjson.OrderedMap)
		builder := get(c, "builder").(string)
		if !strings.HasPrefix(builder, "reflect.") {
			continue
		}
		id := get(c, "id").(string)
		want := must(os.ReadFile(filepath.Join(goldenDir, "golden", id+".out")))
		counts[builder]++
		expectErr, _ := get(c, "expect_error").(string)
		t.Run(id, func(t *testing.T) {
			got, err := render(t, builder, get(c, "args").(*pyjson.OrderedMap))
			if expectErr != "" {
				if err == nil || errorClass(err) != expectErr {
					t.Fatalf("error %v (%s), want %s", err, errorClass(err), expectErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("mismatch\n%s", firstDiff(want, got))
			}
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"reflect.system_for_tools", "reflect.agent_user", "reflect.final_system", "reflect.final_prompt",
		"reflect.done_request", "reflect.claims_prompt", "reflect.reduce_prompt", "reflect.split_context_history",
		"reflect.mm_refresh_context", "reflect.disposition_line", "reflect.structured_output", "reflect.length_rewrite"} {
		if counts[b] == 0 {
			t.Errorf("no %s cases", b)
		}
	}
	t.Logf("cases: %v", counts)
}

// TestGoldenTools renders every flag combination of prompts/reflect/tools and compares the bytes.
func TestGoldenTools(t *testing.T) {
	files := must(filepath.Glob("../../../prompts/reflect/tools/*.json"))
	if len(files) != 256 {
		t.Fatalf("%d tool sets, want 256", len(files))
	}
	rules := []string{"Always answer in formal English.", "Never reveal {internal} identifiers — say \"redacted\" instead.",
		"Antworte höflich; keine Emojis 🚫."}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		bit := map[string]bool{}
		for _, part := range strings.Split(name, "-") {
			bit[part[:len(part)-1]] = part[len(part)-1] == '1'
		}
		flags := ToolFlags{IncludeMentalModels: bit["mm"], IncludeObservations: bit["obs"], IncludeRecall: bit["rec"],
			IncludeExpand: bit["exp"], AnswerAsDocument: bit["doc"], AnswerReady: bit["ready"]}
		if bit["lang"] {
			flags.OutputLanguage = "German"
		}
		if bit["dir"] {
			flags.DirectiveRules = rules
		}
		tools := GetReflectTools(flags)
		list := make([]any, len(tools))
		for i, x := range tools {
			list[i] = x
		}
		got := must(pyjson.Dumps(list, pyjson.Options{Indent: pyjson.Spaces(1)}))
		want := must(os.ReadFile(f))
		if got != string(want) {
			t.Errorf("%s: mismatch\n%s", name, firstDiff(want, []byte(got)))
		}
	}
}

func firstDiff(want, got []byte) string {
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	lo := max(0, i-80)
	return fmt.Sprintf("first difference at byte %d (want %d bytes, got %d)\nwant: %q\n got: %q",
		i, len(want), len(got), want[lo:min(len(want), i+80)], got[lo:min(len(got), i+80)])
}
