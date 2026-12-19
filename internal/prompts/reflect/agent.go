package reflect

import (
	"errors"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	structuredOutputSystem = prompts.Text("reflect/structured_output_system")
	structuredOutputUser   = prompts.Text("reflect/structured_output_user")
	trimTextSystem         = prompts.Text("reflect/trim_text_system")
	trimTextUser           = prompts.Text("reflect/trim_text_user")
	trimDocumentSystem     = prompts.Text("reflect/trim_document_system")
	trimDocumentUser       = prompts.Text("reflect/trim_document_user")

	// CompactedToolResult replaces an old tool result when the loop compacts its context.
	CompactedToolResult = prompts.Text("reflect/compacted_tool_result")
	// FreshPagesGuidance is the guidance key added to a search_mental_models result of fresh pages.
	FreshPagesGuidance = prompts.Text("reflect/fresh_pages_guidance")
	// SearchFirstError answers a done or answer_ready that comes before any search returned.
	SearchFirstError = prompts.Text("reflect/search_first_error")
	// PicturesNote introduces knowledge-bank pictures in a user turn.
	PicturesNote = prompts.Text("reflect/pictures_note")
)

// maxCitedIDs bounds maxItems on done's id fields: grammar-compiling servers refuse large values.
const maxCitedIDs = 256

const (
	// DoneRejectedInstruction opens the error of a done call that could not be read.
	DoneRejectedInstruction = "Your done() call could not be read, so it was discarded. " +
		"Call done() again with the same content, fixing: "
	// DoneEmptyInstruction opens the error of a closing done call that carried no answer.
	DoneEmptyInstruction = "Your done() call carried no answer, so it was discarded. Call done() again: "
)

// ToolNotAvailable is the tool result of a call to a tool the loop did not offer.
func ToolNotAvailable(name string) string {
	return "Tool '" + name + "' is not available. Use only the tools provided to you."
}

// UnknownTool is the tool result of a call no executor handles.
func UnknownTool(name string) string { return "Unknown tool: " + name }

// MissingDoneAnswer says which field a done call left empty.
func MissingDoneAnswer(asDocument bool) string {
	field := "answer"
	if asDocument {
		field = "markdown"
	}
	return "the call has no `" + field + "`: write the full answer in `" + field + "`, not only `answer_found`"
}

// ErrorToolResult is the content of a tool turn that carries only an error.
func ErrorToolResult(msg string) string {
	s, err := pyjson.Dumps(om("error", msg), pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

// ErrNoStructuredProperties is the structured-output failure of a schema with no properties.
var ErrNoStructuredProperties = errors.New("response_schema declares no properties")

func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

func attributeError(v any, attr string) error {
	return &Error{Class: "AttributeError", Msg: "'" + pyval.TypeName(v) + "' object has no attribute '" + attr + "'"}
}

func schemaGet(v any, key string, def any) (any, error) {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, attributeError(v, "get")
	}
	if x, ok := m.Get(key); ok {
		return x, nil
	}
	return def, nil
}

func requiredSet(v any) (map[string]bool, error) {
	items, err := pyval.Iter(v)
	if err != nil {
		return nil, fromPyval(err)
	}
	set := map[string]bool{}
	for _, it := range items {
		if err := pyval.Hashable(it); err != nil {
			return nil, fromPyval(err)
		}
		if s, ok := it.(string); ok {
			set[s] = true
		}
	}
	return set, nil
}

// StructuredOutputMessages is the request that extracts the caller's schema from the answer: the
// schema dumped compactly in the caller's key order and one line per property. The caller builds the
// response model first; a schema without properties gives ErrNoStructuredProperties, a schema
// shape the reference fails on gives *Error.
func StructuredOutputMessages(answer string, schema *pyjson.OrderedMap) ([]llm.Message, error) {
	props, err := schemaGet(schema, "properties", pyjson.NewOrderedMap())
	if err != nil {
		return nil, err
	}
	req, err := schemaGet(schema, "required", []any{})
	if err != nil {
		return nil, err
	}
	required, err := requiredSet(req)
	if err != nil {
		return nil, err
	}
	if !pyval.Truthy(props) {
		return nil, ErrNoStructuredProperties
	}
	pm, ok := props.(*pyjson.OrderedMap)
	if !ok {
		return nil, attributeError(props, "items")
	}
	schemaStr, err := pyjson.Dumps(schema, pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return nil, err
	}
	var fields []string
	for name, fs := range pm.All() {
		typ, err := schemaGet(fs, "type", "string")
		if err != nil {
			return nil, err
		}
		desc, _ := schemaGet(fs, "description", "")
		marker := " (optional)"
		if required[name] {
			marker = " (REQUIRED)"
		}
		fields = append(fields, "- "+name+" ("+pyStr(typ)+")"+marker+": "+pyStr(desc))
	}
	user, err := pyfmt.Format(structuredOutputUser, nil, map[string]any{
		"answer": answer, "fields_text": strings.Join(fields, "\n"), "schema_str": schemaStr,
	})
	if err != nil {
		return nil, err
	}
	return []llm.Message{{Role: "system", Content: structuredOutputSystem}, {Role: "user", Content: user}}, nil
}

// LengthRewriteMessages asks to shorten the answer to maxTokens tokens, keeping what answers the
// question, as text or, for a document answer, as sections.
func LengthRewriteMessages(answer, question string, document bool, maxTokens int) []llm.Message {
	system, user := trimTextSystem, trimTextUser
	if document {
		system, user = trimDocumentSystem, trimDocumentUser
	}
	content, err := pyfmt.Format(user, nil, map[string]any{"max_tokens": maxTokens, "question": question, "answer": answer})
	if err != nil {
		panic(err)
	}
	return []llm.Message{{Role: "system", Content: system}, {Role: "user", Content: content}}
}

// LengthRewriteReask is the pair appended after a shortening that was not a document.
func LengthRewriteReask(rewritten string, errs []string) []llm.Message {
	return []llm.Message{
		{Role: "assistant", Content: rewritten},
		{Role: "user", Content: "That was not a document, so it was discarded. Fix: " + strings.Join(errs, "; ") +
			`. Respond ONLY with JSON: {"sections": [{"heading": "...", "level": 2, ` +
			`"blocks": ["markdown string", "markdown string"]}]}`},
	}
}

func fromPyval(err error) error {
	var e *pyval.Exception
	if errors.As(err, &e) {
		return &Error{Class: e.Class, Msg: e.Msg}
	}
	return err
}

func notStrInstance(v any) error {
	if v == nil {
		return &Error{Class: "TypeError", Msg: "'None' is not an instance of 'str'"}
	}
	return &Error{Class: "TypeError", Msg: "'" + pyval.TypeName(v) + "' object is not an instance of 'str'"}
}

func countStr(enc *tokenizer.Encoding, v any) (int, error) {
	s, ok := v.(string)
	if !ok {
		return 0, notStrInstance(v)
	}
	return enc.Count(s), nil
}

// CountMessagesTokens estimates the tokens of a conversation: text contents, text parts and the
// arguments of tool calls. Messages are JSON values as pyjson decodes them.
func CountMessagesTokens(enc *tokenizer.Encoding, messages []any) (int, error) {
	total := 0
	for _, msg := range messages {
		content, err := pyval.Get(msg, "content", nil)
		if err != nil {
			return 0, fromPyval(err)
		}
		if !pyval.Truthy(content) {
			content = ""
		}
		switch c := content.(type) {
		case string:
			total += enc.Count(c)
		case []any:
			for _, part := range c {
				if pm, ok := part.(*pyjson.OrderedMap); ok {
					if t, ok := get(pm, "text").(string); ok {
						total += enc.Count(t)
					}
				}
			}
		}
		calls, _ := pyval.Get(msg, "tool_calls", nil)
		if !pyval.Truthy(calls) {
			continue
		}
		items, err := pyval.Iter(calls)
		if err != nil {
			return 0, fromPyval(err)
		}
		for _, tc := range items {
			tm, ok := tc.(*pyjson.OrderedMap)
			if !ok {
				continue
			}
			fn, ok := tm.Get("function")
			if !ok {
				fn = pyjson.NewOrderedMap()
			}
			fm, ok := fn.(*pyjson.OrderedMap)
			if !ok {
				return 0, attributeError(fn, "get")
			}
			args, ok := fm.Get("arguments")
			if !ok {
				args = ""
			}
			n, err := countStr(enc, args)
			if err != nil {
				return 0, err
			}
			total += n
		}
	}
	return total, nil
}

var citedIDPrefixes = [...]struct{ field, prefix string }{
	{"memory_ids", "f"}, {"observation_ids", "o"}, {"mental_model_ids", "p"},
}

func keyError(k string) error { return &Error{Class: "KeyError", Msg: "'" + k + "'"} }

func item(m any, k string) (any, error) {
	om, ok := m.(*pyjson.OrderedMap)
	if !ok {
		return nil, &Error{Class: "TypeError", Msg: "'" + pyval.TypeName(m) + "' object is not subscriptable"}
	}
	v, ok := om.Get(k)
	if !ok {
		return nil, keyError(k)
	}
	return v, nil
}

// WithCitedHandles is the tools with done's id fields limited to the aliases handed out so far
// (an enum of them, maxItems their count) and made required; aliases lists them per prefix.
func WithCitedHandles(tools []toolschema.Tool, aliases func(prefix string) []string) ([]toolschema.Tool, error) {
	limited := make([]toolschema.Tool, 0, len(tools))
	for _, t := range tools {
		fn, err := schemaGet(t, "function", pyjson.NewOrderedMap())
		if err != nil {
			return nil, err
		}
		name, err := schemaGet(fn, "name", nil)
		if err != nil {
			return nil, err
		}
		if name != "done" {
			limited = append(limited, t)
			continue
		}
		t = clone(t)
		f, err := item(t, "function")
		if err != nil {
			return nil, err
		}
		params, err := item(f, "parameters")
		if err != nil {
			return nil, err
		}
		props, err := item(params, "properties")
		if err != nil {
			return nil, err
		}
		pm := params.(*pyjson.OrderedMap)
		req, ok := pm.Get("required")
		if !ok {
			req = []any{}
			pm.Set("required", req)
		}
		for _, c := range citedIDPrefixes {
			prop, ok := props.(*pyjson.OrderedMap).Get(c.field)
			if !ok {
				continue
			}
			handles := aliases(c.prefix)
			old, ok := prop.(*pyjson.OrderedMap)
			if !ok {
				return nil, &Error{Class: "TypeError", Msg: "'" + pyval.TypeName(prop) + "' object is not a mapping"}
			}
			items := om("type", "string")
			if len(handles) > 0 {
				enum := make([]any, len(handles))
				for i, h := range handles {
					enum[i] = h
				}
				items.Set("enum", enum)
			}
			np := pyjson.NewOrderedMap()
			for k, v := range old.All() {
				np.Set(k, v)
			}
			np.Set("items", items)
			np.Set("maxItems", int64(min(len(handles), maxCitedIDs)))
			props.(*pyjson.OrderedMap).Set(c.field, np)
			list, ok := req.([]any)
			if !ok {
				return nil, attributeError(req, "append")
			}
			if !containsStr(list, c.field) {
				list = append(list, c.field)
				pm.Set("required", list)
				req = list
			}
		}
		limited = append(limited, t)
	}
	return limited, nil
}

func containsStr(l []any, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}
