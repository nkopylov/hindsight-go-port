//go:build oracle

package binding_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding/g4"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type oracleReq struct {
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	Query   string      `json:"query"`
	Headers [][2]string `json:"headers"`
	Body    string      `json:"body,omitempty"`
	BodyB64 string      `json:"body_b64,omitempty"`
}

func toOracle(c g4.Case) (oracleReq, bool) {
	path, err := url.PathUnescape(c.Path)
	if err != nil || strings.Contains(c.Path, "%2F") {
		return oracleReq{}, false
	}
	req := oracleReq{Method: c.Method, Path: path, Query: c.Query, Headers: c.Headers}
	if b := c.BodyBytes(); b != nil {
		req.BodyB64 = base64.StdEncoding.EncodeToString(b)
	}
	return req, true
}

var fuzzQueryValues = []string{"", "0", "1", "-1", "5", "5.0", "1.5", " 3 ", "+4", "1_000", "_1", "1_", "1__0", "-_1", "+_1", "1_0.0", "1e3", "true", "False", "yes",
	"OFF", "t", "n", "maybe", "any", "all", "exact", "world", "experience", "observation", "created_at", "memories",
	"pending", "abc", "Привет", "99999999999999999999", "-0", "٣", "１", "\t7\n", "0x10", "5.", ".5", "00", "1.000"}

var fuzzJSONValues = []string{`null`, `true`, `false`, `0`, `1`, `2`, `-1`, `5`, `1.0`, `0.5`, `2.5`, `2.0`, `-0.0`, `1e2`, `"1_0"`, `"5"`, `" 6 "`,
	`"1.0"`, `"x"`, `""`, `"yes"`, `"off"`, `"true"`, `[]`, `["a"]`, `[1]`, `[["a"]]`, `[["a", 1]]`, `{}`, `{"a": 1}`,
	`{"skepticism": 3, "literalism": 3, "empathy": 3}`, `{"skepticism": "3", "literalism": 6, "empathy": true}`,
	`"per_tag"`, `"shared"`, `"retain"`, `"reflect"`, `123456789012345678901234567890`, `-0`, `1E400`, `"\u00e9"`}

// fuzzCase mutates a G4 case: random query values for the route's parameters and random JSON values
// for random top-level body keys.
func fuzzCase(r *rand.Rand, base g4.Case, rs *binding.RouteSpec) g4.Case {
	c := base
	c.Name = "fuzz:" + base.Name
	var pairs []string
	for _, k := range rs.KnownQuery {
		if r.IntN(3) == 0 {
			continue
		}
		for n := 1 + r.IntN(2); n > 0; n-- {
			pairs = append(pairs, url.QueryEscape(k)+"="+url.QueryEscape(fuzzQueryValues[r.IntN(len(fuzzQueryValues))]))
		}
	}
	if r.IntN(5) == 0 {
		pairs = append(pairs, "zz"+string(rune('a'+r.IntN(3)))+"=1")
	}
	c.Query = strings.Join(pairs, "&")
	if base.Body != nil && strings.HasPrefix(*base.Body, "--g4b") && r.IntN(4) != 0 {
		b := []byte(*base.Body)
		for n := 1 + r.IntN(3); n > 0 && len(b) > 0; n-- {
			k := r.IntN(len(b))
			switch r.IntN(3) {
			case 0:
				b = append(b[:k], b[k+1:]...)
			case 1:
				b = append(b[:k], append([]byte{"\r\n- \t:a\"=;"[r.IntN(10)]}, b[k:]...)...)
			default:
				b = b[:k]
			}
		}
		s := string(b)
		c.Body = &s
	}
	if base.Body != nil && strings.HasPrefix(*base.Body, "{") && r.IntN(4) != 0 {
		v, err := pyjson.LoadsString(*base.Body)
		if m, ok := v.(*pyjson.OrderedMap); err == nil && ok {
			keys := append(rs.KnownBody, "zz_unknown")
			for n := r.IntN(4); n >= 0; n-- {
				fv, _ := pyjson.LoadsString(fuzzJSONValues[r.IntN(len(fuzzJSONValues))])
				m.Set(keys[r.IntN(len(keys))], fv)
			}
			s, _ := pyjson.Dumps(m, pyjson.Options{})
			c.Body, c.BodyB64 = &s, ""
		}
	}
	return c
}

// TestOracleBinding sends every G4 case of every phase-1 route (and -oracle.n fuzzed variants of
// them) through the reference app in-process with stub endpoints, and through the Go stack.
func TestOracleBinding(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	var cases []g4.Case
	var routes []*binding.RouteSpec
	for _, rt := range g4.PhaseRoutes() {
		rs, err := binding.Route(rt.Index)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range g4.Cases(rt, rs) {
			if !c.Routing {
				cases, routes = append(cases, c), append(routes, rs)
			}
		}
	}
	base := len(cases)
	for i := 0; i < oracletest.N(); i++ {
		j := r.IntN(base)
		cases, routes = append(cases, fuzzCase(r, cases[j], routes[j])), append(routes, routes[j])
	}
	var calls []oracle.BatchCall
	var kept []g4.Case
	for _, c := range cases {
		if req, ok := toOracle(c); ok {
			calls = append(calls, oracle.BatchCall{Fn: "binding.request", Args: req})
			kept = append(kept, c)
		}
	}
	res, err := pool.CallMany(context.Background(), calls, 200)
	if err != nil {
		t.Fatalf("oracle: %v", err)
	}
	h := goServer(t)
	mismatches, lists, msgs, msgsOK, full := 0, 0, 0, 0, 0
	types := map[string]int{}
	for i, want := range res {
		c := kept[i]
		if want.Err != nil {
			t.Fatalf("%s %s: oracle error %v", c.Name, c.Path, want.Err)
		}
		var py response
		if err := json.Unmarshal(want.Raw, &py); err != nil {
			t.Fatal(err)
		}
		delete(py.Headers, "x-oracle-reached")
		errorTypes(py.Body, types)
		v := compare(py, serveGo(h, c))
		if v.listDetail {
			lists++
			msgs += v.msgs
			msgsOK += v.msgsOK
			if v.fullOK {
				full++
			}
		}
		if !v.ok {
			mismatches++
			if mismatches <= 25 {
				t.Errorf("%s %s %s?%s body=%q:\n  %s", c.Name, c.Method, c.Path, c.Query, c.BodyBytes(), v.why)
			}
		}
	}
	t.Logf("%d cases (%d G4, %d fuzzed): %d mismatches; %d list-detail 422s, %d/%d msgs equal, %d bodies byte-equal; error types %v",
		len(kept), base, oracletest.N(), mismatches, lists, msgsOK, msgs, full, types)
}

// errorTypes counts the pydantic error types in a list detail.
func errorTypes(body string, into map[string]int) {
	l, ok := detailList(body)
	if !ok {
		return
	}
	for _, e := range l {
		t, _ := e.Get("type")
		into[fmt.Sprint(t)]++
	}
}
