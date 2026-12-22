package llm

import (
	"regexp"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var dataURI = regexp.MustCompile(`(?s)^data:([\p{L}\p{N}_.+-]+/[\p{L}\p{N}_.+-]+);base64,(.*)$`)

// ParseDataURI splits a base64 data URI into its media type and base64 text.
func ParseDataURI(uri string) (media, data string, ok bool) {
	m := dataURI.FindStringSubmatch(uri)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// Object is a JSON object of alternating keys and values.
func Object(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}
