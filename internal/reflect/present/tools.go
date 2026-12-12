package present

import (
	"reflect"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// PromptContextMaxChars is how many code points of a memory's context a prompt carries.
const PromptContextMaxChars = 200

// PruneNulls drops the keys whose value is None or an empty string, list or object.
func PruneNulls(d *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range d.All() {
		if !emptyValue(v) {
			out.Set(k, v)
		}
	}
	return out
}

func emptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == ""
	case *pyjson.OrderedMap:
		return x == nil || x.Len() == 0
	case []byte:
		return false
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Slice && rv.Len() == 0
}

// DropUnreadFields returns d without the retrieval plumbing the reflect agent never reads (scores,
// chunk_id, document_id), its string context cut by TruncateContextForPrompt.
func DropUnreadFields(d *pyjson.OrderedMap) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range d.All() {
		switch k {
		case "scores", "chunk_id", "document_id":
		case "context":
			if s, ok := v.(string); ok {
				v = TruncateContextForPrompt(s)
			}
			out.Set(k, v)
		default:
			out.Set(k, v)
		}
	}
	return out
}

// TruncateContextForPrompt cuts context to PromptContextMaxChars code points, adding "..." when cut.
func TruncateContextForPrompt(context string) string {
	n, cut := 0, -1
	for i := 0; i < len(context); n++ {
		if n == PromptContextMaxChars {
			cut = i
			break
		}
		_, w := char(context, i)
		i += w
	}
	if cut < 0 {
		return context
	}
	return context[:cut] + "..."
}
