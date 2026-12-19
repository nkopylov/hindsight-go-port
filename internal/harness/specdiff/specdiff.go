// Package specdiff checks the route table and the answers observed by httpdiff against the served
// OpenAPI snapshot (plan phase 1 G1.5). It works on observations: the Go route registry is generated
// from the same app.routes as the spec, so comparing the two would prove nothing.
package specdiff

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// Statuses are the values of the routes.tsv status column.
var Statuses = []string{"implemented", "stub-501", "flag-off", "deferred-404", "gone-410", "partial"}

// ErrmapCodes are the statuses a handler may answer outside the declared responses: the error
// mapping and the HTTPExceptions of the handlers.
var ErrmapCodes = []int{400, 401, 403, 404, 409, 410, 499, 500, 503}

// OpenRows are the models with extra="allow": the published schema does not say so, and their
// key set is open.
var OpenRows = []string{
	"DocumentListItem", "EntityGraphEdge", "EntityGraphEdgeData", "EntityGraphNode", "EntityGraphNodeData",
	"MemoryGraphEdge", "MemoryGraphEdgeData", "MemoryGraphNode", "MemoryGraphNodeData", "MemoryGraphTableRow",
	"MemoryUnitListItem", "MemoryUnitResponse", "MemoryUnitSourceMemory",
}

// hiddenRoutes are served but not in the spec.
var hiddenRoutes = []string{"GET /openapi.json", "GET /docs", "GET /docs/oauth2-redirect", "GET /redoc", "GET /v1/version"}

// Route is one row of docs/routes.tsv.
type Route struct {
	Methods  []string
	Path     string
	InSchema bool
	Status   string
	Line     int
}

// LoadRoutes reads docs/routes.tsv.
func LoadRoutes(path string) ([]Route, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	var out []Route
	var col map[string]int
	for n := 1; sc.Scan(); n++ {
		f := strings.Split(sc.Text(), "\t")
		if col == nil {
			col = map[string]int{}
			for i, h := range f {
				col[h] = i
			}
			for _, h := range []string{"method", "path", "in_schema", "status"} {
				if _, ok := col[h]; !ok {
					return nil, fmt.Errorf("%s: no %s column", path, h)
				}
			}
			continue
		}
		if len(f) != len(col) {
			return nil, fmt.Errorf("%s:%d: %d fields, header has %d", path, n, len(f), len(col))
		}
		r := Route{Path: f[col["path"]], InSchema: f[col["in_schema"]] == "true", Status: f[col["status"]], Line: n}
		for m := range strings.SplitSeq(f[col["method"]], ",") {
			r.Methods = append(r.Methods, strings.TrimSpace(m))
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

// SpecPath is the spec's spelling of a route path: converters dropped.
func SpecPath(p string) string { return strings.ReplaceAll(p, ":path}", "}") }

// Spec is the served OpenAPI document.
type Spec struct {
	doc     map[string]any
	ops     map[string]map[string]any // "METHOD /path" -> operation
	schemas map[string]*jsonschema.Schema
	keys    []string // sorted op keys
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// LoadSpec reads and compiles the response schemas of the spec.
func LoadSpec(path string) (*Spec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := &Spec{ops: map[string]map[string]any{}, schemas: map[string]*jsonschema.Schema{}}
	if err := json.Unmarshal(b, &s.doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	paths, _ := s.doc["paths"].(map[string]any)
	resp := map[string]any{}
	for p, item := range paths {
		pi, _ := item.(map[string]any)
		for _, m := range methods {
			op, ok := pi[m].(map[string]any)
			if !ok {
				continue
			}
			key := strings.ToUpper(m) + " " + p
			s.ops[key] = op
			s.keys = append(s.keys, key)
			rs, _ := op["responses"].(map[string]any)
			for code, r := range rs {
				if sch := jsonSchemaOf(r); sch != nil {
					resp[schemaKey(key, code)] = sch
				}
			}
		}
	}
	slices.Sort(s.keys)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	dm := doc.(map[string]any)
	refs := map[string]any{}
	names := make([]string, 0, len(resp))
	for k := range resp {
		names = append(names, k)
	}
	slices.Sort(names)
	ptr := map[string]string{}
	for i, k := range names {
		r := "r" + strconv.Itoa(i)
		ptr[k] = r
		re, err := jsonschema.UnmarshalJSON(bytes.NewReader(mustJSON(resp[k])))
		if err != nil {
			return nil, err
		}
		refs[r] = re
	}
	dm["x-hs-responses"] = refs
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	if err := c.AddResource("spec.json", dm); err != nil {
		return nil, err
	}
	for _, k := range names {
		sch, err := c.Compile("spec.json#/x-hs-responses/" + ptr[k])
		if err != nil {
			return nil, fmt.Errorf("compile %s: %w", k, err)
		}
		s.schemas[k] = sch
	}
	return s, nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func schemaKey(op, code string) string { return op + " " + code }

// jsonSchemaOf returns the application/json schema of a response object, nil when there is none
// or it is the empty schema.
func jsonSchemaOf(r any) map[string]any {
	rm, _ := r.(map[string]any)
	content, _ := rm["content"].(map[string]any)
	aj, _ := content["application/json"].(map[string]any)
	sch, _ := aj["schema"].(map[string]any)
	if len(sch) == 0 {
		return nil
	}
	return sch
}

// Completeness checks that every spec operation has a routes.tsv row with a known status and that
// every in-schema row is a spec operation.
func Completeness(s *Spec, routes []Route) []string {
	var v []string
	inTSV := map[string]Route{}
	for _, r := range routes {
		if !slices.Contains(Statuses, r.Status) {
			v = append(v, fmt.Sprintf("routes.tsv:%d %s: status %q not in %v", r.Line, r.Path, r.Status, Statuses))
		}
		for _, m := range r.Methods {
			if m == "HEAD" {
				continue
			}
			key := m + " " + SpecPath(r.Path)
			_, inSpec := s.ops[key]
			switch {
			case r.InSchema && !inSpec:
				v = append(v, fmt.Sprintf("routes.tsv:%d %s: in_schema=true but not in the spec", r.Line, key))
			case !r.InSchema && inSpec:
				v = append(v, fmt.Sprintf("routes.tsv:%d %s: in the spec but in_schema=false", r.Line, key))
			case !r.InSchema && !slices.Contains(hiddenRoutes, key):
				v = append(v, fmt.Sprintf("routes.tsv:%d %s: hidden route not in %v", r.Line, key, hiddenRoutes))
			}
			inTSV[key] = r
		}
	}
	for _, k := range s.keys {
		if _, ok := inTSV[k]; !ok {
			v = append(v, fmt.Sprintf("spec %s: no routes.tsv row", k))
		}
	}
	for _, h := range hiddenRoutes {
		if _, ok := inTSV[h]; !ok {
			v = append(v, fmt.Sprintf("hidden route %s: no routes.tsv row", h))
		}
	}
	return v
}

// LoadObservations reads observations.jsonl written by httpdiff.
func LoadObservations(path string) ([]*httpdiff.Observation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []*httpdiff.Observation
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 256<<20)
	for n := 1; sc.Scan(); n++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		o := &httpdiff.Observation{}
		if err := json.Unmarshal(sc.Bytes(), o); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, n, err)
		}
		out = append(out, o)
	}
	return out, sc.Err()
}

// Stats counts what CheckObservations looked at.
type Stats struct {
	Observations int `json:"observations"`
	Checked      int `json:"checked"`
	Unrouted     int `json:"unrouted"`
	Operations   int `json:"operations"`
	Validated    int `json:"bodies_validated"`
}

// match finds the first route whose path and method match (Starlette order, decoded path).
func match(routes []Route, method, rawPath string) *Route {
	p, err := url.PathUnescape(rawPath)
	if err != nil {
		p = rawPath
	}
	for i := range routes {
		r := &routes[i]
		if !httpdiff.MatchPath(r.Path, p) {
			continue
		}
		if slices.Contains(r.Methods, method) || method == "HEAD" && slices.Contains(r.Methods, "GET") {
			return r
		}
	}
	return nil
}

// CheckObservations checks the observed answers of the routes whose status is in check (nil: all
// in-schema routes): status codes, response bodies against the schema and their key sets, and the
// query parameters accepted, rejected and reported as ignored.
func CheckObservations(s *Spec, routes []Route, obs []*httpdiff.Observation, check []string) ([]string, Stats) {
	var v []string
	st := Stats{Observations: len(obs)}
	ops := map[string]bool{}
	for _, o := range obs {
		r := match(routes, o.Method, o.Path)
		if r == nil || !r.InSchema {
			st.Unrouted++
			continue
		}
		if check != nil && !slices.Contains(check, r.Status) {
			continue
		}
		method := o.Method
		if method == "HEAD" {
			method = "GET"
		}
		key := method + " " + SpecPath(r.Path)
		op := s.ops[key]
		st.Checked++
		ops[key] = true
		where := fmt.Sprintf("%s side %s (%s) %s %s -> %d", o.ID, o.Side, o.Kind, o.Method, o.Path, o.Status)
		v = append(v, s.checkStatus(where, op, o)...)
		vs, validated := s.checkBody(where, key, o)
		v = append(v, vs...)
		if validated {
			st.Validated++
		}
		v = append(v, checkParams(where, op, o)...)
	}
	st.Operations = len(ops)
	return v, st
}

func (s *Spec) checkStatus(where string, op map[string]any, o *httpdiff.Observation) []string {
	rs, _ := op["responses"].(map[string]any)
	if _, ok := rs[strconv.Itoa(o.Status)]; ok || o.Status == 422 || slices.Contains(ErrmapCodes, o.Status) {
		return nil
	}
	declared := make([]string, 0, len(rs))
	for c := range rs {
		declared = append(declared, c)
	}
	slices.Sort(declared)
	return []string{fmt.Sprintf("%s: status not declared %v and not 422 or an errmap code", where, declared)}
}

func (s *Spec) checkBody(where, key string, o *httpdiff.Observation) ([]string, bool) {
	if o.Status >= 500 {
		return nil, false
	}
	if o.Status == 422 {
		// A route's own HTTPException(422, "...") is not the declared validation document.
		var body struct{ Detail any }
		if json.Unmarshal(o.Body, &body) == nil {
			if _, ok := body.Detail.(string); ok {
				return nil, false
			}
		}
	}
	sch, declared := s.schemas[schemaKey(key, strconv.Itoa(o.Status))]
	if !declared {
		if o.Status >= 400 && o.Status != 422 {
			var body map[string]any
			if o.Body == nil || json.Unmarshal(o.Body, &body) != nil {
				return []string{fmt.Sprintf("%s: error body is not a JSON object", where)}, false
			}
			if _, ok := body["detail"]; !ok {
				return []string{fmt.Sprintf("%s: error body has no detail", where)}, false
			}
		}
		return nil, false
	}
	if o.Body == nil {
		return []string{fmt.Sprintf("%s: declared JSON response, body is not JSON", where)}, false
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(o.Body))
	if err != nil {
		return []string{fmt.Sprintf("%s: body: %v", where, err)}, false
	}
	var v []string
	if err := sch.Validate(inst); err != nil {
		v = append(v, fmt.Sprintf("%s: schema: %s", where, strings.ReplaceAll(err.Error(), "\n", " | ")))
	}
	if o.Status == 422 {
		// FastAPI writes validation errors itself: optional keys such as ctx come and go.
		return v, true
	}
	rs := s.ops[key]["responses"].(map[string]any)
	raw := jsonSchemaOf(rs[strconv.Itoa(o.Status)])
	var plain any
	_ = json.Unmarshal(o.Body, &plain)
	kc := &keyCheck{doc: s.doc}
	kc.check(raw, plain, "$", 0)
	for _, d := range kc.diffs {
		v = append(v, fmt.Sprintf("%s: %s", where, d))
	}
	return v, true
}

func checkParams(where string, op map[string]any, o *httpdiff.Observation) []string {
	declared := map[string]bool{}
	ps, _ := op["parameters"].([]any)
	for _, p := range ps {
		pm, _ := p.(map[string]any)
		if pm["in"] == "query" {
			declared[fmt.Sprint(pm["name"])] = true
		}
	}
	ignored := map[string]bool{}
	if h := o.Headers["x-ignored-params"]; h != "" {
		for n := range strings.SplitSeq(h, ",") {
			ignored[strings.TrimSpace(n)] = true
		}
	}
	rejected := map[string]bool{}
	if o.Status == 422 {
		var body struct {
			Detail []struct {
				Loc []any `json:"loc"`
			} `json:"detail"`
		}
		if json.Unmarshal(o.Body, &body) == nil {
			for _, d := range body.Detail {
				if len(d.Loc) >= 2 && d.Loc[0] == "query" {
					rejected[fmt.Sprint(d.Loc[1])] = true
				}
			}
		}
	}
	var v []string
	seen := map[string]bool{}
	for _, q := range o.Query {
		if seen[q] {
			continue
		}
		seen[q] = true
		switch {
		case ignored[q] && declared[q]:
			v = append(v, fmt.Sprintf("%s: declared query parameter %q reported in x-ignored-params", where, q))
		case !ignored[q] && !declared[q] && !rejected[q] && o.Status < 400:
			v = append(v, fmt.Sprintf("%s: undeclared query parameter %q accepted without x-ignored-params", where, q))
		}
	}
	return v
}

// keyCheck compares the keys of every object in a body with the properties of its schema.
type keyCheck struct {
	doc   map[string]any
	diffs []string
}

func (k *keyCheck) resolve(sch map[string]any) (map[string]any, string) {
	name := ""
	for range 32 {
		ref, ok := sch["$ref"].(string)
		if !ok {
			return sch, name
		}
		name = strings.TrimPrefix(ref, "#/components/schemas/")
		comps, _ := k.doc["components"].(map[string]any)
		schemas, _ := comps["schemas"].(map[string]any)
		next, ok := schemas[name].(map[string]any)
		if !ok {
			return nil, name
		}
		sch = next
	}
	return sch, name
}

func typeOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	}
	return "number"
}

func admits(sch map[string]any, t string) bool {
	switch st := sch["type"].(type) {
	case string:
		return st == t || st == "integer" && t == "number"
	case []any:
		for _, x := range st {
			if x == t || x == "integer" && t == "number" {
				return true
			}
		}
		return false
	}
	if t == "object" {
		_, ok := sch["properties"]
		return ok
	}
	return true
}

func (k *keyCheck) check(sch map[string]any, v any, at string, depth int) {
	if sch == nil || depth > 64 {
		return
	}
	sch, name := k.resolve(sch)
	if sch == nil {
		return
	}
	for _, comb := range []string{"anyOf", "oneOf"} {
		alts, ok := sch[comb].([]any)
		if !ok {
			continue
		}
		var cands []map[string]any
		for _, a := range alts {
			am, _ := a.(map[string]any)
			if r, _ := k.resolve(am); r != nil && admits(r, typeOf(v)) {
				cands = append(cands, am)
			}
		}
		var first []string
		for i, c := range cands {
			sub := &keyCheck{doc: k.doc}
			sub.check(c, v, at, depth+1)
			if len(sub.diffs) == 0 {
				return
			}
			if i == 0 {
				first = sub.diffs
			}
		}
		k.diffs = append(k.diffs, first...)
		return
	}
	if all, ok := sch["allOf"].([]any); ok && len(all) == 1 {
		am, _ := all[0].(map[string]any)
		k.check(am, v, at, depth+1)
		return
	}
	switch x := v.(type) {
	case map[string]any:
		props, hasProps := sch["properties"].(map[string]any)
		if hasProps && !slices.Contains(OpenRows, name) && sch["additionalProperties"] != true {
			for _, key := range sortedKeys(x) {
				if _, ok := props[key]; !ok {
					k.diffs = append(k.diffs, fmt.Sprintf("%s: key %q not in the schema%s", at, key, ofName(name)))
				}
			}
			for _, key := range sortedKeys(props) {
				if _, ok := x[key]; !ok {
					k.diffs = append(k.diffs, fmt.Sprintf("%s: schema property %q missing%s", at, key, ofName(name)))
				}
			}
		}
		for _, key := range sortedKeys(x) {
			if ps, ok := props[key].(map[string]any); ok {
				k.check(ps, x[key], at+"."+key, depth+1)
			} else if ap, ok := sch["additionalProperties"].(map[string]any); ok {
				k.check(ap, x[key], at+"."+key, depth+1)
			}
		}
	case []any:
		if items, ok := sch["items"].(map[string]any); ok {
			for i, e := range x {
				k.check(items, e, at+"["+strconv.Itoa(i)+"]", depth+1)
			}
		}
	}
}

func ofName(n string) string {
	if n == "" {
		return ""
	}
	return " (" + n + ")"
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}
