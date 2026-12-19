package openaicompat

import (
	"context"
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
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

// JSONObject decodes a configured JSON object; nil when unset.
func JSONObject(raw config.JSON) (*pyjson.OrderedMap, error) { return jsonObject(raw) }

// HeaderList is a configured JSON object of headers as name-value pairs.
func HeaderList(raw config.JSON) ([][2]string, error) { return headerList(raw) }

// OpencodeSession is the x-opencode-session value of a request to an opencode.ai base URL.
func OpencodeSession(ctx context.Context, base string, messages []any) (string, bool) {
	if !hostMatches(hostname(base), "opencode.ai") {
		return "", false
	}
	return affinityID(ctx, messages)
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

// PyError is an exception of the Python class class with message msg.
func PyError(class, msg string) error { return &pyError{class, errors.New(msg)} }
