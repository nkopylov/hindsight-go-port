package drivertest

import (
	"encoding/json"
)

// Step statuses of a driver response.
const (
	StatusOK             = "ok"
	StatusError          = "error"
	StatusNotImplemented = "not_implemented"
)

// Ready is the driver's first line, written once the engine is up.
type Ready struct {
	Ready bool   `json:"ready"`
	Impl  string `json:"impl,omitempty"`
	Error string `json:"error,omitempty"`
}

// Request is one step as hsrun sends it: $var tags already substituted.
type Request struct {
	Step  string         `json:"step"`
	Op    string         `json:"op"`
	Args  map[string]any `json:"args,omitempty"`
	Tx    bool           `json:"tx,omitempty"`
	Calls []Call         `json:"calls,omitempty"`
}

// Response is the driver's answer to one Request.
type Response struct {
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result,omitempty"`
	ErrorClass string          `json:"error_class,omitempty"`
	ErrorMsg   string          `json:"error_msg,omitempty"`
}
