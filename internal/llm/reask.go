package llm

import (
	"fmt"
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// ModelJSONer is a validated model whose reply text is its compact model JSON.
type ModelJSONer interface{ ModelDumpJSON() string }

// ReplyText renders a refused reply the way a re-ask quotes it: model JSON for a model, json.dumps
// (ensure_ascii=False, default=str) for an object or list, str() otherwise, "" for nil.
func ReplyText(reply any) (string, error) {
	switch r := reply.(type) {
	case nil:
		return "", nil
	case string:
		return r, nil
	case ModelJSONer:
		return r.ModelDumpJSON(), nil
	case *pyjson.OrderedMap, []any:
		return pyjson.Dumps(r, pyjson.Options{DefaultStr: true})
	case bool, int, int64, float64, *big.Int:
		return pyfmt.Repr(r)
	}
	return "", fmt.Errorf("llm: cannot render a %T reply", reply)
}

// ReaskMessages is messages plus the refused reply as an assistant turn and the correction as a
// user turn; the original request stays a byte-identical prefix.
func ReaskMessages(messages []Message, reply any, correction string) ([]Message, error) {
	text, err := ReplyText(reply)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(messages)+2)
	out = append(out, messages...)
	return append(out, Message{Role: "assistant", Content: text}, Message{Role: "user", Content: correction}), nil
}
