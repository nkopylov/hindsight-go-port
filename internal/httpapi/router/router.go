// Package router is the ordered router of the API, matching like the reference: the first route whose
// pattern fully matches the percent-decoded path and whose methods include the request's wins;
// otherwise the first path-only match answers 405, then a trailing-slash toggle that would match
// answers 307, else 404. The base path behaves as the app's root_path.
package router

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
)

// Kind is the outcome of matching a request.
type Kind int

const (
	NotFound Kind = iota
	Full
	MethodNotAllowed
	Redirect
)

// Match is the routing decision for one request.
type Match struct {
	Kind Kind
	// Route is set for Full and MethodNotAllowed.
	Route    *httpapi.Route
	Params   map[string]string
	Location string
	// Path is the percent-decoded request path, base path included.
	Path string
	pos  int
}

type compiled struct {
	route   *httpapi.Route
	re      *regexp.Regexp
	methods map[string]bool
}

// Router dispatches to the handlers registered per route; a route without one answers 501.
type Router struct {
	rootPath string
	routes   []compiled
	handlers []http.Handler
	// Fallback serves the paths no route matches, below the base path; nil answers 404.
	Fallback http.Handler
}

// UnmatchedLabel is the metrics label of a request no route matches.
const UnmatchedLabel = "unmatched"

// New compiles routes in order; rootPath is the base path (HINDSIGHT_API_BASE_PATH).
func New(routes []httpapi.Route, rootPath string) (*Router, error) {
	rt := &Router{rootPath: rootPath, handlers: make([]http.Handler, len(routes))}
	for i := range routes {
		r := &routes[i]
		pyRe, goRe, err := compilePath(r.Path)
		if err != nil {
			return nil, err
		}
		if pyRe != r.Regex {
			return nil, fmt.Errorf("route %d %s: compiled %q, reference has %q", r.Index, r.Path, pyRe, r.Regex)
		}
		c := compiled{route: r, re: goRe, methods: map[string]bool{}}
		for _, m := range r.Methods {
			c.methods[m] = true
		}
		rt.routes = append(rt.routes, c)
	}
	return rt, nil
}

// Handle registers h for the route declared with path whose methods include method.
func (rt *Router) Handle(method, path string, h http.Handler) error {
	for i, c := range rt.routes {
		if c.route.Path == path && c.methods[method] {
			rt.handlers[i] = h
			return nil
		}
	}
	return fmt.Errorf("no route %s %s", method, path)
}

// Registered reports whether route i (its position in the routes given to New) has a handler.
func (rt *Router) Registered(i int) bool { return rt.handlers[i] != nil }

var paramRE = regexp.MustCompile(`\{([a-zA-Z_][a-zA-Z0-9_]*)(:[a-zA-Z_][a-zA-Z0-9_]*)?\}`)

// compilePath returns the reference router's pattern for path and its Go equivalent. The
// reference's `$` also matches before one final newline, hence `\n?\z`.
func compilePath(path string) (string, *regexp.Regexp, error) {
	var py, gore strings.Builder
	py.WriteString("^")
	gore.WriteString("^")
	idx := 0
	seen := map[string]bool{}
	for _, m := range paramRE.FindAllStringSubmatchIndex(path, -1) {
		name := path[m[2]:m[3]]
		conv := "str"
		if m[4] >= 0 {
			conv = path[m[4]+1 : m[5]]
		}
		var pat string
		switch conv {
		case "str":
			pat = "[^/]+"
		case "path":
			pat = ".*"
		default:
			return "", nil, fmt.Errorf("%s: convertor %q not supported", path, conv)
		}
		if seen[name] {
			return "", nil, fmt.Errorf("%s: duplicated param %s", path, name)
		}
		seen[name] = true
		lit := path[idx:m[0]]
		py.WriteString(pyEscape(lit) + "(?P<" + name + ">" + pat + ")")
		gore.WriteString(regexp.QuoteMeta(lit) + "(?P<" + name + ">" + pat + ")")
		idx = m[1]
	}
	py.WriteString(pyEscape(path[idx:]) + "$")
	gore.WriteString(regexp.QuoteMeta(path[idx:]) + `\n?\z`)
	re, err := regexp.Compile(gore.String())
	return py.String(), re, err
}

func pyEscape(s string) string {
	var b strings.Builder
	for _, c := range s {
		if strings.ContainsRune("()[]{}?*+-|^$\\.&~# \t\n\r\v\f", c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

// routePath strips the root path: only a prefix that ends at a '/' or at the end of the path counts.
func routePath(path, root string) string {
	if root == "" || !strings.HasPrefix(path, root) {
		return path
	}
	if path == root {
		return ""
	}
	if path[len(root)] == '/' {
		return path[len(root):]
	}
	return path
}

func (c *compiled) params(routePath string) (map[string]string, bool) {
	m := c.re.FindStringSubmatch(routePath)
	if m == nil {
		return nil, false
	}
	p := map[string]string{}
	for i, name := range c.re.SubexpNames() {
		if name != "" {
			p[name] = m[i]
		}
	}
	return p, true
}

// Match routes a request: rawPath is the request-target path still percent-encoded, rawQuery its
// query, scheme, host (the Host header) and server (the listening address, "ip:port") the base of a redirect.
func (rt *Router) Match(method, rawPath, rawQuery, scheme, host, server string) Match {
	path := unquote(rawPath)
	rp := routePath(path, rt.rootPath)
	partial := -1
	var partialParams map[string]string
	for i := range rt.routes {
		c := &rt.routes[i]
		p, ok := c.params(rp)
		if !ok {
			continue
		}
		if c.methods[method] {
			return Match{Kind: Full, Route: c.route, Params: p, Path: path, pos: i}
		}
		if partial < 0 {
			partial, partialParams = i, p
		}
	}
	if partial >= 0 {
		return Match{Kind: MethodNotAllowed, Route: rt.routes[partial].route, Params: partialParams, Path: path}
	}
	if rp != "/" {
		redirect := path + "/"
		if strings.HasSuffix(rp, "/") {
			redirect = strings.TrimRight(path, "/")
		}
		rrp := routePath(redirect, rt.rootPath)
		for i := range rt.routes {
			if _, ok := rt.routes[i].params(rrp); ok {
				return Match{Kind: Redirect, Location: location(redirect, rawQuery, scheme, host, server), Path: path}
			}
		}
	}
	return Match{Kind: NotFound, Path: path}
}

// Label is the template of the route a request hits (first full match, else first method-only
// match), or UnmatchedLabel.
func (rt *Router) Label(r *http.Request) string {
	m := rt.Match(r.Method, requestPath(r), "", "", "", "")
	if m.Route != nil {
		return m.Route.Template
	}
	return UnmatchedLabel
}

// SpanLabel is Label as the reference's tracing reads the routes: without a full match the last method-only match
// counts, not the first.
func (rt *Router) SpanLabel(r *http.Request) string {
	rp, label := routePath(DecodedPath(r), rt.rootPath), UnmatchedLabel
	for i := range rt.routes {
		c := &rt.routes[i]
		if _, ok := c.params(rp); ok {
			label = c.route.Template
			if c.methods[r.Method] {
				break
			}
		}
	}
	return label
}

type ctxKey struct{}

// FromContext returns the match of the request being served.
func FromContext(ctx context.Context) (Match, bool) {
	m, ok := ctx.Value(ctxKey{}).(Match)
	return m, ok
}

// Param returns the path parameter name of the request being served.
func Param(r *http.Request, name string) string {
	m, _ := FromContext(r.Context())
	return m.Params[name]
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	server := ""
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		server = a.String()
	}
	raw, query := requestPath(r), r.URL.RawQuery
	scheme := r.URL.Scheme // set by the proxy headers
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}
	m := rt.Match(r.Method, raw, query, scheme, r.Host, server)
	switch m.Kind {
	case NotFound:
		if rt.Fallback != nil {
			http.StripPrefix(rt.rootPath, rt.Fallback).ServeHTTP(w, r)
			return
		}
		errmap.Write(w, errmap.New(http.StatusNotFound, "Not Found"))
	case MethodNotAllowed:
		errmap.Write(w, errmap.New(http.StatusMethodNotAllowed, "Method Not Allowed", [2]string{"Allow", m.Route.Allow}))
	case Redirect:
		w.Header().Set("Location", m.Location)
		errmap.WriteBody(w, http.StatusTemporaryRedirect, "", nil)
	case Full:
		h := rt.handlers[m.pos]
		if h == nil {
			errmap.Write(w, errmap.New(http.StatusNotImplemented, "Not implemented yet"))
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, m)))
	}
}

// requestPath is the still-encoded path of the request target, as the HTTP parser hands it on.
func requestPath(r *http.Request) string {
	raw := r.RequestURI
	if !strings.HasPrefix(raw, "/") {
		return r.URL.EscapedPath()
	}
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

// DecodedPath is the request's percent-decoded path, base path included.
func DecodedPath(r *http.Request) string { return unquote(requestPath(r)) }

// DecodedQuery is the request's query, percent-decoded as a whole.
func DecodedQuery(r *http.Request) string { return unquote(r.URL.RawQuery) }
