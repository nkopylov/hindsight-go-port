package jsonschema

import "github.com/nkopylov/hindsight-go-port/internal/pyjson"

// RetainModelSchema is the extraction response model's model_json_schema(): the non-strict schema
// with its numeric bounds kept.
func RetainModelSchema(c RetainConfig) (*pyjson.OrderedMap, error) {
	m, err := retainModel(c)
	if err != nil {
		return nil, err
	}
	return generate(m, false), nil
}
