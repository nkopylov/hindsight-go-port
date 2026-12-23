package openaicompat

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// Helpers the other provider implementations share.

// StripCodeFences is the JSON text of a reply that may wrap it in a markdown fence or prose.
func StripCodeFences(content string) string { return stripCodeFences(content) }

// CompactJSON is json.dumps(v, separators=(",", ":"), ensure_ascii=False).
func CompactJSON(v any) string { return compact(v) }

// SpanText is a result as the trace records it.
func SpanText(v any) string { return spanText(v) }

// PyStr is str() of a decoded JSON value.
func PyStr(v any) string { return pyStr(v) }

// Classed gives a JSON decode or encode error its Python class.
func Classed(err error) error { return classed(err) }

// MergeExtra is extra with each key that is an object on both sides merged into body's value.
func MergeExtra(body, extra *pyjson.OrderedMap) *pyjson.OrderedMap {
	merged := pyjson.NewOrderedMap()
	for k, v := range extra.All() {
		if base, ok := body.Get(k); ok {
			bm, isMap := base.(*pyjson.OrderedMap)
			vm, both := v.(*pyjson.OrderedMap)
			if isMap && both {
				deep := copyMap(bm)
				for mk, mv := range MergeExtra(bm, vm).All() {
					deep.Set(mk, mv)
				}
				v = deep
			}
		}
		merged.Set(k, v)
	}
	return merged
}

// JSONObject decodes a configured JSON object; nil when unset.
func JSONObject(raw config.JSON) (*pyjson.OrderedMap, error) { return jsonObject(raw) }

// EnvHeaders are the headers of a variable the OpenAI and Anthropic SDKs read: one "Name: value" per line.
func EnvHeaders(name string) (out [][2]string) {
	for line := range strings.SplitSeq(os.Getenv(name), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			out = append(out, [2]string{strings.TrimSpace(k), strings.TrimSpace(v)})
		}
	}
	return out
}

// withSDKHeaders adds what the OpenAI SDK takes from the environment; the configured headers win. The SDK's merge
// lets a configured organization or project win only in the SDK's own spelling.
func withSDKHeaders(configured [][2]string) [][2]string {
	out := append(EnvHeaders("OPENAI_CUSTOM_HEADERS"), configured...)
	for _, h := range [][2]string{{"OpenAI-Organization", "OPENAI_ORG_ID"}, {"OpenAI-Project", "OPENAI_PROJECT_ID"}} {
		same := func(c [2]string) bool { return c[0] == h[0] }
		if v, ok := os.LookupEnv(h[1]); ok && !slices.ContainsFunc(out, same) {
			out = append(out, [2]string{h[0], v})
		}
	}
	return out
}

// HeaderList is a configured JSON object of headers as name-value pairs.
func HeaderList(raw config.JSON) ([][2]string, error) { return headerList(raw) }

// OpencodeSession is the x-opencode-session value of a request to an opencode.ai base URL or one
// on a configured gateway domain.
func OpencodeSession(ctx context.Context, base string, domains []string, messages []any) (string, bool) {
	if !isOpencodeHost(base, domains) {
		return "", false
	}
	return affinityID(ctx, messages)
}

// AffinityID is the key that keeps the calls of one operation run, or of one first message, on one prompt cache.
func AffinityID(ctx context.Context, messages []llm.Message) (string, bool) {
	return affinityID(ctx, bodyFromMessages(messages))
}

// ResponsesContent is a message's content as the Responses API takes it.
func ResponsesContent(m llm.Message) any {
	if m.Parts == nil {
		return m.Content
	}
	return responsesContent(m.Parts, m.Role)
}

// Validated is value as p's response model (llm.ValidateReply), unless validation is skipped or
// the format has none.
func Validated(p llm.CallParams, value any) (any, error) {
	if p.SkipValidation {
		return value, nil
	}
	if m, ok := p.ResponseFormat.(Model); ok {
		return llm.ValidateReply(m, value)
	}
	return value, nil
}

// ParseJSONReply is a structured reply decoded and validated: the fenced or outermost JSON of
// content parsed strictly, else, for a complete generation only, repaired with jsonparse.Parse. A
// repaired reply that fails the schema is a JSONDecodeError, so the caller retries it; strict JSON
// that fails the schema keeps its ValidationError.
func ParseJSONReply(content string, p llm.CallParams, complete bool) (any, error) {
	text := stripCodeFences(content)
	data, err := pyjson.LoadsString(text)
	if err == nil {
		return Validated(p, data)
	}
	if !isDecodeError(err) || !complete {
		return nil, classed(err)
	}
	if data, err = jsonparse.Parse(text); err != nil {
		return nil, classed(err)
	}
	result, err := Validated(p, data)
	var ve *pyerrors.ValidationError
	if errors.As(err, &ve) {
		return nil, classed(&pyjson.DecodeError{Msg: "repaired reply does not fit the schema: " + ve.Error(), Lineno: 1, Colno: 1})
	}
	return result, err
}

// PyError is an exception of the Python class class with message msg.
func PyError(class, msg string) error { return &pyError{class, errors.New(msg)} }
