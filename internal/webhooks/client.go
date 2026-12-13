package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// DefaultTimeout bounds each phase (connect, each read) of a delivery request.
const DefaultTimeout = 30 * time.Second

// GuardedDialer connects only to validated addresses: an IP literal outside the blocked ranges
// (or allowlisted), or a DNS name resolved here on every dial whose whole answer passed the
// check, trying each address in order.
type GuardedDialer struct {
	Allowlist Allowlist
	Resolver  Resolver
	Dialer    net.Dialer
}

// DialContext is the http.Transport dial hook.
func (d *GuardedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if t, ok := ctx.Value(timeoutKey{}).(time.Duration); ok && t > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}
	if ip, ok := ParseIP(host); ok {
		if IPIsBlocked(ip) && !d.Allowlist.AllowsIP(ip) {
			return nil, urlErrorf("Webhook host '%s' targets a disallowed address", host)
		}
		return d.Dialer.DialContext(ctx, network, addr)
	}
	addrs, err := resolveValidated(ctx, d.Resolver, host, d.Allowlist)
	if err != nil {
		return nil, err
	}
	var last error
	for _, a := range addrs {
		conn, err := d.Dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

type timeoutKey struct{}

var errReadTimeout = errors.New("webhook response read timed out")

// Response is a 2xx webhook response with its body read.
type Response struct {
	StatusCode int
	Body       string
}

// UpstreamHTTPError is a non-2xx response (3xx included), body attached.
type UpstreamHTTPError struct {
	StatusCode int
	Body       string
	Header     http.Header
	URL        string
}

func (e *UpstreamHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d from %s: %s", e.StatusCode, e.URL, pyfmt.Slice(e.Body, 0, 500))
}

// Client is the only HTTP client webhook delivery uses: every request is checked against the
// allowlist, redirects are not followed and proxy settings are ignored.
type Client struct {
	allowlist Allowlist
	dialer    *GuardedDialer
	http      *http.Client
	transport *http.Transport
}

// NewClient builds a Client; r nil means net.DefaultResolver.
func NewClient(al Allowlist, r Resolver) *Client {
	if r == nil {
		r = net.DefaultResolver
	}
	d := &GuardedDialer{Allowlist: al, Resolver: r}
	tr := &http.Transport{Proxy: nil, DialContext: d.DialContext, ForceAttemptHTTP2: false}
	return &Client{
		allowlist: al,
		dialer:    d,
		transport: tr,
		http: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Close drops pooled connections.
func (c *Client) Close() { c.transport.CloseIdleConnections() }

// Param is one query parameter appended to the destination URL.
type Param struct{ Key, Value string }

// Request sends one request and returns the 2xx response. Errors: *URLError (destination not
// allowed, never valid on retry), *UpstreamHTTPError (non-2xx), or a transport failure.
func (c *Client) Request(ctx context.Context, method, rawURL string, header http.Header, params []Param,
	body []byte, timeout time.Duration) (*Response, error) {
	t, err := parseTarget(rawURL)
	if err != nil {
		return nil, err
	}
	if err := checkHostLiteral(t.host, c.allowlist); err != nil {
		return nil, err
	}
	u, hostHeader := t.requestURL(params)
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	reqCtx, cancel := context.WithCancel(context.WithValue(ctx, timeoutKey{}, timeout))
	defer cancel()
	headerTimer := make(chan *time.Timer, 1)
	if timeout > 0 {
		reqCtx = httptrace.WithClientTrace(reqCtx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
			select {
			case headerTimer <- time.AfterFunc(timeout, cancel):
			default:
			}
		}})
	}
	req, err := http.NewRequestWithContext(reqCtx, method, u.String(), rd)
	if err != nil {
		return nil, err
	}
	req.URL = u
	req.Host = hostHeader
	for k, vs := range header {
		req.Header[k] = append([]string(nil), vs...)
	}
	resp, err := c.http.Do(req)
	select {
	case tm := <-headerTimer:
		tm.Stop()
	default:
	}
	if err != nil {
		var ue *URLError
		if errors.As(err, &ue) {
			return nil, ue
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readWithIdleTimeout(resp.Body, timeout)
	if err != nil {
		return nil, err
	}
	text := decodeReplace(raw)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		shown := u.Scheme + "://" + u.Host + u.Opaque + u.RawPath
		if u.RawQuery != "" {
			shown += "?" + u.RawQuery
		}
		return nil, &UpstreamHTTPError{StatusCode: resp.StatusCode, Body: text, Header: resp.Header, URL: shown}
	}
	return &Response{StatusCode: resp.StatusCode, Body: text}, nil
}

// requestURL is the URL sent and the Host header value (trailing dots removed, default port
// omitted).
func (t *target) requestURL(params []Param) (*url.URL, string) {
	host := t.rawHost
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	hostport := host
	if t.port >= 0 {
		hostport += ":" + strconv.Itoa(t.port)
	}
	hh := strings.TrimRight(t.rawHost, ".")
	if strings.Contains(hh, ":") {
		hh = "[" + hh + "]"
	}
	if def := map[string]int{"http": 80, "https": 443}[t.scheme]; t.port >= 0 && t.port != def {
		hh += ":" + strconv.Itoa(t.port)
	}
	path := requote(t.path)
	if path == "" {
		path = "/"
	}
	q := requote(t.query)
	for _, p := range params {
		kv := quoteQueryPart(p.Key) + "=" + quoteQueryPart(p.Value)
		if q == "" {
			q = kv
		} else {
			q += "&" + kv
		}
	}
	u := &url.URL{Scheme: t.scheme, Host: hostport, RawQuery: q}
	if strings.HasPrefix(path, "//") {
		u.Path, _ = url.PathUnescape(path)
		u.RawPath = path
	} else {
		u.Opaque = path
	}
	return u, hh
}

func requote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]):
			b.WriteString(strings.ToUpper(s[i : i+3]))
			i += 2
		case c > 0x20 && c < 0x7f && c != '%' && c != '"' && c != '<' && c != '>' && c != '\\' && c != '^' &&
			c != '`' && c != '{' && c != '|' && c != '}':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func quoteQueryPart(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', strings.IndexByte("-._~?/:@", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func readWithIdleTimeout(r io.Reader, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		return io.ReadAll(r)
	}
	var buf bytes.Buffer
	chunk := make([]byte, 32*1024)
	for {
		type res struct {
			n   int
			err error
		}
		ch := make(chan res, 1)
		go func() {
			n, err := r.Read(chunk)
			ch <- res{n, err}
		}()
		select {
		case got := <-ch:
			buf.Write(chunk[:got.n])
			if got.err == io.EOF {
				return buf.Bytes(), nil
			}
			if got.err != nil {
				return nil, got.err
			}
		case <-time.After(timeout):
			if c, ok := r.(io.Closer); ok {
				_ = c.Close()
			}
			return nil, fmt.Errorf("%w after %s", errReadTimeout, timeout)
		}
	}
}

func decodeReplace(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		sb.WriteRune(r)
		b = b[n:]
	}
	return sb.String()
}
