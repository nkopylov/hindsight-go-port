// Package g4 builds the error-shape suite G4 (research note 01 §8) for one route from its binding
// spec: unknown query and body names, malformed and mistyped bodies, wrong-typed, out-of-range and
// repeated query values, missing required fields, and the routing variants (trailing slash, wrong
// method, encoded slash, unknown bank). tools/g4capture records the reference's answers to it.
package g4

import (
	"encoding/base64"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Bank is the fixture bank every case addresses unless it tests an unknown one.
const Bank = "g4bank"

// UUID fills uuid-like path parameters.
const UUID = "00000000-0000-4000-8000-000000000001"

// Case is one request of the suite. Path is the request-target path as sent (percent-encoded).
type Case struct {
	Name    string      `json:"name"`
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	Query   string      `json:"query,omitempty"`
	Headers [][2]string `json:"headers,omitempty"`
	Body    *string     `json:"body,omitempty"`
	BodyB64 string      `json:"body_b64,omitempty"`
	// Routing marks a case decided by the router, not by binding.
	Routing bool `json:"routing,omitempty"`
}

// BodyBytes is the request body.
func (c *Case) BodyBytes() []byte {
	if c.BodyB64 != "" {
		b, _ := base64.StdEncoding.DecodeString(c.BodyB64)
		return b
	}
	if c.Body != nil {
		return []byte(*c.Body)
	}
	return nil
}

var paramRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)(:[a-z]+)?\}`)

var pathValues = map[string]string{"bank_id": Bank, "document_id": "g4doc", "chunk_id": "g4chunk", "alias": "g4alias",
	"key": "banks/" + Bank + "/x.zip", "memory_id": UUID, "entity_id": UUID, "operation_id": UUID, "log_id": UUID}

// FillPath substitutes path parameters; over overrides values by name (already encoded).
func FillPath(path string, over map[string]string) string {
	return paramRE.ReplaceAllStringFunc(path, func(m string) string {
		name := paramRE.FindStringSubmatch(m)[1]
		if v, ok := over[name]; ok {
			return v
		}
		if v, ok := pathValues[name]; ok {
			return url.PathEscape(v)
		}
		return "x"
	})
}

func str(s string) *string { return &s }

func dumps(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{})
	if err != nil {
		panic(err)
	}
	return s
}

var jsonCT = [2]string{"Content-Type", "application/json"}

// PhaseRoutes are the routes phase 1 answers itself (implemented, partial, flag-off, gone-410) that
// FastAPI binds; the docs routes have nothing to bind.
func PhaseRoutes() []httpapi.Route {
	var out []httpapi.Route
	for _, r := range httpapi.Routes {
		switch r.Status {
		case "implemented", "partial", "flag-off", "gone-410":
			if r.Kind != "Route" {
				out = append(out, r)
			}
		}
	}
	return out
}

type queryParam struct {
	name     string
	sequence bool
	schema   *binding.Schema
	required bool
}

func flatten(d *binding.Dependant, in string) []*binding.Param {
	var out []*binding.Param
	for _, s := range d.Deps {
		out = append(out, flatten(s, in)...)
	}
	for _, p := range d.Params {
		if p.In == in {
			out = append(out, p)
		}
	}
	return out
}

func queryParams(rs *binding.RouteSpec) []queryParam {
	var out []queryParam
	seen := map[string]bool{}
	for _, p := range flatten(rs.Dependant, "query") {
		key := p.Aliases[0][1]
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, queryParam{name: key, sequence: p.Sequence, schema: p.Schema, required: p.Required})
	}
	return out
}

func encodeQuery(pairs [][2]string) string {
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = url.QueryEscape(p[0]) + "=" + url.QueryEscape(p[1])
	}
	return strings.Join(parts, "&")
}

// Cases is the suite for one route.
func Cases(route httpapi.Route, rs *binding.RouteSpec) []Case {
	method := route.Methods[0]
	path := FillPath(route.Path, nil)
	qps := queryParams(rs)
	var baseQuery [][2]string
	for _, q := range qps {
		if q.required {
			baseQuery = append(baseQuery, [2]string{q.name, QueryValid(q.schema)})
		}
	}
	body, bodyKind := baseBody(rs)
	mk := func(name string) Case {
		c := Case{Name: name, Method: method, Path: path, Query: encodeQuery(baseQuery)}
		switch bodyKind {
		case "json":
			c.Body, c.Headers = str(body), [][2]string{jsonCT}
		case "form":
			c.Body, c.Headers = str(body), [][2]string{{"Content-Type", "multipart/form-data; boundary=g4b"}}
		}
		return c
	}
	var out []Case
	add := func(c Case) { out = append(out, c) }

	add(mk("valid"))
	c := mk("unknown-query")
	c.Query = strings.Trim(c.Query+"&zz_unknown=1&zz_unknown=2&zz_other", "&")
	add(c)

	for _, q := range qps {
		for _, v := range queryVariants(q) {
			c := mk("query:" + q.name + "=" + v.label)
			pairs := slices.Clone(baseQuery)
			pairs = slices.DeleteFunc(pairs, func(p [2]string) bool { return p[0] == q.name })
			for _, val := range v.values {
				pairs = append(pairs, [2]string{q.name, val})
			}
			c.Query = encodeQuery(pairs)
			add(c)
		}
	}
	var allBad [][2]string
	for _, q := range qps {
		if vs := queryVariants(q); len(vs) > 0 && vs[0].bad {
			for _, val := range vs[0].values {
				allBad = append(allBad, [2]string{q.name, val})
			}
		}
	}
	if len(allBad) > 1 {
		c := mk("query:all-invalid")
		c.Query = encodeQuery(allBad)
		add(c)
	}
	if hasQuery(qps, "tags") && hasQuery(qps, "tag_groups") {
		c := mk("query:tags+tag_groups")
		c.Query = encodeQuery([][2]string{{"tags", "a"}, {"tag_groups", `[{"tags":["a"]}]`}})
		add(c)
	}

	switch bodyKind {
	case "json":
		out = append(out, jsonBodyCases(mk, rs)...)
	case "form":
		for _, v := range []struct{ name, ct, body string }{
			{"form:no-body", "", ""},
			{"form:urlencoded-str", "application/x-www-form-urlencoded", "file=zz&a=1"},
			{"form:json", "application/json", `{"file": "x"}`},
			{"form:multipart-no-file", "multipart/form-data; boundary=g4b", "--g4b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--g4b--\r\n"},
			{"form:multipart-no-boundary", "multipart/form-data", "x"},
			{"form:multipart-truncated", "multipart/form-data; boundary=g4b", "--g4b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x.zip\"\r\n\r\nPK"},
			{"form:multipart-garbage", "multipart/form-data; boundary=g4b", "not multipart at all"},
			{"form:multipart-no-disposition", "multipart/form-data; boundary=g4b", "--g4b\r\nContent-Type: text/plain\r\n\r\n1\r\n--g4b--\r\n"},
			{"form:multipart-file-as-field", "multipart/form-data; boundary=g4b", "--g4b\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nzz\r\n--g4b--\r\n"},
			{"form:multipart-quoted-boundary", "multipart/form-data; boundary=\"g4b\"", "\r\n--g4b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"C:\\\\x\\\\y.zip\"\r\n\r\nPK\r\n--g4b  \r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--g4b--\r\nepilogue"},
			{"form:multipart-bad-header", "multipart/form-data; boundary=g4b", "--g4b\r\nBad Header: x\r\n\r\n1\r\n--g4b--\r\n"},
			{"form:multipart-empty", "multipart/form-data; boundary=g4b", "--g4b--\r\n"},
			{"form:urlencoded-many", "application/x-www-form-urlencoded", "a&&b=1&=c&file"},
		} {
			c := mk(v.name)
			c.Headers, c.Body = nil, nil
			if v.ct != "" {
				c.Headers = [][2]string{{"Content-Type", v.ct}}
			}
			if v.body != "" {
				c.Body = str(v.body)
			}
			add(c)
		}
	}

	for _, pp := range rs.PathParams {
		for _, v := range pathVariants(route.Path, pp) {
			c := mk("path:" + pp + "=" + v.label)
			c.Path = FillPath(route.Path, map[string]string{pp: v.value})
			add(c)
		}
	}

	c = mk("routing:trailing-slash")
	c.Path, c.Routing = path+"/", true
	add(c)
	taken := map[string]bool{}
	for _, r := range httpapi.Routes {
		if r.Path == route.Path {
			for _, m := range r.Methods {
				taken[m] = true
			}
		}
	}
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		if !taken[m] {
			c = mk("routing:wrong-method")
			c.Method, c.Routing = m, true
			add(c)
			break
		}
	}
	return out
}

func hasQuery(qps []queryParam, name string) bool {
	return slices.ContainsFunc(qps, func(q queryParam) bool { return q.name == name })
}

type pathVariant struct{ label, value string }

func pathVariants(path, name string) []pathVariant {
	var out []pathVariant
	switch name {
	case "bank_id":
		out = append(out, pathVariant{"missing-bank", "g4-missing"}, pathVariant{"encoded-slash", "a%2Fb"})
	case "operation_id", "memory_id", "entity_id", "log_id":
		out = append(out, pathVariant{"not-uuid", "not-a-uuid"})
	}
	if strings.Contains(path, "{"+name+":path}") {
		out = append(out, pathVariant{"with-slash", "a/b"}, pathVariant{"encoded-slash", "a%2Fb"})
	}
	return out
}

type queryVariant struct {
	label  string
	values []string
	bad    bool
}

func unwrap(s *binding.Schema) *binding.Schema {
	for s != nil {
		switch s.Type {
		case "default", "nullable", "function-after", "function-before":
			s = s.Schema
			continue
		}
		return s
	}
	return s
}

func nullable(s *binding.Schema) bool {
	for s != nil {
		switch s.Type {
		case "nullable":
			return true
		case "default", "function-after", "function-before":
			s = s.Schema
			continue
		}
		return false
	}
	return false
}

func limit(raw []byte) (*big.Int, bool) {
	if raw == nil {
		return nil, false
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, false
	}
	switch x := v.(type) {
	case int64:
		return big.NewInt(x), true
	case *big.Int:
		return x, true
	}
	return nil, false
}

func trimCap(s *binding.Schema) (int64, bool) {
	for s != nil {
		if s.Function != nil && s.Function.Cap != nil {
			return *s.Function.Cap, true
		}
		s = s.Schema
	}
	return 0, false
}

func queryVariants(q queryParam) []queryVariant {
	s := unwrap(q.schema)
	if s == nil {
		return nil
	}
	if q.sequence {
		return []queryVariant{{label: "repeated", values: []string{"a", "b"}}, {label: "empty", values: []string{""}}}
	}
	var out []queryVariant
	switch s.Type {
	case "int":
		out = append(out, queryVariant{label: "not-int", values: []string{"abc"}, bad: true},
			queryVariant{label: "float", values: []string{"1.5"}}, queryVariant{label: "float-zero", values: []string{"5.0"}},
			queryVariant{label: "spaces", values: []string{" 7 "}}, queryVariant{label: "empty", values: []string{""}},
			queryVariant{label: "huge", values: []string{"99999999999999999999999"}},
			queryVariant{label: "repeated", values: []string{"abc", "3"}})
		if ge, ok := limit(s.Ge); ok {
			out = append(out, queryVariant{label: "below-ge", values: []string{new(big.Int).Sub(ge, big.NewInt(1)).String()}})
		}
		if le, ok := limit(s.Le); ok {
			out = append(out, queryVariant{label: "above-le", values: []string{new(big.Int).Add(le, big.NewInt(1)).String()}})
		}
		if c, ok := trimCap(q.schema); ok {
			out = append(out, queryVariant{label: "above-cap", values: []string{fmt.Sprint(c * 100)}})
		}
	case "bool":
		out = append(out, queryVariant{label: "not-bool", values: []string{"maybe"}, bad: true},
			queryVariant{label: "yes", values: []string{"YES"}}, queryVariant{label: "zero", values: []string{"0"}},
			queryVariant{label: "two", values: []string{"2"}}, queryVariant{label: "empty", values: []string{""}})
	case "literal", "enum":
		out = append(out, queryVariant{label: "bogus", values: []string{"bogus"}, bad: true},
			queryVariant{label: "empty", values: []string{""}}, queryVariant{label: "upper", values: []string{strings.ToUpper(QueryValid(s))}})
	case "str":
		switch {
		case strings.HasSuffix(q.name, "_date") || q.name == "before" || q.name == "after":
			for _, d := range []string{"2024-13-01", "2024-01-01", "2024-01-01T00:00:00Z", "2024-01-01T00:00:00+02:00", "yesterday"} {
				out = append(out, queryVariant{label: "date-" + d, values: []string{d}})
			}
		case q.name == "tag_groups":
			out = append(out, queryVariant{label: "json", values: []string{`[{"tags":["a"]}]`}},
				queryVariant{label: "invalid", values: []string{`[{"x":1}]`}}, queryVariant{label: "not-json", values: []string{"{"}})
		default:
			out = append(out, queryVariant{label: "empty", values: []string{""}}, queryVariant{label: "unicode", values: []string{"Привет 🧠"}})
		}
	}
	return out
}

// QueryValid is a query value the schema accepts.
func QueryValid(s *binding.Schema) string {
	v := Valid(s)
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(v)
}

// Valid is a JSON value the schema accepts.
func Valid(s *binding.Schema) any {
	switch s.Type {
	case "default", "function-after", "function-before", "definitions":
		return Valid(s.Schema)
	case "nullable":
		return Valid(s.Schema)
	case "str", "any":
		return "g4"
	case "int":
		if ge, ok := limit(s.Ge); ok {
			return ge.Int64()
		}
		if gt, ok := limit(s.Gt); ok {
			return gt.Int64() + 1
		}
		return int64(1)
	case "float":
		return 1.5
	case "bool":
		return true
	case "literal", "enum":
		vals := s.Expected
		if s.Type == "enum" {
			vals = s.Members
		}
		if len(vals) > 0 {
			if f, ok := vals[0].(float64); ok {
				return int64(f)
			}
			return vals[0]
		}
	case "list":
		if s.ItemsSchema == nil {
			return []any{}
		}
		return []any{Valid(s.ItemsSchema)}
	case "dict":
		return pyjson.NewOrderedMap()
	case "union":
		return Valid(s.Choices[0].Schema)
	case "model":
		m := pyjson.NewOrderedMap()
		for _, f := range s.Schema.Fields {
			if f.Schema.Type != "default" {
				m.Set(fieldKey(f), Valid(f.Schema))
			}
		}
		return m
	case "definition-ref":
		return "g4"
	}
	return nil
}

func fieldKey(f *binding.Field) string {
	if a, ok := f.ValidationAlias.(string); ok {
		return a
	}
	return f.Name
}

func bodyModel(rs *binding.RouteSpec) *binding.Schema {
	if rs.Dependant.Body == nil || !rs.Dependant.SingleBody {
		return nil
	}
	return unwrap(rs.Dependant.Body[0].Schema)
}

func baseBody(rs *binding.RouteSpec) (string, string) {
	if !rs.HasBody {
		return "", ""
	}
	if rs.BodyForm {
		return "--g4b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x.zip\"\r\nContent-Type: application/zip\r\n\r\nPK\r\n--g4b--\r\n", "form"
	}
	m := bodyModel(rs)
	if m == nil {
		return "{}", "json"
	}
	return dumps(Valid(m)), "json"
}

type bodyVariant struct {
	label string
	value any
}

// valueVariants are JSON values for one body field: wrong types, lax coercions, bounds.
func valueVariants(s *binding.Schema) []bodyVariant {
	base := unwrap(s)
	if base == nil {
		return nil
	}
	var out []bodyVariant
	if !nullable(s) {
		out = append(out, bodyVariant{"null", nil})
	}
	switch base.Type {
	case "str":
		out = append(out, bodyVariant{"int", int64(5)}, bodyVariant{"bool", true}, bodyVariant{"list", []any{"a"}},
			bodyVariant{"empty", ""})
	case "int":
		out = append(out, bodyVariant{"numeric-string", "5"}, bodyVariant{"float", 5.5}, bodyVariant{"float-zero", 3.0},
			bodyVariant{"bool", true}, bodyVariant{"not-int", "abc"}, bodyVariant{"exp-string", "1e0"}, bodyVariant{"list", []any{}})
		if ge, ok := limit(base.Ge); ok {
			out = append(out, bodyVariant{"below-ge", new(big.Int).Sub(ge, big.NewInt(1)).Int64()})
		}
		if le, ok := limit(base.Le); ok {
			out = append(out, bodyVariant{"above-le", new(big.Int).Add(le, big.NewInt(1)).Int64()},
				bodyVariant{"above-le-string", new(big.Int).Add(le, big.NewInt(1)).String()})
		}
	case "bool":
		out = append(out, bodyVariant{"string-yes", "yes"}, bodyVariant{"string-bad", "maybe"}, bodyVariant{"int-one", int64(1)},
			bodyVariant{"int-two", int64(2)}, bodyVariant{"float-half", 0.5}, bodyVariant{"dict", pyjson.NewOrderedMap()})
	case "literal", "enum":
		out = append(out, bodyVariant{"bogus", "bogus"}, bodyVariant{"int", int64(1)})
	case "list":
		out = append(out, bodyVariant{"string", "x"}, bodyVariant{"item-int", []any{int64(1)}},
			bodyVariant{"item-null", []any{"a", nil}}, bodyVariant{"dict", pyjson.NewOrderedMap()})
	case "dict":
		out = append(out, bodyVariant{"list", []any{}}, bodyVariant{"string", "x"})
	case "union":
		out = append(out, bodyVariant{"bogus-string", "bogus"}, bodyVariant{"int", int64(1)},
			bodyVariant{"nested-int", []any{[]any{int64(1)}}}, bodyVariant{"flat-list", []any{"a"}})
	case "model":
		out = append(out, bodyVariant{"string", "x"}, bodyVariant{"list", []any{}}, bodyVariant{"empty-object", pyjson.NewOrderedMap()})
		for _, f := range base.Schema.Fields {
			for _, v := range valueVariants(f.Schema) {
				m := Valid(base).(*pyjson.OrderedMap)
				m.Set(fieldKey(f), v.value)
				out = append(out, bodyVariant{fieldKey(f) + "=" + v.label, m})
			}
		}
	}
	return out
}

func jsonBodyCases(mk func(string) Case, rs *binding.RouteSpec) []Case {
	var out []Case
	withBody := func(name, body string, headers [][2]string) {
		c := mk(name)
		c.Body, c.Headers = str(body), headers
		if body == "" {
			c.Body = nil
		}
		out = append(out, c)
	}
	m := bodyModel(rs)
	valid := "{}"
	if m != nil {
		valid = dumps(Valid(m))
	}
	ct := [][2]string{jsonCT}
	unknown := pyjson.NewOrderedMap()
	if m != nil {
		if vm, ok := Valid(m).(*pyjson.OrderedMap); ok {
			unknown = vm
		}
	}
	unknown.Set("zz_unknown", int64(1))
	withBody("body:unknown-key", dumps(unknown), ct)
	withBody("body:malformed", `{"a": `, ct)
	withBody("body:trailing-data", valid+" x", ct)
	withBody("body:empty", "", ct)
	withBody("body:no-content-type", valid, nil)
	withBody("body:text-plain", valid, [][2]string{{"Content-Type", "text/plain"}})
	withBody("body:vnd-json", valid, [][2]string{{"Content-Type", "application/vnd.api+json"}})
	withBody("body:json-charset", valid, [][2]string{{"Content-Type", "application/json; charset=utf-8"}})
	withBody("body:array", "[]", ct)
	withBody("body:string", `"x"`, ct)
	withBody("body:null", "null", ct)
	withBody("body:number", "5", ct)
	c := mk("body:invalid-utf8")
	c.Body, c.BodyB64 = nil, base64.StdEncoding.EncodeToString([]byte("{\"a\": \"\xff\"}"))
	out = append(out, c)
	if m == nil || m.Type != "model" {
		return out
	}
	var allBad *pyjson.OrderedMap
	for _, f := range m.Schema.Fields {
		key := fieldKey(f)
		if f.Schema.Type != "default" {
			b := Valid(m).(*pyjson.OrderedMap)
			nb := pyjson.NewOrderedMap()
			for k, v := range b.All() {
				if k != key {
					nb.Set(k, v)
				}
			}
			withBody("body:missing:"+key, dumps(nb), ct)
		}
		for i, v := range valueVariants(f.Schema) {
			b := Valid(m).(*pyjson.OrderedMap)
			b.Set(key, v.value)
			withBody("body:"+key+"="+v.label, dumps(b), ct)
			if i == 0 {
				if allBad == nil {
					allBad = pyjson.NewOrderedMap()
				}
				allBad.Set(key, v.value)
			}
		}
	}
	if allBad != nil {
		withBody("body:all-invalid", dumps(allBad), ct)
	}
	return out
}
