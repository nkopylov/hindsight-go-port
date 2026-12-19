// Package toolschema makes tool calling a structured reply: the functions are declared in the
// system prompt, the turn asks for its call in words and the reply is held to a JSON schema. No
// provider is ever sent tools or tool_choice. Tools and messages are JSON values (OrderedMap
// dicts) so every rendered byte matches the reference.
package toolschema

import (
	"slices"
	"sort"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// ToolChoiceMode is what a tool-calling turn may call.
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = "auto"
	ToolChoiceRequired ToolChoiceMode = "required"
	ToolChoiceNamed    ToolChoiceMode = "named"
)

// ToolChoice is a turn's tool selection; FunctionName is set only in ToolChoiceNamed mode.
type ToolChoice struct {
	Mode         ToolChoiceMode
	FunctionName string
}

// Validate applies the construction checks of a tool choice.
func (c ToolChoice) Validate() error {
	switch c.Mode {
	case ToolChoiceNamed:
		if c.FunctionName == "" || c.FunctionName != pyfmt.Strip(c.FunctionName) {
			return valueError("Named tool choice requires a non-empty canonical function name")
		}
	case ToolChoiceAuto, ToolChoiceRequired:
		if c.FunctionName != "" {
			return valueError("Tool choice mode " + pyval.Repr(string(c.Mode)) + " cannot include a function name")
		}
	default:
		return valueError(pyval.Repr(string(c.Mode)) + " is not a valid LLMToolChoiceMode")
	}
	return nil
}

// ToolCall is one call the model asked for.
type ToolCall struct {
	ID        string
	Name      string
	Arguments *pyjson.OrderedMap
}

// Error is a Python exception raised by this package: Class is its type name, Msg its str().
type Error struct{ Class, Msg string }

func (e *Error) Error() string   { return e.Msg }
func (e *Error) PyClass() string { return e.Class }

func valueError(msg string) error { return &Error{Class: "ValueError", Msg: msg} }

// Tool is one tool definition: {"type": "function", "function": {...}} or the function dict itself.
type Tool = *pyjson.OrderedMap

func function(t Tool) *pyjson.OrderedMap {
	if f, ok := t.Get("function"); ok {
		if m, ok := f.(*pyjson.OrderedMap); ok {
			return m
		}
	}
	return t
}

func get(m *pyjson.OrderedMap, k string) any {
	if m == nil {
		return nil
	}
	v, _ := m.Get(k)
	return v
}

func lookup(m *pyjson.OrderedMap, k string) (any, bool) {
	if m == nil {
		return nil, false
	}
	return m.Get(k)
}

func getOr(m *pyjson.OrderedMap, k string, def any) any {
	if v, ok := lookup(m, k); ok {
		return v
	}
	return def
}

func hashKey(v any) (any, bool) {
	switch v.(type) {
	case nil, string, bool, int64, float64:
		return v, true
	}
	return nil, false
}

func nameIs(t Tool, name string) bool {
	s, ok := get(function(t), "name").(string)
	return ok && s == name
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil, bool, string, int, int64, float64, []any, *pyjson.OrderedMap:
		return pyval.Truthy(x)
	}
	return true
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// DeepCopy copies the dicts and lists of a JSON value.
func DeepCopy(v any) any {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, e := range x.All() {
			out.Set(k, DeepCopy(e))
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = DeepCopy(e)
		}
		return out
	}
	return v
}

func memberSet(v any) map[string]bool {
	set := map[string]bool{}
	if !truthy(v) {
		return set
	}
	items, err := pyval.Iter(v)
	if err != nil {
		return set
	}
	for _, it := range items {
		if s, ok := it.(string); ok {
			set[s] = true
		}
	}
	return set
}

// Closed is the strict subset of schema: each object closed, each property required, a property
// the schema left optional made nullable as anyOf [prop, {"type": "null"}].
func Closed(schema any) any {
	schema = DeepCopy(schema)
	closeNode(schema)
	return schema
}

func closeNode(node any) {
	switch x := node.(type) {
	case *pyjson.OrderedMap:
		if props, ok := get(x, "properties").(*pyjson.OrderedMap); ok && get(x, "type") == "object" {
			required := memberSet(get(x, "required"))
			names := props.Keys()
			for _, name := range names {
				prop, _ := props.Get(name)
				pm, isMap := prop.(*pyjson.OrderedMap)
				if _, typed := get(pm, "type").(string); !required[name] && isMap && typed {
					props.Set(name, object("anyOf", []any{pm, object("type", "null")}))
				}
			}
			req := make([]any, len(names))
			for i, n := range names {
				req[i] = n
			}
			x.Set("required", req)
			x.Set("additionalProperties", false)
		}
		for _, v := range x.All() {
			closeNode(v)
		}
	case []any:
		for _, v := range x {
			closeNode(v)
		}
	}
}

var trailingArguments = []string{"reason"}

// ArgumentsSchema is the tool's arguments as a closed schema, with reason written last.
func ArgumentsSchema(t Tool) (*pyjson.OrderedMap, error) {
	params := get(function(t), "parameters")
	if !truthy(params) {
		params = object("type", "object", "properties", pyjson.NewOrderedMap())
	}
	pm, ok := params.(*pyjson.OrderedMap)
	if !ok {
		return nil, &Error{Class: "TypeError", Msg: "'" + pyval.TypeName(params) + "' object is not a mapping"}
	}
	base := object("type", "object")
	for k, v := range pm.All() {
		base.Set(k, v)
	}
	schema := Closed(base).(*pyjson.OrderedMap)
	props, ok := get(schema, "properties").(*pyjson.OrderedMap)
	if !ok {
		return schema, nil
	}
	if !slices.ContainsFunc(trailingArguments, func(n string) bool { _, has := props.Get(n); return has }) {
		return schema, nil
	}
	ordered := pyjson.NewOrderedMap()
	for k, v := range props.All() {
		if !slices.Contains(trailingArguments, k) {
			ordered.Set(k, v)
		}
	}
	for _, k := range trailingArguments {
		if v, has := props.Get(k); has {
			ordered.Set(k, v)
		}
	}
	schema.Set("properties", ordered)
	req := []any{}
	for _, k := range ordered.Keys() {
		req = append(req, k)
	}
	schema.Set("required", req)
	return schema, nil
}

// Held is the JSON schema a turn's reply is held to, and the name it is sent under.
type Held struct {
	Name   string
	Schema *pyjson.OrderedMap
}

// ResponseSchema is the schema the reply is held to for this turn.
func ResponseSchema(tools []Tool, choice ToolChoice) (Held, error) {
	if choice.Mode == ToolChoiceNamed {
		t, err := ForcedTool(tools, choice)
		if err != nil {
			return Held{}, err
		}
		args, err := ArgumentsSchema(t)
		if err != nil {
			return Held{}, err
		}
		return Held{Name: str(get(function(t), "name")), Schema: args}, nil
	}
	options := make([]any, len(tools))
	for i, t := range tools {
		args, err := ArgumentsSchema(t)
		if err != nil {
			return Held{}, err
		}
		options[i] = object(
			"type", "object",
			"properties", object(
				"name", object("type", "string", "enum", []any{get(function(t), "name")}),
				"arguments", args,
			),
			"required", []any{"name", "arguments"},
			"additionalProperties", false,
		)
	}
	return Held{Name: "next_call", Schema: object(
		"type", "object",
		"properties", object("call", object("anyOf", options)),
		"required", []any{"call"},
		"additionalProperties", false,
	)}, nil
}

// ForcedTool is the one declared tool a named choice selects.
func ForcedTool(tools []Tool, choice ToolChoice) (Tool, error) {
	if choice.FunctionName == "" {
		return nil, valueError("Tool choice does not select a named function")
	}
	var matches []Tool
	for _, t := range tools {
		if nameIs(t, choice.FunctionName) {
			matches = append(matches, t)
		}
	}
	if len(matches) != 1 {
		return nil, valueError("Named tool_choice must reference exactly one declared tool; found " +
			pyval.Repr(int64(len(matches))) + " for " + pyval.Repr(choice.FunctionName))
	}
	return matches[0], nil
}

// TurnRequest is the user turn that asks for this turn's call in words; asCall asks a forced
// turn for the free turn's {"call": ...} shape.
func TurnRequest(tools []Tool, choice ToolChoice, asCall bool) (string, error) {
	if choice.Mode == ToolChoiceNamed {
		t, err := ForcedTool(tools, choice)
		if err != nil {
			return "", err
		}
		fn := function(t)
		desc, _ := get(fn, "description").(string)
		purpose := strings.TrimRight(pyfmt.Strip(strings.SplitN(desc, ". ", 2)[0]), ".")
		name := str(get(fn, "name"))
		paren := ""
		if purpose != "" {
			paren = " (" + purpose + ")"
		}
		if asCall {
			return "Call `" + name + "` now" + paren + ". Reply with one JSON object, " +
				`{"call": {"name": "` + name + `", "arguments": {...}}}.`, nil
		}
		return "Call `" + name + "` now" + paren + ". Reply with only its arguments, as one JSON object.", nil
	}
	if asCall {
		names := make([]string, len(tools))
		for i, t := range tools {
			names[i] = "`" + str(get(function(t), "name")) + "`"
		}
		return "Decide your next step: call exactly ONE of the functions this turn allows (" + strings.Join(names, ", ") + "). " +
			`Reply with one JSON object, {"call": {"name": <function name>, "arguments": {...}}}.`, nil
	}
	return "Decide your next step: call exactly ONE of the declared functions. Reply with one JSON object, " +
		`{"call": {"name": <function name>, "arguments": {...}}}.`, nil
}

func loads(content *string) (any, bool, error) {
	text := ""
	if content != nil {
		text = *content
	}
	v, err := pyjson.LoadsString(text)
	if err != nil {
		if _, ok := err.(*pyjson.DecodeError); ok {
			return nil, false, nil
		}
		return nil, false, err
	}
	return v, true, nil
}

// CallsFromReply is the call a schema-held reply stands for. Arguments that do not parse ride as
// _raw; null arguments are dropped. The id is call_<name>_<12 random hex digits>.
func CallsFromReply(content *string, tools []Tool, choice ToolChoice) ([]ToolCall, error) {
	reply, _, err := loads(content)
	if err != nil {
		return nil, err
	}
	if m, ok := reply.(*pyjson.OrderedMap); ok {
		if s, ok := get(m, "call").(string); ok {
			decoded, err := decodedCall(s)
			if err != nil {
				return nil, err
			}
			copied := pyjson.NewOrderedMap()
			for k, v := range m.All() {
				copied.Set(k, v)
			}
			copied.Set("call", decoded)
			reply = copied
		}
	}
	var name, arguments any
	if choice.Mode == ToolChoiceNamed {
		t, err := ForcedTool(tools, choice)
		if err != nil {
			return nil, err
		}
		name = get(function(t), "name")
		arguments = unwrapped(reply, name)
	} else {
		var call *pyjson.OrderedMap
		if m, ok := reply.(*pyjson.OrderedMap); ok {
			call, _ = get(m, "call").(*pyjson.OrderedMap)
		}
		name, arguments = get(call, "name"), get(call, "arguments")
		if !truthy(name) {
			return nil, nil
		}
	}
	s, ok := name.(string)
	if !ok {
		return nil, &Error{Class: "ValidationError", Msg: "1 validation error for LLMToolCall\nname\n  Input should be a valid string"}
	}
	args := pyjson.NewOrderedMap()
	if m, ok := arguments.(*pyjson.OrderedMap); ok {
		for k, v := range m.All() {
			if v != nil {
				args.Set(k, v)
			}
		}
	} else {
		raw := ""
		if content != nil {
			raw = *content
		}
		args.Set("_raw", raw)
	}
	return []ToolCall{{ID: "call_" + s + "_" + ids.NewHex()[:12], Name: s, Arguments: args}}, nil
}

// decodedCall is a call the model wrote as a JSON string, as the object it stands for: the first
// object of the stripped string, whatever trails it (#6956). Anything else stays the string.
func decodedCall(call string) (any, error) {
	decoded, _, err := pyjson.RawDecodeString(pyfmt.Strip(call))
	if err != nil {
		if _, ok := err.(*pyjson.DecodeError); ok {
			return call, nil
		}
		return nil, err
	}
	if _, ok := decoded.(*pyjson.OrderedMap); ok {
		return decoded, nil
	}
	return call, nil
}

func unwrapped(reply any, name any) any {
	m, ok := reply.(*pyjson.OrderedMap)
	if !ok || m.Len() != 1 {
		return reply
	}
	key := m.Keys()[0]
	value, _ := m.Get(key)
	vm, isMap := value.(*pyjson.OrderedMap)
	if s, ok := name.(string); ok && key == s && isMap {
		return vm
	}
	if key == "call" && isMap {
		n, ok := get(vm, "name").(string)
		s, sok := name.(string)
		if args, isArgs := get(vm, "arguments").(*pyjson.OrderedMap); ok && sok && n == s && isArgs {
			return args
		}
	}
	return reply
}

// ReplyViolation is how a reply fails to be a call, in words the model can correct; nil if it is one.
func ReplyViolation(content *string, calls []ToolCall, tools []Tool) *string {
	msg := func(s string) *string { return &s }
	if len(calls) == 0 {
		return msg(`the reply names no function; reply as {"call": {"name": <function name>, "arguments": {...}}}`)
	}
	call := calls[0]
	var tool Tool
	for _, t := range tools {
		if nameIs(t, call.Name) {
			tool = t
			break
		}
	}
	if tool == nil {
		allowed := make([]string, len(tools))
		for i, t := range tools {
			allowed[i] = "`" + str(get(function(t), "name")) + "`"
		}
		return msg("`" + call.Name + "` can't be called on this turn; call one of " + strings.Join(allowed, ", "))
	}
	if call.Arguments.Len() == 1 {
		if _, raw := call.Arguments.Get("_raw"); raw {
			if _, ok, err := loads(content); !ok && err == nil {
				return nil
			}
			return msg("the arguments of `" + call.Name + "` must be one JSON object, under \"arguments\"")
		}
	}
	var declared []string
	params := get(function(tool), "parameters")
	if pm, ok := params.(*pyjson.OrderedMap); ok {
		if props, ok := get(pm, "properties").(*pyjson.OrderedMap); ok {
			declared = props.Keys()
		}
	}
	argNames := call.Arguments.Keys()
	if len(declared) > 0 && len(argNames) > 0 && !slices.ContainsFunc(argNames, func(a string) bool { return slices.Contains(declared, a) }) {
		sort.Strings(declared)
		sort.Strings(argNames)
		return msg("the arguments of `" + call.Name + "` are its parameters (" + strings.Join(declared, ", ") +
			"); the reply has none of them, only " + strings.Join(argNames, ", "))
	}
	return nil
}

// NativeCallReply reads a tool turn answered with a native call as the reply the schema asked
// for: {"call": {"name", "arguments"}}. Nil unless schemaTurn and there is a named first call.
func NativeCallReply(schemaTurn bool, toolCalls any) *string {
	if !schemaTurn || !truthy(toolCalls) {
		return nil
	}
	list, ok := toolCalls.([]any)
	if !ok {
		return nil
	}
	first, _ := list[0].(*pyjson.OrderedMap)
	fn, _ := get(first, "function").(*pyjson.OrderedMap)
	name, arguments := get(fn, "name"), get(fn, "arguments")
	if !truthy(name) {
		return nil
	}
	if s, ok := arguments.(string); ok {
		if v, err := pyjson.LoadsString(s); err == nil {
			arguments = v
		}
	}
	out := pyval.Dumps(object("call", object("name", name, "arguments", arguments)), false)
	return &out
}

// Declarations is the system-prompt section that declares the functions.
func Declarations(tools []Tool) string {
	functions := make([]any, len(tools))
	for i, t := range tools {
		f := pyjson.NewOrderedMap()
		for k, v := range function(t).All() {
			if k == "name" || k == "description" || k == "parameters" {
				f.Set(k, v)
			}
		}
		functions[i] = f
	}
	s, err := pyjson.Dumps(functions, pyjson.Options{Indent: pyjson.Spaces(1)})
	if err != nil {
		panic(err)
	}
	return "## Functions\n\nYou act by calling these functions:\n\n" + s
}

// AsTextMessages is the conversation as plain role/content turns with the functions declared in
// the system prompt: an earlier call is the assistant's {"call": ...} text, its result a user turn
// naming the function, and back-to-back user turns are joined.
func AsTextMessages(messages []any, tools []Tool, keepParts bool) []any {
	names := map[any]any{}
	var out []any
	for _, raw := range messages {
		m, _ := raw.(*pyjson.OrderedMap)
		role := get(m, "role")
		switch {
		case role == "assistant" && truthy(get(m, "tool_calls")):
			calls, _ := get(m, "tool_calls").([]any)
			texts := make([]string, 0, len(calls))
			for _, c := range calls {
				cm, _ := c.(*pyjson.OrderedMap)
				fn := cm
				if f, ok := lookup(cm, "function"); ok {
					fn, _ = f.(*pyjson.OrderedMap)
				}
				if id, ok := hashKey(getOr(cm, "id", "")); ok {
					names[id] = get(fn, "name")
				}
				arguments := get(fn, "arguments")
				if s, ok := arguments.(string); ok {
					if v, err := pyjson.LoadsString(s); err == nil {
						arguments = v
					}
				}
				texts = append(texts, pyval.Dumps(object("call", object("name", get(fn, "name"), "arguments", arguments)), false))
			}
			text := strings.Join(texts, "\n")
			if c := get(m, "content"); truthy(c) {
				text = str(c) + "\n" + text
			}
			out = append(out, object("role", "assistant", "content", text))
		case role == "tool":
			name := get(m, "name")
			if !truthy(name) {
				name = "the function"
				if id, ok := hashKey(getOr(m, "tool_call_id", "")); ok {
					if n, found := names[id]; found {
						name = n
					}
				}
			}
			content := ""
			if c := get(m, "content"); truthy(c) {
				content = str(c)
			}
			out = append(out, object("role", "user", "content", "Result of `"+str(name)+"`:\n"+content))
		default:
			kept := pyjson.NewOrderedMap()
			for k, v := range m.All() {
				if k == "role" || k == "content" {
					kept.Set(k, v)
				}
			}
			out = append(out, kept)
		}
	}
	out = joinedUserTurns(out, keepParts)
	decl := Declarations(tools)
	if len(out) > 0 && get(out[0].(*pyjson.OrderedMap), "role") == "system" {
		prev := ""
		if c := get(out[0].(*pyjson.OrderedMap), "content"); truthy(c) {
			prev = str(c)
		}
		out[0] = object("role", "system", "content", prev+"\n\n"+decl)
	} else {
		out = append([]any{object("role", "system", "content", decl)}, out...)
	}
	return out
}

// WithCachedTurnRequest is the text conversation with this turn's request added and a cache
// marker on the last part the next turn sends again.
func WithCachedTurnRequest(messages []any, request string) []any {
	head, last := messages[:len(messages)-1], messages[len(messages)-1].(*pyjson.OrderedMap)
	if get(last, "role") == "system" {
		return append(slices.Clone(messages), object("role", "user", "content", request))
	}
	parts := slices.Clone(asParts(get(last, "content")))
	marked := pyjson.NewOrderedMap()
	if pm, ok := parts[len(parts)-1].(*pyjson.OrderedMap); ok {
		for k, v := range pm.All() {
			marked.Set(k, v)
		}
	}
	marked.Set("cache_control", object("type", "ephemeral"))
	parts[len(parts)-1] = marked
	withContent := func(content any) *pyjson.OrderedMap {
		m := pyjson.NewOrderedMap()
		for k, v := range last.All() {
			m.Set(k, v)
		}
		m.Set("content", content)
		return m
	}
	out := slices.Clone(head)
	if get(last, "role") == "user" {
		return append(out, withContent(append(parts, object("type", "text", "text", request))))
	}
	return append(out, withContent(parts), object("role", "user", "content", request))
}

func joinedUserTurns(messages []any, keepParts bool) []any {
	var out []any
	for _, raw := range messages {
		m := raw.(*pyjson.OrderedMap)
		if len(out) > 0 && get(m, "role") == "user" && get(out[len(out)-1].(*pyjson.OrderedMap), "role") == "user" {
			first, second := get(out[len(out)-1].(*pyjson.OrderedMap), "content"), get(m, "content")
			if keepParts {
				first, second = asParts(first), asParts(second)
			}
			out[len(out)-1] = object("role", "user", "content", joined(first, second))
		} else {
			out = append(out, m)
		}
	}
	return out
}

func joined(first, second any) any {
	a, aok := first.(string)
	b, bok := second.(string)
	if aok && bok {
		return a + "\n\n" + b
	}
	return append(slices.Clone(asParts(first)), asParts(second)...)
}

func asParts(content any) []any {
	if l, ok := content.([]any); ok {
		return l
	}
	if !truthy(content) {
		content = ""
	}
	return []any{object("type", "text", "text", content)}
}

// Format is a raw JSON schema passed where providers take a response model: its name is the
// held schema's name and both generated schemas are the schema itself.
type Format struct{ *jsonschema.Schema }

// SchemaFormat is the response format of a held schema.
func SchemaFormat(h Held) *Format { return &Format{jsonschema.FromRaw(h.Name, h.Schema)} }
