package llm

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/llm/toolschema"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// ReplyModel is a response model that validates a decoded reply into its model value.
type ReplyModel interface {
	Validate(v any) (any, error)
}

var containerErrors = map[string]bool{
	"list_type": true, "dict_type": true, "model_type": true, "model_attributes_type": true, "tuple_type": true,
}

// ValidateReply is m.Validate(data), after decoding each array or object field the model sent as a
// JSON string: a string the validation error says wanted an array or object is read as the rest
// of its parent object (giving back the siblings it swallowed), else as one value. data is never
// changed; the decoding works on a copy.
func ValidateReply(m ReplyModel, data any) (any, error) {
	copied := false
	for {
		v, err := m.Validate(data)
		var ve *pyerrors.ValidationError
		if err == nil || !errors.As(err, &ve) {
			return v, err
		}
		var wanted []pyerrors.LineError
		for _, e := range ve.Errors {
			if containerErrors[e.Type] {
				wanted = append(wanted, e)
			}
		}
		if len(wanted) == 0 {
			return v, err
		}
		if !copied {
			data, copied = toolschema.DeepCopy(data), true
		}
		var decoded []string
		for _, e := range wanted {
			if decodeStringified(data, e.Loc) {
				parts := make([]string, len(e.Loc))
				for i, p := range e.Loc {
					parts[i] = fmt.Sprint(p)
				}
				decoded = append(decoded, strings.Join(parts, "."))
			}
		}
		if len(decoded) == 0 {
			return v, err
		}
		name := ""
		if f, ok := m.(ResponseFormat); ok {
			name = f.FormatName()
		}
		slog.Info(fmt.Sprintf("[%s] decoded field(s) the model sent as a JSON string: %s", name, strings.Join(decoded, ", ")))
	}
}

func locIndex(step any) (int, bool) {
	switch x := step.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	}
	return 0, false
}

// child is parent[step] for a JSON object and a string step or a JSON array and an int step.
func child(parent, step any) (any, bool) {
	switch p := parent.(type) {
	case *pyjson.OrderedMap:
		if k, ok := step.(string); ok {
			return p.Get(k)
		}
	case []any:
		if i, ok := locIndex(step); ok {
			if i < 0 {
				i += len(p)
			}
			if i >= 0 && i < len(p) {
				return p[i], true
			}
		}
	}
	return nil, false
}

// decodeStringified decodes, in place, the string loc points at; true when it changed data.
func decodeStringified(data any, loc []any) bool {
	if len(loc) == 0 {
		return false
	}
	parent := data
	for _, step := range loc[:len(loc)-1] {
		var ok bool
		if parent, ok = child(parent, step); !ok {
			return false
		}
	}
	key := loc[len(loc)-1]
	value, ok := child(parent, key)
	if !ok {
		return false
	}
	s, ok := value.(string)
	if !ok {
		return false
	}
	s = pyfmt.Strip(s)
	if obj, ok := parent.(*pyjson.OrderedMap); ok {
		name := key.(string)
		quoted, err := pyjson.Dumps(name, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return false
		}
		if v, err := rawDecode("{" + quoted + ": " + s); err == nil {
			rest := v.(*pyjson.OrderedMap)
			x, _ := rest.Get(name)
			obj.Set(name, x)
			for sibling, x := range rest.All() {
				if _, ok := obj.Get(sibling); !ok {
					obj.Set(sibling, x)
				}
			}
			return true
		}
	}
	v, err := rawDecode(s)
	if err != nil {
		return false
	}
	switch v.(type) {
	case *pyjson.OrderedMap, []any:
	default:
		return false
	}
	switch p := parent.(type) {
	case *pyjson.OrderedMap:
		p.Set(key.(string), v)
	case []any:
		i, _ := locIndex(key)
		if i < 0 {
			i += len(p)
		}
		p[i] = v
	}
	return true
}

// rawDecode is json.JSONDecoder().raw_decode(text)[0] for a text that does not start with
// whitespace: the first JSON value, whatever trails it ignored.
func rawDecode(text string) (any, error) {
	v, err := pyjson.LoadsString(text)
	var de *pyjson.DecodeError
	if errors.As(err, &de) && de.Msg == "Extra data" {
		return pyjson.LoadsString(string([]rune(text)[:de.Pos]))
	}
	return v, err
}
