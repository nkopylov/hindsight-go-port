package doc

import (
	"errors"
	"sort"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonparse"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const msgNoOperations = "delta payload must be an object with an operations array"

// extractBalancedJSONObject returns the first top-level {...} slice, ignoring trailing junk.
func extractBalancedJSONObject(text string) (string, bool) {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inString, escape := false, false
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inString {
			switch {
			case escape:
				escape = false
			case ch == '\\':
				escape = true
			case ch == '"':
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[start : i+1], true
			}
		}
	}
	return "", false
}

// operationsOf is the "operations" value of payload; a reply without it, or with any other
// top-level key, is refused.
func operationsOf(payload *pyjson.OrderedMap) (any, error) {
	var stray []string
	for k := range payload.All() {
		if k != "operations" {
			stray = append(stray, k)
		}
	}
	if stray != nil {
		sort.Strings(stray)
		return nil, pyval.ValueError("the reply has top-level key(s) " + pyval.ReprStrings(stray) + " beside operations; every " +
			"operation must be one more object inside the operations array, never keys next to it")
	}
	if v, ok := payload.Get("operations"); ok {
		return v, nil
	}
	return nil, pyval.ValueError(msgNoOperations)
}

func isTypeError(err error) bool {
	var pe *pyval.Exception
	return errors.As(err, &pe) && pe.Class == "TypeError"
}

// ParseDeltaOperationList parses a delta reply: text (JSON, possibly fenced or with prose around
// one object), a decoded object or array, or an already validated list. Errors are TypeError and
// ValueError as *pyval.Exception, *OperationsInvalidError, and the JSON parser's own errors
// (*pyjson.DecodeError and others).
func ParseDeltaOperationList(raw any) (*OperationList, error) {
	switch r := raw.(type) {
	case *OperationList:
		return r, nil
	case *pyjson.OrderedMap:
		ops, err := operationsOf(r)
		if err != nil {
			return nil, err
		}
		return validated(ops)
	case []any:
		return validated(r)
	case nil, string:
	default:
		return nil, &pyval.Exception{Class: "TypeError", Msg: "delta reply must be text, an object or an array, got " + pyval.TypeName(raw)}
	}
	s, _ := raw.(string)
	text := pyfmt.Strip(s)
	if text == "" {
		return nil, pyval.ValueError("the reply is empty; send an object with an operations array")
	}
	candidates := []string{text}
	if extracted, ok := extractBalancedJSONObject(text); ok && extracted != "" && extracted != text {
		candidates = append(candidates, extracted)
	}
	var lastErr error
	for _, c := range candidates {
		payload, err := jsonparse.Parse(c)
		if err != nil {
			var de *pyjson.DecodeError
			if errors.As(err, &de) {
				lastErr = err
				continue
			}
			return nil, err
		}
		if list, ok := payload.([]any); ok {
			m := pyjson.NewOrderedMap()
			m.Set("operations", list)
			payload = m
		}
		m, ok := payload.(*pyjson.OrderedMap)
		if !ok {
			lastErr = pyval.ValueError(msgNoOperations)
			continue
		}
		if _, has := m.Get("operations"); !has {
			lastErr = pyval.ValueError(msgNoOperations)
			continue
		}
		raw, err := operationsOf(m)
		if err != nil {
			return nil, err
		}
		ops, err := validateOperations(raw)
		if err != nil {
			if isTypeError(err) {
				lastErr = err
				continue
			}
			return nil, err
		}
		return &OperationList{Operations: ops}, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return &OperationList{Operations: []Op{}}, nil
}

func validated(raw any) (*OperationList, error) {
	ops, err := validateOperations(raw)
	if err != nil {
		return nil, err
	}
	return &OperationList{Operations: ops}, nil
}
