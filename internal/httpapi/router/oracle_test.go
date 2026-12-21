//go:build oracle

package router

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
)

type routingCase struct {
	Method string `json:"method"`
	Raw    string `json:"raw_path"`
	Root   string `json:"root_path"`
	Host   string `json:"host"`
	Scheme string `json:"scheme"`
	kind   string
}

type routingResult struct {
	Status   int               `json:"status"`
	Path     string            `json:"path"`
	Route    *int              `json:"route"`
	Params   map[string]string `json:"params"`
	Allow    *string           `json:"allow"`
	Location *string           `json:"location"`
	Body     *string           `json:"body"`
}

var methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}

var segValues = []string{"b", "bank-1", "a.b", "x%20y", "%C3%BC", "%2F", "a%2Fb", "..", ".", "%0A", "%E2%82",
	"%zz", "%", "%4", "%F0%9F%98%80", "+", "~", ":", "@", "%25", "UPPER", "a%00b", "%ED%A0%80", "%C0%AF", "%FF",
	"a b", "%3F", "%23", "%5C", "chunks", "history", "list", "graph", "tree"}

var hosts = []string{"testserver", "testserver", "testserver", "127.0.0.1:8888", "example.com:80", "bad host",
	"[::1]:9000", "[::1]", "x:99999", "x:0000080", "[v1.x]:7", "", "EXAMPLE.org"}

// concrete fills the route's parameters with segment values; a path parameter may get several.
func concrete(r *rand.Rand, path string) string {
	return paramRE.ReplaceAllStringFunc(path, func(m string) string {
		v := segValues[r.IntN(len(segValues))]
		if strings.HasSuffix(m, ":path}") {
			switch r.IntN(4) {
			case 0:
				v = ""
			case 1:
				v += "/" + segValues[r.IntN(len(segValues))]
			}
		}
		return v
	})
}

func mutate(r *rand.Rand, p string) (string, string) {
	switch r.IntN(12) {
	case 0:
		return p + "/", "trailing-slash"
	case 1:
		return strings.TrimRight(p, "/") + "//", "double-trailing-slash"
	case 2:
		if i := strings.LastIndex(p, "/"); i > 0 {
			return p[:i] + "/" + p[i:], "double-slash"
		}
	case 3:
		return "/" + strings.Replace(p[1:], "/", "%2F", 1+r.IntN(3)), "encoded-slash"
	case 4:
		return p + "%0A", "trailing-newline"
	case 5:
		return p + "/" + segValues[r.IntN(len(segValues))], "extra-segment"
	case 6:
		if i := strings.LastIndex(p, "/"); i > 0 {
			return p[:i], "dropped-segment"
		}
	case 7:
		return strings.ToUpper(p), "upper"
	case 8:
		return strings.Replace(p, "/", "//", 1), "leading-double-slash"
	case 9:
		return p + "%2F", "trailing-encoded-slash"
	case 10:
		return strings.ReplaceAll(p, "e", "%65"), "encoded-letters"
	}
	return p + "?", "noop"
}

func genCases(r *rand.Rand, routes []httpapi.Route, root string, hostile int) []routingCase {
	var out []routingCase
	prefix := func() string {
		if root == "" {
			return ""
		}
		switch r.IntN(6) {
		case 0:
			return ""
		case 1:
			return root + "x"
		}
		return root
	}
	for _, rt := range routes {
		safe := paramRE.ReplaceAllString(rt.Path, "b")
		for _, m := range rt.Methods {
			out = append(out, routingCase{Method: m, Raw: root + safe, Root: root, Host: "testserver", kind: "route"},
				routingCase{Method: m, Raw: root + concrete(r, rt.Path), Root: root, Host: "testserver", kind: "route-values"})
		}
		wrong := methods[r.IntN(len(methods))]
		out = append(out, routingCase{Method: wrong, Raw: prefix() + concrete(r, rt.Path), Root: root, Host: "testserver", kind: "any-method"})
	}
	for _, fixed := range []string{"/", "/v1", "/v1/default/banks/", "/documents/a/b/chunks", "/v1/default/banks/b/documents//chunks",
		"/v1/default/banks/b/documents/a/b/chunks", "/v1/default/banks/b%2Fc", "/health/", "/health//", "/docs/", "/openapi.json/",
		"/hs", "/hs/", "/hsx/health", "/v1/default/files/download/", "/v1/default/chunks/", "/v1/default/banks/b/memories/list/",
		"/v1/default/banks/b/memories/recall/", "//health", "/health%0A%0A", "/%68ealth"} {
		for _, m := range []string{"GET", "POST", "HEAD"} {
			out = append(out, routingCase{Method: m, Raw: prefix() + fixed, Root: root, Host: "testserver", kind: "fixed"})
		}
	}
	for range hostile {
		rt := routes[r.IntN(len(routes))]
		raw, kind := mutate(r, concrete(r, rt.Path))
		raw = strings.TrimSuffix(raw, "?")
		out = append(out, routingCase{Method: methods[r.IntN(len(methods))], Raw: prefix() + raw, Root: root,
			Host: hosts[r.IntN(len(hosts))], kind: kind})
	}
	for i := range out {
		out[i].Scheme = []string{"http", "http", "https", "wss"}[r.IntN(4)]
	}
	return out
}

func goResult(rt *Router, c routingCase) routingResult {
	req := &http.Request{Method: c.Method, RequestURI: c.Raw, URL: &url.URL{Scheme: c.Scheme}, Host: c.Host, Header: http.Header{}}
	addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8888}
	req = req.WithContext(context.WithValue(context.Background(), http.LocalAddrContextKey, addr))
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	res := routingResult{Status: rec.Code, Path: unquote(c.Raw)}
	if v := rec.Header().Get("Allow"); v != "" {
		res.Allow = &v
	}
	if v, ok := rec.Header()["Location"]; ok {
		res.Location = &v[0]
	}
	if rec.Header().Get("X-Test-Route") != "" {
		var got struct {
			Route  int               `json:"route"`
			Params map[string]string `json:"params"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		res.Route, res.Params = &got.Route, got.Params
	} else {
		b := rec.Body.String()
		res.Body = &b
	}
	return res
}

func testRouter(t *testing.T, root string) *Router {
	rt, err := New(httpapi.Routes, root)
	if err != nil {
		t.Fatal(err)
	}
	for i := range httpapi.Routes {
		rt.handlers[i] = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			m, _ := FromContext(req.Context())
			w.Header().Set("X-Test-Route", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"route": i, "params": m.Params})
		})
	}
	return rt
}

func sameAllow(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := strings.Split(*a, ", "), strings.Split(*b, ", ")
	if len(x) == 1 {
		return *a == *b
	}
	sort.Strings(x)
	sort.Strings(y)
	return slices.Equal(x, y)
}

func TestOracleRouting(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, root := range []string{"", "/hs"} {
		t.Run(fmt.Sprintf("root=%q", root), func(t *testing.T) {
			r := oracletest.Rand(t)
			hostile := max(600, oracletest.N())
			cases := genCases(r, httpapi.Routes, root, hostile)
			calls := make([]oracle.BatchCall, len(cases))
			for i, c := range cases {
				calls[i] = oracle.BatchCall{Fn: "routing.match", Args: c}
			}
			res, err := pool.CallMany(context.Background(), calls, 200)
			if err != nil {
				t.Fatalf("oracle: %v", err)
			}
			rt := testRouter(t, root)
			mismatches, kinds, statuses := 0, map[string]int{}, map[int]int{}
			routesHit := map[int]bool{}
			for i, want := range res {
				c := cases[i]
				kinds[c.kind]++
				if want.Err != nil {
					t.Fatalf("case %d %+v: oracle error %v", i, c, want.Err)
				}
				var py routingResult
				if err := json.Unmarshal(want.Raw, &py); err != nil {
					t.Fatal(err)
				}
				statuses[py.Status]++
				if py.Route != nil {
					routesHit[*py.Route] = true
				}
				gores := goResult(rt, c)
				ok := gores.Status == py.Status && gores.Path == py.Path && reflect.DeepEqual(gores.Route, py.Route) &&
					reflect.DeepEqual(gores.Params, py.Params) && sameAllow(gores.Allow, py.Allow) &&
					reflect.DeepEqual(gores.Location, py.Location) && reflect.DeepEqual(gores.Body, py.Body)
				if !ok {
					mismatches++
					if mismatches <= 20 {
						g, _ := json.Marshal(gores)
						t.Errorf("case %d %s %q root=%q host=%q (%s):\n  python %s\n  go     %s", i, c.Method, c.Raw, c.Root, c.Host,
							c.kind, want.Raw, g)
					}
				}
			}
			t.Logf("root %q: %d cases (%d hostile), %d mismatches; %d/%d routes matched; statuses %v; kinds %v",
				root, len(cases), hostile, mismatches, len(routesHit), len(httpapi.Routes), statuses, kinds)
			if len(routesHit) != len(httpapi.Routes) {
				t.Errorf("only %d of %d routes were matched by some case", len(routesHit), len(httpapi.Routes))
			}
		})
	}
}
