package reflect

import (
	"fmt"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	doneAnswerDefaultLanguage = prompts.Text("reflect/done_answer_default_language")
	doneSufficiencyGate       = prompts.Text("reflect/done_sufficiency_gate")

	baseTools  = loadTools("reflect/tools/mm1-obs1-rec1-exp1-doc0-lang0-ready0-dir0.json")
	readyTools = loadTools("reflect/tools/mm1-obs1-rec1-exp1-doc0-lang0-ready1-dir0.json")

	toolSearchMentalModels = toolNamed(baseTools, "search_mental_models")
	toolReadMentalModels   = toolNamed(baseTools, "read_mental_models")
	toolSearchObservations = toolNamed(baseTools, "search_observations")
	toolRecall             = toolNamed(baseTools, "recall")
	toolExpand             = toolNamed(baseTools, "expand")
	toolDone               = toolNamed(baseTools, "done")
	toolAnswerReady        = toolNamed(readyTools, "answer_ready")
)

func loadTools(path string) []toolschema.Tool {
	b, err := prompts.FS.ReadFile(path)
	if err != nil {
		panic(err)
	}
	v, err := pyjson.Loads(b)
	if err != nil {
		panic(err)
	}
	var out []toolschema.Tool
	for _, t := range v.([]any) {
		out = append(out, t.(*pyjson.OrderedMap))
	}
	return out
}

func toolNamed(tools []toolschema.Tool, name string) toolschema.Tool {
	for _, t := range tools {
		if toolName(t) == name {
			return t
		}
	}
	panic("prompts: no reflect tool " + name)
}

func toolName(t toolschema.Tool) any {
	fn, ok := get(t, "function").(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	return get(fn, "name")
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func clone(t toolschema.Tool) toolschema.Tool { return toolschema.DeepCopy(t).(*pyjson.OrderedMap) }

func path(m *pyjson.OrderedMap, keys ...string) *pyjson.OrderedMap {
	for _, k := range keys {
		m = get(m, k).(*pyjson.OrderedMap)
	}
	return m
}

// ToolFlags select the reflect tool set. DirectiveRules switch done to the variant that asks for
// directive compliance; OutputLanguage "" means unset.
type ToolFlags struct {
	DirectiveRules      []string
	IncludeMentalModels bool
	IncludeObservations bool
	IncludeRecall       bool
	IncludeExpand       bool
	AnswerAsDocument    bool
	OutputLanguage      string
	AnswerReady         bool
}

// GetReflectTools is the reflect tool list for the flags, done last. Every call returns fresh
// copies.
func GetReflectTools(f ToolFlags) []toolschema.Tool {
	var tools []toolschema.Tool
	if f.IncludeMentalModels {
		tools = append(tools, clone(toolSearchMentalModels), clone(toolReadMentalModels))
	}
	offer := func(t toolschema.Tool) toolschema.Tool {
		if f.IncludeRecall {
			return clone(t)
		}
		return withoutRecall(t)
	}
	if f.IncludeObservations {
		tools = append(tools, offer(toolSearchObservations))
	}
	if f.IncludeRecall {
		tools = append(tools, clone(toolRecall))
	}
	if f.IncludeExpand {
		tools = append(tools, offer(toolExpand))
	}
	if f.AnswerReady {
		tools = append(tools, offer(toolAnswerReady))
	}
	done := clone(toolDone)
	if len(f.DirectiveRules) > 0 {
		done = doneWithDirectives(f.DirectiveRules)
	}
	if f.AnswerAsDocument {
		done = doneForMarkdownDocument(done)
	}
	fn := get(done, "function").(*pyjson.OrderedMap)
	if f.AnswerReady {
		form := ""
		if f.AnswerAsDocument {
			form = ", as a markdown document"
		}
		fn.Set("description", "Your final answer"+form+". Call this only when "+
			"you are asked for the answer; until then, call "+
			"answer_ready once you have enough."+doneSufficiencyGate)
	}
	if f.OutputLanguage != "" {
		if answer, ok := get(path(fn, "parameters", "properties"), "answer").(*pyjson.OrderedMap); ok {
			answer.Set("description", strings.ReplaceAll(get(answer, "description").(string), doneAnswerDefaultLanguage, ""))
		}
		fn.Set("description", get(fn, "description").(string)+" LANGUAGE: Write the answer exclusively in "+
			f.OutputLanguage+", whatever language the question "+"and the retrieved memories are in.")
	}
	if !f.IncludeRecall {
		done = withoutRecall(done)
	}
	return append(tools, done)
}

// textAssumingRecall is cut from the tool descriptions of a reflect that does not offer recall.
var textAssumingRecall = []string{
	"If an observation is STALE, you should ALSO use recall() to verify with current facts. ",
	", so search the next level (search_observations, then recall) instead of answering around it",
	" from recall results",
	" Never call done to report that nothing is known unless recall has already run on the question's key terms.",
	" Never call answer_ready to report that nothing is known unless recall has already run on the question's key " +
		"terms.",
}

func withoutRecall(t toolschema.Tool) toolschema.Tool {
	t = clone(t)
	fn := get(t, "function").(*pyjson.OrderedMap)
	holders := []*pyjson.OrderedMap{fn}
	for _, v := range path(fn, "parameters", "properties").All() {
		holders = append(holders, v.(*pyjson.OrderedMap))
	}
	for _, h := range holders {
		for _, text := range textAssumingRecall {
			if d, ok := h.Get("description"); ok {
				h.Set("description", strings.ReplaceAll(d.(string), text, ""))
			}
		}
	}
	return t
}

func doneForMarkdownDocument(done toolschema.Tool) toolschema.Tool {
	fn := get(done, "function").(*pyjson.OrderedMap)
	params := get(fn, "parameters").(*pyjson.OrderedMap)
	props := get(params, "properties").(*pyjson.OrderedMap)
	markdown := om("type", "string", "description", "Your response as a markdown document: a '## ' heading per section, then its paragraphs, "+
		"lists, tables or code fences. "+noIDsInTextRule)
	out := om("answer_found", get(props, "answer_found"), "markdown", markdown)
	var ids []string
	for k, v := range props.All() {
		switch {
		case k == "answer":
		case strings.HasSuffix(k, "_ids"):
			ids = append(ids, k)
		case k != "answer_found":
			out.Set(k, v)
		}
	}
	for _, k := range ids {
		out.Set(k, get(props, k))
	}
	params.Set("properties", out)
	required := make([]any, 0, out.Len())
	for _, k := range out.Keys() {
		required = append(required, k)
	}
	params.Set("required", required)
	fn.Set("description", "Signal completion with your final answer, as a markdown document. Use this when you have "+
		"gathered enough information to answer the question."+doneSufficiencyGate)
	return done
}

func doneWithDirectives(rules []string) toolschema.Tool {
	lines := make([]string, len(rules))
	for i, r := range rules {
		lines[i] = fmt.Sprintf("  %d. %s", i+1, r)
	}
	list := strings.Join(lines, "\n")
	base := path(clone(toolDone), "function", "parameters", "properties")
	answer := strings.TrimSuffix(get(get(base, "answer").(*pyjson.OrderedMap), "description").(string), doneAnswerDefaultLanguage)
	return om("type", "function", "function", om(
		"name", "done",
		"description", "Signal completion with your final answer. IMPORTANT: You must confirm directive compliance before submitting. "+
			"Your answer will be REJECTED if it violates any directive.",
		"parameters", om(
			"type", "object",
			"properties", om(
				"answer", om("type", "string", "description", answer+" MANDATORY: Your answer MUST comply with ALL directives:\n"+list),
				"memory_ids", get(base, "memory_ids"),
				"mental_model_ids", get(base, "mental_model_ids"),
				"observation_ids", get(base, "observation_ids"),
				"answer_found", get(base, "answer_found"),
				"directive_compliance", om("type", "string", "description",
					"REQUIRED: Confirm your answer complies with ALL directives. List each directive and how your answer follows it:\n"+
						list+"\n\nFormat: 'Directive 1: [how answer complies]. Directive 2: [how answer complies]...'"),
			),
			"required", []any{"answer", "answer_found", "directive_compliance"},
		),
	))
}
