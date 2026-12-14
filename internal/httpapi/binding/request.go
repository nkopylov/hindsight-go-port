package binding

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Request is what binding reads from a routed HTTP request.
type Request struct {
	Method   string
	RawQuery string
	Header   http.Header
	// PathParams are the router's parameters, bank alias already resolved.
	PathParams map[string]string
	Body       []byte

	query     multiDict
	json      any
	jsonState int // 0 not parsed, 1 parsed, 2 failed
	jsonErr   error
}

type undefined struct{}

// Undefined marks a parameter the request did not supply.
var Undefined = undefined{}

func (r *Request) header(name string) (string, bool) {
	v := r.Header.Values(name)
	if len(v) == 0 {
		return "", false
	}
	return latin1(v[0]), true
}

func (r *Request) headerDict() multiDict {
	var out multiDict
	for k, vs := range r.Header {
		for _, v := range vs {
			out = append(out, pair{key: strings.ToLower(k), val: latin1(v)})
		}
	}
	return out
}

func (r *Request) parseJSON() (any, error) {
	switch r.jsonState {
	case 1:
		return r.json, nil
	case 2:
		return nil, r.jsonErr
	}
	v, err := pyjson.Loads(r.Body)
	if err != nil {
		r.jsonState, r.jsonErr = 2, err
		return nil, err
	}
	r.jsonState, r.json = 1, v
	return v, nil
}

// ErrUncaught is the reference's unhandled exception (a plain 500): an integer literal over 4300
// digits in a JSON body that the unknown-parameter scan parses first.
var ErrUncaught = errors.New("binding: uncaught exception in the route handler")

// Ignored lists the query parameters and top-level body keys the route ignores, in the order of
// X-Ignored-Params.
func (rs *RouteSpec) Ignored(r *Request) ([]string, error) {
	if !rs.ReportsUnknown {
		return nil, nil
	}
	if r.query == nil {
		r.query = parseQSL(r.RawQuery)
	}
	var out []string
	for _, k := range r.query.keys() {
		if !rs.knownQuery[k] && !rs.pathParams[k] {
			out = append(out, k)
		}
	}
	if rs.knownBody == nil || (r.Method != http.MethodPost && r.Method != http.MethodPut && r.Method != http.MethodPatch) {
		return out, nil
	}
	ct, _ := r.header("Content-Type")
	if !strings.Contains(ct, "application/json") {
		return out, nil
	}
	body, err := r.parseJSON()
	if err != nil {
		var de *pyjson.DecodeError
		var pe *pyjson.Error
		if errors.As(err, &de) || (errors.As(err, &pe) && pe.Class == "UnicodeDecodeError") {
			return out, nil
		}
		return nil, ErrUncaught
	}
	if m, ok := body.(*pyjson.OrderedMap); ok {
		for _, k := range m.Keys() {
			if !rs.knownBody[k] {
				out = append(out, k)
			}
		}
	}
	return out, nil
}

// contentType splits a Content-Type value into lowered main and subtype; anything without exactly
// one '/' is text/plain.
func contentType(v string) (string, string) {
	ct, _, _ := strings.Cut(v, ";")
	ct = strings.ToLower(strings.TrimSpace(ct))
	if strings.Count(ct, "/") != 1 {
		ct = "text/plain"
	}
	main, sub, _ := strings.Cut(ct, "/")
	return main, sub
}

var errParseBody = errmap.New(http.StatusBadRequest, "There was an error parsing the body")

// readBody is the request handler's body step: form data, parsed JSON, the raw bytes, or Undefined.
func (rs *RouteSpec) readBody(r *Request) (any, error) {
	if !rs.HasBody {
		return Undefined, nil
	}
	if rs.BodyForm {
		return parseForm(r)
	}
	if len(r.Body) == 0 {
		return Undefined, nil
	}
	ct, ok := r.header("Content-Type")
	if !ok {
		return r.Body, nil
	}
	main, sub := contentType(ct)
	if main != "application" || (sub != "json" && !strings.HasSuffix(sub, "+json")) {
		return r.Body, nil
	}
	v, err := r.parseJSON()
	if err != nil {
		var de *pyjson.DecodeError
		if errors.As(err, &de) {
			return nil, &ValidationError{Errors: []ErrorDetail{{Type: "json_invalid", Loc: []any{"body", int64(de.Pos)},
				Msg: "JSON decode error", Input: pyjson.NewOrderedMap(), Ctx: ctx("error", de.Msg)}}}
		}
		return nil, errParseBody
	}
	return v, nil
}

// form is the parsed form body in field order.
type form struct{ multiDict }

func parseForm(r *Request) (any, error) {
	ct, _ := r.header("Content-Type")
	mt, opts := parseOptionsHeader(ct)
	switch mt {
	case "multipart/form-data":
		return multipartForm(r.Body, opts)
	case "application/x-www-form-urlencoded":
		return urlencodedForm(r.Body)
	}
	return form{}, nil
}

// Hook runs one dependency (by its qualified function name) whose own parameters validated; an
// error aborts the request with that error.
type Hook func(call string, values map[string]any) error

// Bound is the outcome of binding: values by parameter name.
type Bound struct {
	Values map[string]any
	// Deps are the validated values of each dependency, by its qualified function name.
	Deps map[string]map[string]any
	// Body is the raw request body, for a handler that parses it itself.
	Body []byte
}

type binder struct {
	r      *Request
	body   any
	embed  bool
	hook   Hook
	called map[string]bool
	deps   map[string]map[string]any
}

// Bind reads the body and solves the route's dependant: sub-dependencies first (each one's own
// parameters, then the call), then the route's path, query, header, cookie and body parameters.
// Errors: *ValidationError (422), *errmap.HTTPError (body parse failure) or the hook's error.
func (rs *RouteSpec) Bind(r *Request, hook Hook) (*Bound, error) {
	body, err := rs.readBody(r)
	if err != nil {
		return nil, err
	}
	if r.query == nil {
		r.query = parseQSL(r.RawQuery)
	}
	b := &binder{r: r, body: body, embed: rs.EmbedBody, hook: hook, called: map[string]bool{},
		deps: map[string]map[string]any{}}
	values, errs, err := b.solve(rs.Dependant)
	if err != nil {
		return nil, err
	}
	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	return &Bound{Values: values, Deps: b.deps}, nil
}

func (b *binder) solve(d *Dependant) (map[string]any, []ErrorDetail, error) {
	values := map[string]any{}
	var errs []ErrorDetail
	for _, sub := range d.Deps {
		sv, se, err := b.solve(sub)
		if err != nil {
			return nil, nil, err
		}
		if len(se) > 0 {
			errs = append(errs, se...)
			continue
		}
		b.deps[sub.Call] = sv
		if b.called[sub.Call] || b.hook == nil {
			continue
		}
		b.called[sub.Call] = true
		if err := b.hook(sub.Call, sv); err != nil {
			return nil, nil, err
		}
	}
	for _, p := range d.Params {
		v, e := b.param(p)
		if len(e) > 0 {
			errs = append(errs, e...)
			continue
		}
		values[p.Name] = v
	}
	if len(d.Body) > 0 {
		bv, be := b.bodyParams(d)
		errs = append(errs, be...)
		for k, v := range bv {
			values[k] = v
		}
	}
	return values, errs, nil
}

func (b *binder) received(in string) (multiDict, bool) {
	switch in {
	case "query":
		return b.r.query, true
	case "header":
		return b.r.headerDict(), true
	case "cookie":
		return nil, false
	}
	var out multiDict
	for k, v := range b.r.PathParams {
		out = append(out, pair{key: k, val: v})
	}
	return out, false
}

func (b *binder) param(p *Param) (any, []ErrorDetail) {
	if p.ParamModel {
		return nil, errUnsupported("parameter model "+p.Name, nil)
	}
	recv, multi := b.received(p.In)
	key := p.Aliases[0][1]
	for _, a := range p.Aliases {
		if lookup(recv, a[1], p.In) {
			key = a[1]
			break
		}
	}
	if p.In == "header" {
		key = strings.ToLower(key)
	}
	v := multidictValue(p, recv, key, multi, false)
	return validateField(p, v, []any{p.In, key})
}

func lookup(m multiDict, key, in string) bool {
	if in == "header" {
		key = strings.ToLower(key)
	}
	return m.has(key)
}

// multidictValue reads a parameter: every value for a sequence, else the last query value or the
// first header value; nothing, an empty sequence and (in a form) an empty string or file are undefined.
func multidictValue(p *Param, recv multiDict, key string, multi, isForm bool) any {
	var v any
	if p.Sequence && multi {
		list := recv.getList(key)
		if isForm {
			list = slices.DeleteFunc(list, emptyUpload)
		}
		if len(list) == 0 {
			return Undefined
		}
		return list
	}
	if p.In == "header" {
		if l := recv.getList(key); len(l) > 0 {
			v = l[0]
		}
	} else if got, ok := recv.get(key); ok {
		v = got
	}
	if v == nil {
		return Undefined
	}
	if isForm && (v == "" || emptyUpload(v)) {
		return Undefined
	}
	return v
}

func emptyUpload(v any) bool {
	u, ok := v.(*Upload)
	return ok && u.Filename == "" && len(u.Data) == 0
}

// validateField validates a supplied value; an undefined one is missing when required, else the
// default (validated only with validate_default).
func validateField(p *Param, v any, loc []any) (any, []ErrorDetail) {
	if v == Undefined {
		if p.Required {
			return nil, []ErrorDetail{{Type: "missing", Loc: loc, Msg: "Field required", Input: nil}}
		}
		def, err := pyjson.Loads(p.Default)
		if err != nil {
			def = nil
		}
		if !p.ValidateDefault {
			return def, nil
		}
		v = def
	}
	val := &validator{fromAttributes: true, exact: exact}
	out, errs := val.validate(p.Schema, v)
	if len(errs) > 0 {
		return nil, withLoc(errs, loc...)
	}
	return out, nil
}

// bodyParams validates the body: a lone non-embedded field takes the whole body at loc ("body",),
// otherwise each field takes its key at ("body", alias).
func (b *binder) bodyParams(d *Dependant) (map[string]any, []ErrorDetail) {
	values := map[string]any{}
	var errs []ErrorDetail
	toProcess := b.body
	type formValue struct {
		alias string
		val   any
	}
	formValues := map[string]formValue{}
	fd, isForm := b.body.(form)
	if isForm {
		extracted := pyjson.NewOrderedMap()
		known := map[string]bool{}
		for _, p := range d.Body {
			for _, a := range p.Aliases {
				known[a[0]] = true
				v := multidictValue(p, fd.multiDict, a[0], true, true)
				if v != Undefined {
					extracted.Set(a[0], v)
					formValues[p.Name] = formValue{a[0], v}
					break
				}
			}
		}
		for _, k := range fd.keys() {
			if !known[k] {
				l := fd.getList(k)
				if len(l) == 1 {
					extracted.Set(k, l[0])
				} else {
					extracted.Set(k, l)
				}
			}
		}
		toProcess = extracted
	}
	if d.SingleBody {
		p := d.Body[0]
		v, e := validateField(p, toProcess, []any{"body"})
		if len(e) > 0 {
			return values, e
		}
		values[p.Name] = v
		return values, nil
	}
	for _, p := range d.Body {
		loc := []any{"body", p.Aliases[0][0]}
		var v any = Undefined
		switch {
		case isForm:
			if fv, ok := formValues[p.Name]; ok {
				v, loc = fv.val, []any{"body", fv.alias}
			}
		case toProcess != Undefined:
			if _, raw := toProcess.([]byte); raw {
				break
			}
			m, ok := toProcess.(*pyjson.OrderedMap)
			if !ok {
				errs = append(errs, ErrorDetail{Type: "missing", Loc: loc, Msg: "Field required", Input: nil})
				continue
			}
			for _, a := range p.Aliases {
				if got, ok := m.Get(a[0]); ok {
					v, loc = got, []any{"body", a[0]}
					break
				}
			}
		}
		out, e := validateField(p, v, loc)
		if len(e) > 0 {
			errs = append(errs, e...)
			continue
		}
		values[p.Name] = out
	}
	return values, errs
}
