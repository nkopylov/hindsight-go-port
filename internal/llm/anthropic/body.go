package anthropic

import (
	"context"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// schemaFormat is a response format that carries its JSON schemas (jsonschema.Schema).
type schemaFormat interface {
	Strict() *pyjson.OrderedMap
	Provider() *pyjson.OrderedMap
}

// request is one call's body, the headers it adds to the client's, and whether the reply is
// constrained by output_config.
type request struct {
	body    *pyjson.OrderedMap
	headers [][2]string
	native  bool
}

func object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

var (
	unsupportedKeywords = []string{"maxItems", "minLength", "maxLength"}
	subschemaNameMaps   = []string{"$defs", "definitions", "properties", "patternProperties"}
)

// nativeSchema is node without the keywords native structured output refuses: maxItems, minLength,
// maxLength, and minItems above 1.
func nativeSchema(node any) any {
	switch x := node.(type) {
	case *pyjson.OrderedMap:
		out := pyjson.NewOrderedMap()
		for k, v := range x.All() {
			if slices.Contains(unsupportedKeywords, k) || k == "minItems" && !zeroOrOne(v) {
				continue
			}
			names, ok := v.(*pyjson.OrderedMap)
			if !ok || !slices.Contains(subschemaNameMaps, k) {
				out.Set(k, nativeSchema(v))
				continue
			}
			subs := pyjson.NewOrderedMap()
			for name, sub := range names.All() {
				subs.Set(name, nativeSchema(sub))
			}
			out.Set(k, subs)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = nativeSchema(e)
		}
		return out
	}
	return node
}

func zeroOrOne(v any) bool {
	switch x := v.(type) {
	case int64:
		return x == 0 || x == 1
	case float64:
		return x == 0 || x == 1
	case bool:
		return true
	}
	return false
}

// systemBlocks is the system prompt, and the schema text of a soft structured call, each in its own
// block with a cache marker: a schema that changes per request leaves the prompt's cache intact.
func systemBlocks(texts ...string) []any {
	var out []any
	for _, t := range texts {
		if t != "" {
			out = append(out, object("type", "text", "text", t, "cache_control", object("type", "ephemeral")))
		}
	}
	return out
}

// mergeExtra is extra with each key that is an object on both sides merged into body's value.
func mergeExtra(body, extra *pyjson.OrderedMap) *pyjson.OrderedMap {
	merged := pyjson.NewOrderedMap()
	for k, v := range extra.All() {
		if base, ok := body.Get(k); ok {
			bm, isMap := base.(*pyjson.OrderedMap)
			vm, both := v.(*pyjson.OrderedMap)
			if isMap && both {
				deep := pyjson.NewOrderedMap()
				for bk, bv := range bm.All() {
					deep.Set(bk, bv)
				}
				for mk, mv := range mergeExtra(bm, vm).All() {
					deep.Set(mk, mv)
				}
				v = deep
			}
		}
		merged.Set(k, v)
	}
	return merged
}

// buildRequest builds the body once per call, before the retry loop.
func (l *LLM) buildRequest(ctx context.Context, p llm.CallParams) request {
	var system string
	messages := []any{}
	for _, m := range p.Messages {
		switch {
		case m.Role != "system":
			messages = append(messages, object("role", m.Role, "content", m.ContentValue()))
		case system != "":
			system += "\n\n" + m.Content
		default:
			system = m.Content
		}
	}

	rejected := l.outputFormatRejected.Load()
	native := false
	var schema any
	var schemaText string
	if sf, ok := p.ResponseFormat.(schemaFormat); ok {
		if p.StrictSchema && !rejected {
			native = true
			schema = nativeSchema(sf.Strict())
		} else {
			schemaText = "You must respond with valid JSON matching this schema:\n" + jsonschema.Pretty(sf.Provider())
		}
	}

	maxTokens := int64(defaultMaxTokens)
	if p.MaxCompletionTokens != nil {
		maxTokens = int64(*p.MaxCompletionTokens)
	}
	body := object("model", l.opts.Model, "messages", messages, "max_tokens", maxTokens)
	if blocks := systemBlocks(system, schemaText); blocks != nil {
		body.Set("system", blocks)
	}
	if native {
		body.Set("output_config", object("format", object("type", "json_schema", "schema", schema)))
	}
	if l.opts.ExtraBody != nil {
		extra := pyjson.NewOrderedMap()
		for k, v := range l.opts.ExtraBody.All() {
			if k != "output_config" || !rejected {
				extra.Set(k, v)
			}
		}
		for k, v := range mergeExtra(body, extra).All() {
			body.Set(k, v)
		}
	}

	req := request{body: body, native: native}
	if id, ok := openaicompat.OpencodeSession(ctx, l.opts.BaseURL, messages); ok {
		req.headers = append(req.headers, [2]string{"x-opencode-session", id})
	}
	return req
}
