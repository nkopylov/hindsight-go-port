package toolschema

import (
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// WithSchemaOnTurn is a tool turn's messages with its prompt-injected schema text at the end of
// the closing user message, so the prefix the next turn resends stays the same; nil outside a
// tool turn (schemaTurn false) or when the last message is not a user message with text.
func WithSchemaOnTurn(schemaTurn bool, messages []any, schemaMsg string) []any {
	if !schemaTurn || len(messages) == 0 {
		return nil
	}
	last, ok := messages[len(messages)-1].(*pyjson.OrderedMap)
	text, isText := get(last, "content").(string)
	if !ok || get(last, "role") != "user" || !isText {
		return nil
	}
	m := pyjson.NewOrderedMap()
	for k, v := range last.All() {
		m.Set(k, v)
	}
	m.Set("content", text+schemaMsg)
	out := slices.Clone(messages)
	out[len(out)-1] = m
	return out
}
