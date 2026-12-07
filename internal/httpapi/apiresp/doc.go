// Package apiresp holds the response models of the API and their JSON encoding.
//
// models.gen.go is written by tools/genresp from testdata/openapi/served.json: one struct per
// response schema, fields in the schema's property order (the model's field order), no omitempty,
// a nullable field as a pointer that encodes as null. Open rows (models with extra="allow") carry
// the keys the model does not declare in Extra, emitted after the declared fields in insertion
// order.
//
// Marshal writes the bytes FastAPI sends for a route with a response model (pydantic-core
// dump_json by alias): compact separators, non-ASCII unescaped, floats in pydantic's notation,
// NaN and infinities as null, datetime fields as PydanticTime. Use Marshal, not encoding/json:
// encoding/json escapes <, >, & and U+2028/U+2029.
//
// Exceptions that the generated types do not cover:
//   - BankConfigResponse: the model adds the deprecated knowledge_page_default_trigger key, see
//     AddDeprecatedPageTriggerKey.
//   - GET /graph: the route sends orjson.dumps of the engine's dict without the response model,
//     so its float and datetime notation is orjson's, not Marshal's.
//   - Routes without a response model (/health, /health/ready, /memories/{id},
//     /memories/{id}/history, /v1/bank-template-schema) are json.dumps(ensure_ascii=False,
//     separators=(",", ":")) of jsonable_encoder output: internal/pyjson, not this package.
package apiresp

//go:generate go run ../../../tools/genresp
