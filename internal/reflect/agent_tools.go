package reflect

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	knowledge "github.com/nkopylov/hindsight-go-port/internal/knowledge/service"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// normalizeToolName strips the wrappers some models put around a tool name: "call=",
// "functions." and anything from a leaked "<|" special token on.
func normalizeToolName(name string) string {
	name = strings.TrimPrefix(name, "call=")
	name = strings.TrimPrefix(name, "functions.")
	if i := strings.Index(name, "<|"); i >= 0 {
		name = name[:i]
	}
	return name
}

func isDoneTool(name string) bool { return normalizeToolName(name) == "done" }

// uniqueToolCallIDs picks one wire id per call, by position: an empty id or one already used in
// this conversation becomes "<id or toolcall>_<position>", suffixed until unused. emitted grows.
func uniqueToolCallIDs(calls []llm.ToolCall, emitted map[string]bool) []string {
	out := make([]string, len(calls))
	for pos, tc := range calls {
		wire := pyfmt.Strip(tc.ID)
		if wire == "" || emitted[wire] {
			base := wire
			if base == "" {
				base = "toolcall"
			}
			base += "_" + strconv.Itoa(pos)
			wire = base
			for attempt := 1; emitted[wire]; attempt++ {
				wire = base + "_" + strconv.Itoa(attempt)
			}
		}
		emitted[wire] = true
		out[pos] = wire
	}
	return out
}

func wireCall(tc llm.ToolCall, wire string) llm.ToolCall {
	return llm.ToolCall{ID: wire, Name: tc.Name, Arguments: argsOf(tc.Arguments)}
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

// messageValue is a message in the OpenAI shape the conversation is counted in.
func messageValue(m llm.Message) *pyjson.OrderedMap {
	switch {
	case len(m.ToolCalls) > 0:
		calls := make([]any, len(m.ToolCalls))
		for i, c := range m.ToolCalls {
			args, err := pyjson.Dumps(argsOf(c.Arguments), pyjson.Options{})
			if err != nil {
				panic(err)
			}
			calls[i] = object("id", c.ID, "type", "function", "function", object("name", c.Name, "arguments", args))
		}
		d := object("role", m.Role)
		if m.Content != "" {
			d.Set("content", m.Content)
		}
		d.Set("tool_calls", calls)
		return d
	case m.Role == "tool":
		return object("role", "tool", "tool_call_id", m.ToolCallID, "content", m.Content)
	}
	return object("role", m.Role, "content", m.ContentValue())
}

// pictureParts are knowledge-bank pictures as parts of a user turn, each after its label.
func pictureParts(pictures []knowledge.Picture) []any {
	parts := []any{object("type", "text", "text", reflectp.PicturesNote)}
	for _, p := range pictures {
		uri := "data:" + p.MediaType + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
		parts = append(parts, object("type", "text", "text", p.Label), object("type", "image_url", "image_url", object("url", uri)))
	}
	return parts
}

func getArg(args *pyjson.OrderedMap, key string, def any) any {
	if v, ok := args.Get(key); ok {
		return v
	}
	return def
}

func errorOutput(msg string) *pyjson.OrderedMap { return object("error", msg) }

// expandMemoryIDs is expand's memory_ids as a list: a bare string is one id, any other non-list
// none.
func expandMemoryIDs(args *pyjson.OrderedMap) []any {
	switch v := getArg(args, "memory_ids", nil).(type) {
	case string:
		return []any{v}
	case []any:
		return v
	}
	return nil
}

// executeTool runs one call by name with its resolved arguments; ceiling bounds the token
// arguments the model supplies. A malformed call is an error output; err is a tool that raised.
func (a *agent) executeTool(ctx context.Context, name string, args *pyjson.OrderedMap, ceiling int) (*pyjson.OrderedMap, []knowledge.Picture, error) {
	f := a.p.Tools
	name = normalizeToolName(name)
	if !a.enabled[name] && name != "done" {
		return errorOutput(reflectp.ToolNotAvailable(name)), nil, nil
	}
	lim := a.limits
	switch name {
	case "search_mental_models":
		q := getArg(args, "query", nil)
		if !pyval.Truthy(q) {
			return errorOutput("search_mental_models requires a query parameter"), nil, nil
		}
		n, msg := intArgOrError(args, "max_results", 5, nil, nil)
		if msg != "" {
			return errorOutput(msg), nil, nil
		}
		v, err := int64Arg(n)
		if err != nil {
			return nil, nil, err
		}
		return textual(f.SearchMentalModels(ctx, q, v))
	case "read_mental_models":
		raw := getArg(args, "mental_model_ids", nil)
		if !pyval.Truthy(raw) {
			raw = []any{}
		}
		if s, ok := raw.(string); ok {
			raw = []any{s}
		}
		ids, ok := raw.([]any)
		if !ok || len(ids) == 0 {
			return errorOutput("read_mental_models requires mental_model_ids"), nil, nil
		}
		n, msg := intArgOrError(args, "max_tokens", lim.MentalModelsReadMaxTokens, ptr(toolArgMinTokens), &ceiling)
		if msg != "" {
			return errorOutput(msg), nil, nil
		}
		return textual(f.ReadMentalModels(ctx, ids, int(n.Int64())))
	case "search_observations":
		q := getArg(args, "query", nil)
		if !pyval.Truthy(q) {
			return errorOutput("search_observations requires a query parameter"), nil, nil
		}
		n, msg := intArgOrError(args, "max_tokens", lim.ObservationsMaxTokens, ptr(toolArgMinTokens), &ceiling)
		if msg != "" {
			return errorOutput(msg), nil, nil
		}
		return textual(f.SearchObservations(ctx, q, int(n.Int64())))
	case "recall":
		q := getArg(args, "query", nil)
		if !pyval.Truthy(q) {
			return errorOutput("recall requires a query parameter"), nil, nil
		}
		n, msg := intArgOrError(args, "max_tokens", lim.RecallMaxTokens, ptr(toolArgMinTokens), &ceiling)
		if msg != "" {
			return errorOutput(msg), nil, nil
		}
		c, msg := intArgOrError(args, "max_chunk_tokens", lim.RecallChunkMaxTokens, ptr(toolArgMinTokens), &ceiling)
		if msg != "" {
			return errorOutput(msg), nil, nil
		}
		return f.Recall(ctx, q, int(n.Int64()), int(c.Int64()))
	case "expand":
		ids := expandMemoryIDs(args)
		if len(ids) == 0 {
			return errorOutput("expand requires memory_ids"), nil, nil
		}
		return textual(f.Expand(ctx, ids))
	}
	return errorOutput(reflectp.UnknownTool(name)), nil, nil
}

func textual(out *pyjson.OrderedMap, err error) (*pyjson.OrderedMap, []knowledge.Picture, error) {
	return out, nil, err
}

func ptr(n int) *int { return &n }

// int64Arg narrows a parsed integer argument to int; values past int64 are rejected (P5-DV-4).
func int64Arg(n *big.Int) (int, error) {
	if !n.IsInt64() || n.Int64() > math.MaxInt || n.Int64() < math.MinInt {
		return 0, fmt.Errorf("int argument %s outside the port's 64-bit range (P5-DV-4)", n.String())
	}
	return int(n.Int64()), nil
}

var nullishIntStrings = map[string]bool{"": true, "none": true, "null": true}

// intArg reads one integer tool argument as int() would, clamped to [minimum, maximum]; the
// maximum binds only a value the model supplied. ok false is int()'s TypeError, ValueError or
// OverflowError.
func intArg(args *pyjson.OrderedMap, key string, def int, minimum, maximum *int) (*big.Int, bool) {
	raw := getArg(args, key, nil)
	if !pyval.Truthy(raw) {
		return big.NewInt(int64(def)), true
	}
	if s, ok := raw.(string); ok && nullishIntStrings[pyfmt.Lower(pyfmt.Strip(s))] {
		return big.NewInt(int64(def)), true
	}
	v, ok := pyInt(raw)
	if !ok {
		return nil, false
	}
	if maximum != nil && v.Cmp(big.NewInt(int64(*maximum))) > 0 {
		v = big.NewInt(int64(*maximum))
	}
	if minimum != nil && v.Cmp(big.NewInt(int64(*minimum))) < 0 {
		v = big.NewInt(int64(*minimum))
	}
	return v, true
}

func intArgOrError(args *pyjson.OrderedMap, key string, def int, minimum, maximum *int) (*big.Int, string) {
	v, ok := intArg(args, key, def, minimum, maximum)
	if !ok {
		return big.NewInt(int64(def)), key + " must be an integer or null-like value"
	}
	return v, ""
}

func intArgSummary(args *pyjson.OrderedMap, key string, def int, minimum, maximum *int) string {
	v, ok := intArg(args, key, def, minimum, maximum)
	if !ok {
		return "invalid:" + pyval.Repr(getArg(args, key, nil))
	}
	return v.String()
}

// pyInt is int(v) for a JSON value; ok false where int() raises.
func pyInt(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return big.NewInt(1), true
		}
		return big.NewInt(0), true
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return new(big.Int).Set(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false
		}
		n, _ := big.NewFloat(math.Trunc(x)).Int(nil)
		return n, true
	case string:
		return intLiteral(x)
	}
	return nil, false
}

func decimalValue(r rune) (byte, bool) {
	if !unicode.IsDigit(r) {
		return 0, false
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return byte((r - start) % 10), true
}

// intLiteral is int(s): surrounding whitespace, a sign, single underscores between digits,
// Unicode decimal digits.
func intLiteral(s string) (*big.Int, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			d, ok := decimalValue(r)
			if !ok {
				return nil, false
			}
			b.WriteByte('0' + d)
		}
	}
	t := strings.Trim(b.String(), " \t\n\v\f\r\x1c\x1d\x1e\x1f")
	neg := false
	if t != "" && (t[0] == '+' || t[0] == '-') {
		neg = t[0] == '-'
		t = t[1:]
	}
	var digits strings.Builder
	prev := byte('_')
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch {
		case c == '_':
			if prev == '_' {
				return nil, false
			}
		case c >= '0' && c <= '9':
			digits.WriteByte(c)
		default:
			return nil, false
		}
		prev = c
	}
	if prev == '_' {
		return nil, false
	}
	n, ok := new(big.Int).SetString(digits.String(), 10)
	if !ok {
		return nil, false
	}
	if neg {
		n.Neg(n)
	}
	return n, true
}

func summarizeQuery(args *pyjson.OrderedMap) string {
	q := getArg(args, "query", nil)
	if !pyval.Truthy(q) {
		q = ""
	}
	return fmt.Sprintf("query_length=%d", pyfmt.Len(pyStr(q)))
}

// summarizeInput is a call's arguments for the completion log, resolved as the tool runs them.
func summarizeInput(name string, args *pyjson.OrderedMap, lim ToolLimits, ceiling int) string {
	minT := ptr(toolArgMinTokens)
	switch name {
	case "search_mental_models":
		return fmt.Sprintf("(%s, max_results=%s)", summarizeQuery(args), intArgSummary(args, "max_results", 5, nil, nil))
	case "search_observations":
		return fmt.Sprintf("(%s, max_tokens=%s)", summarizeQuery(args),
			intArgSummary(args, "max_tokens", lim.ObservationsMaxTokens, minT, &ceiling))
	case "recall":
		return fmt.Sprintf("(%s, max_tokens=%s, max_chunk_tokens=%s)", summarizeQuery(args),
			intArgSummary(args, "max_tokens", lim.RecallMaxTokens, minT, &ceiling),
			intArgSummary(args, "max_chunk_tokens", lim.RecallChunkMaxTokens, minT, &ceiling))
	case "expand":
		return fmt.Sprintf("(memory_ids=[%d ids])", len(expandMemoryIDs(args)))
	}
	return pyDictStr(args)
}

func pyDictStr(m *pyjson.OrderedMap) string {
	s, err := pyfmt.Repr(m)
	if err != nil {
		return fmt.Sprint(m)
	}
	return s
}
