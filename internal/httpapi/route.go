// Package httpapi holds the route registry of the reference app (routes.gen.go, written by
// tools/routesgen) and the types it is made of.
package httpapi

// Route is one entry of the reference app's routes, in matching order.
type Route struct {
	Index int
	// Kind is the reference route class: Route (docs), APIRoute (knowledge banks), UnknownParamsRoute.
	Kind        string
	Name        string
	OperationID string
	// Methods is the route's method set in the order its Allow header lists them.
	Methods []string
	Allow   string
	// Path is the declared path with convertors ("{document_id:path}"); Template drops them.
	Path     string
	Template string
	// Regex is the reference router's compiled pattern, kept to check the Go compilation.
	Regex          string
	InSchema       bool
	StatusCode     int
	ResponseModel  string
	BodyModel      string
	Query          []string
	PathParams     []string
	Body           []string
	HasBodyModel   bool
	ReportsUnknown bool
	Admission      string
	Precheck       string
	Phase          string
	// Status is one of implemented, partial, stub-501, flag-off, deferred-404, gone-410.
	Status string
}
