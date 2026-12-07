// Package apireq holds the request models of the API: models.gen.go is oapi-codegen v2.9.0 output
// (models only, nullable-type, so a field the client left out stays apart from an explicit null)
// for testdata/openapi/served.json, and defaults.gen.go fills the schema defaults (tools/bindgen).
// Validation and lax coercion happen before decoding, in internal/httpapi/binding.
package apireq

//go:generate go run github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0 -config oapi-codegen.yaml ../../../testdata/openapi/served.json

import "encoding/json"

// Defaulter is a request model with schema defaults.
type Defaulter interface{ ApplyDefaults() }

func setDefault(dst any, literal string) {
	if err := json.Unmarshal([]byte(literal), dst); err != nil {
		panic("apireq: default " + literal + ": " + err.Error())
	}
}
