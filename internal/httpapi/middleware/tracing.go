package middleware

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
	"github.com/nkopylov/hindsight-go-port/internal/tracing"
)

// Tracing opens a server span per request, continuing the caller's trace; it goes outside every other layer that can
// answer. label is the template of the route a request hits. With tracing off it only calls next.
func Tracing(label func(*http.Request) string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !tracing.Enabled() {
			next.ServeHTTP(w, r)
			return
		}
		host, port := serverAddr(r)
		path := router.DecodedPath(r)
		target := requestScheme(r) + "://" + r.Host + path
		ctx, span := tracing.StartServer(r.Context(), r.Header, target)
		if span == nil {
			next.ServeHTTP(w, r)
			return
		}
		if span.Recording() {
			describeRequest(span, r, label(r), host, port, path, target)
		}
		sw := &statusWriter{ResponseWriter: w, ig: &ignored{}}
		defer func() {
			if sw.status != 0 {
				span.SetInt("http.status_code", int64(sw.status))
				if sw.status >= 500 {
					span.SetStatus(tracing.StatusError, "")
				}
			}
			span.End()
		}()
		next.ServeHTTP(sw, r.WithContext(ctx))
	})
}

func requestScheme(r *http.Request) string {
	switch {
	case r.URL.Scheme != "": // set by the proxy headers
		return r.URL.Scheme
	case r.TLS != nil:
		return "https"
	}
	return "http"
}

func serverAddr(r *http.Request) (string, int) {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if host, p, err := net.SplitHostPort(a.String()); err == nil {
			port, _ := strconv.Atoi(p)
			return host, port
		}
	}
	return "0.0.0.0", 80
}

var (
	httpMethods  = []string{"GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH", "QUERY"}
	secretParams = []string{"AWSAccessKeyId", "Signature", "sig", "X-Goog-Signature"}
)

// operationRoutes are the requests whose span is named after the operation they run.
var operationRoutes = []struct {
	re        *regexp.Regexp
	operation string
}{
	{regexp.MustCompile(`/banks/([^/]+)/memories/recall/?$`), "recall"},
	{regexp.MustCompile(`/banks/([^/]+)/memories/dry-run-extract/?$`), "dry_run_extract"},
	{regexp.MustCompile(`/banks/([^/]+)/memories/?$`), "retain"},
	{regexp.MustCompile(`/banks/([^/]+)/reflect/?$`), "reflect"},
	{regexp.MustCompile(`/banks/([^/]+)/files/retain/?$`), "file_convert_retain"},
}

// redactQuery hides the values of secretParams; a query that has any comes out re-encoded, the values of one name
// together and blank ones left out.
func redactQuery(query string) string {
	var names []string
	values := map[string][]string{}
	secret := false
	for _, pair := range strings.Split(query, "&") {
		k, v, _ := strings.Cut(pair, "=")
		k, kerr := url.QueryUnescape(k)
		v, verr := url.QueryUnescape(v)
		if kerr != nil || verr != nil || v == "" {
			continue
		}
		if values[k] == nil {
			names = append(names, k)
		}
		values[k] = append(values[k], v)
		if slices.Contains(secretParams, k) {
			values[k], secret = []string{"REDACTED"}, true
		}
	}
	if !secret {
		return query
	}
	var out []string
	for _, k := range names {
		for _, v := range values[k] {
			out = append(out, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return strings.Join(out, "&")
}

func describeRequest(span *tracing.Span, r *http.Request, route, host string, port int, path, target string) {
	serverHost := host
	if port != 80 {
		serverHost += ":" + strconv.Itoa(port)
	}
	if r.URL.RawQuery != "" {
		target += "?" + redactQuery(router.DecodedQuery(r))
	}
	method := strings.ToUpper(r.Method)
	if !slices.Contains(httpMethods, method) {
		method = "_OTHER"
	}
	span.SetStr("http.scheme", requestScheme(r))
	span.SetStr("http.host", serverHost)
	span.SetInt("net.host.port", int64(port))
	span.SetStr("http.flavor", strconv.Itoa(r.ProtoMajor)+"."+strconv.Itoa(r.ProtoMinor))
	span.SetStr("http.target", path)
	span.SetStr("http.url", target)
	span.SetStr("http.method", method)
	if r.Host != "" {
		span.SetStr("http.server_name", r.Host)
	}
	if ua := r.UserAgent(); ua != "" {
		span.SetStr("http.user_agent", ua)
		switch lower := strings.ToLower(ua); {
		case strings.Contains(lower, "alwayson"):
			span.SetStr("user_agent.synthetic.type", "test")
		case strings.Contains(lower, "googlebot"), strings.Contains(lower, "bingbot"):
			span.SetStr("user_agent.synthetic.type", "bot")
		}
	}
	if ip, p, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		n, _ := strconv.Atoi(p)
		span.SetStr("net.peer.ip", ip)
		span.SetInt("net.peer.port", int64(n))
	}
	name := method
	if name == "_OTHER" {
		name = "HTTP"
	}
	if route != router.UnmatchedLabel {
		span.SetStr("http.route", route)
		name += " " + route
	}
	span.SetName(name)
	if r.Method != http.MethodPost {
		return
	}
	for _, o := range operationRoutes {
		if m := o.re.FindStringSubmatch(path); m != nil {
			span.SetName("hindsight." + o.operation)
			span.SetStr("hindsight.operation", o.operation)
			span.SetStr("hindsight.bank_id", m[1])
			return
		}
	}
}
