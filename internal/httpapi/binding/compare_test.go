package binding_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding/g4"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// reached is the status the stub endpoints answer with once binding let the request through.
const reached = 299

// response is what both sides are compared on.
type response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

var keptHeaders = []string{"content-type", "x-ignored-params", "allow", "location"}

// goServer is the Go stack with a stub endpoint behind binding on every route that has a spec; the
// stub answers 299 with the bound values in the oracle's format.
func goServer(t testing.TB) http.Handler {
	t.Helper()
	rt, err := router.New(httpapi.Routes, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range httpapi.Routes {
		if _, err := binding.Route(r.Index); err != nil {
			continue
		}
		h, err := binding.Handle(r.Index, binding.Options{Dependency: handlers.RefuseBadPageQuery}, stub(r.Index))
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.Handle(r.Methods[0], r.Path, h); err != nil {
			t.Fatal(err)
		}
	}
	return middleware.Stack(rt, 1024, nil)
}

func stub(index int) func(http.ResponseWriter, *http.Request, *binding.Bound) {
	return func(w http.ResponseWriter, _ *http.Request, b *binding.Bound) {
		vals := pyjson.NewOrderedMap()
		names := make([]string, 0, len(b.Values))
		for k := range b.Values {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			vals.Set(k, valueJSON(b.Values[k]))
		}
		body := pyjson.NewOrderedMap()
		body.Set("route", int64(index))
		body.Set("values", vals)
		s, err := pyjson.Dumps(body, pyjson.Options{EnsureASCII: true})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Oracle-Reached", "1")
		w.WriteHeader(reached)
		_, _ = w.Write([]byte(s))
	}
}

func valueJSON(v any) any {
	switch x := v.(type) {
	case *binding.Model:
		m := pyjson.NewOrderedMap()
		m.Set("model", x.Class)
		set := slices.Clone(x.Set)
		sort.Strings(set)
		fs := make([]any, len(set))
		for i, s := range set {
			fs[i] = s
		}
		m.Set("fields_set", fs)
		m.Set("dump", x.Dump())
		return m
	case *binding.Upload:
		m := pyjson.NewOrderedMap()
		m.Set("upload", x.Filename)
		return m
	case binding.DateTime:
		if x.Py != nil {
			return x.Py.Isoformat()
		}
		t := x.T
		_, off := t.Zone()
		return pyiso.DateTime{Year: t.Year(), Month: int(t.Month()), Day: t.Day(), Hour: t.Hour(), Minute: t.Minute(),
			Second: t.Second(), Microsecond: t.Nanosecond() / 1000, Aware: x.Aware, OffsetUS: int64(off) * 1_000_000}.Isoformat()
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = valueJSON(e)
		}
		return out
	}
	return v
}

func serveGo(h http.Handler, c g4.Case) response {
	target := c.Path
	if c.Query != "" {
		target += "?" + c.Query
	}
	req := httptest.NewRequest(c.Method, "http://testserver"+target, bytes.NewReader(c.BodyBytes()))
	req.RequestURI = target
	for _, kv := range c.Headers {
		req.Header.Add(kv[0], kv[1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := response{Status: rec.Code, Headers: map[string]string{}, Body: rec.Body.String()}
	for _, k := range keptHeaders {
		if v := rec.Header().Get(k); v != "" {
			res.Headers[k] = v
		}
	}
	return res
}

// verdict compares one case. It reports whether the outcome agrees and, for list-detail 422s,
// whether every error's msg, input and ctx agree too.
type verdict struct {
	ok, listDetail, msgOK, fullOK bool
	msgs, msgsOK                  int
	why                           string
	// per error of a list detail whose type and loc agree: its type and whether msg agrees
	types   []string
	msgSame []bool
}

func detailList(body string) ([]*pyjson.OrderedMap, bool) {
	v, err := pyjson.LoadsString(body)
	if err != nil {
		return nil, false
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, false
	}
	d, ok := m.Get("detail")
	if !ok {
		return nil, false
	}
	l, ok := d.([]any)
	if !ok {
		return nil, false
	}
	out := make([]*pyjson.OrderedMap, len(l))
	for i, e := range l {
		if out[i], ok = e.(*pyjson.OrderedMap); !ok {
			return nil, false
		}
	}
	return out, true
}

func canon(v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{SortKeys: true, EnsureASCII: true})
	if err != nil {
		return fmt.Sprintf("<%v>", err)
	}
	return s
}

func field(m *pyjson.OrderedMap, k string) string {
	v, ok := m.Get(k)
	if !ok {
		return "<absent>"
	}
	return canon(v)
}

// isRouting reports a router outcome of the reference: 307, 405, or the unmatched 404.
func isRouting(r response) bool {
	return r.Status == 307 || r.Status == 405 || (r.Status == 404 && r.Body == `{"detail":"Not Found"}`)
}

var bindingBodies400 = []string{`{"detail":"There was an error parsing the body"}`, `{"detail":"Missing boundary in multipart."}`}

func compare(py, gor response) verdict {
	v := verdict{ok: true}
	fail := func(f string, a ...any) {
		if v.ok {
			v.ok, v.why = false, fmt.Sprintf(f, a...)
		}
	}
	if py.Headers["x-ignored-params"] != gor.Headers["x-ignored-params"] {
		fail("x-ignored-params: python %q go %q", py.Headers["x-ignored-params"], gor.Headers["x-ignored-params"])
	}
	pyList, isList := detailList(py.Body)
	if gor.Status == reached {
		switch {
		case py.Status == reached:
			if canon(mustLoad(py.Body)) != canon(mustLoad(gor.Body)) {
				fail("bound values:\n    python %s\n    go     %s", py.Body, gor.Body)
			}
		case py.Status == 422 && isList, isRouting(py), py.Status == 400 && slices.Contains(bindingBodies400, py.Body):
			fail("go reached the endpoint, python answered %d %s", py.Status, py.Body)
		case py.Status == 500 && py.Headers["content-type"] == "text/plain; charset=utf-8":
			fail("go reached the endpoint, python failed with a plain 500")
		}
		return v
	}
	if py.Status != gor.Status {
		fail("status: python %d %s, go %d %s", py.Status, py.Body, gor.Status, gor.Body)
		return v
	}
	if py.Headers["content-type"] != gor.Headers["content-type"] || py.Headers["allow"] != gor.Headers["allow"] ||
		py.Headers["location"] != gor.Headers["location"] {
		fail("headers: python %v go %v", py.Headers, gor.Headers)
	}
	if !isList {
		// The text after the prefix is P5-DV-17.
		const badGroups = `{"detail":"Invalid tag_groups: `
		if strings.HasPrefix(py.Body, badGroups) && strings.HasPrefix(gor.Body, badGroups) {
			return v
		}
		if py.Body != gor.Body {
			fail("body:\n    python %s\n    go     %s", py.Body, gor.Body)
		}
		return v
	}
	v.listDetail = true
	goList, ok := detailList(gor.Body)
	if !ok || len(goList) != len(pyList) {
		fail("detail:\n    python %s\n    go     %s", py.Body, gor.Body)
		return v
	}
	v.msgOK, v.fullOK = true, true
	for i := range pyList {
		if field(pyList[i], "type") != field(goList[i], "type") || field(pyList[i], "loc") != field(goList[i], "loc") {
			fail("detail[%d] type/loc:\n    python %s\n    go     %s", i, py.Body, gor.Body)
			return v
		}
		v.msgs++
		same := field(pyList[i], "msg") == field(goList[i], "msg")
		if same {
			v.msgsOK++
		} else {
			v.msgOK = false
		}
		t, _ := pyList[i].Get("type")
		v.types, v.msgSame = append(v.types, fmt.Sprint(t)), append(v.msgSame, same)
	}
	v.fullOK = py.Body == gor.Body
	return v
}

func mustLoad(s string) any {
	v, err := pyjson.LoadsString(s)
	if err != nil {
		return s
	}
	return v
}
