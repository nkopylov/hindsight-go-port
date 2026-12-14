package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tasks"
	"github.com/nkopylov/hindsight-go-port/internal/webhooks/outbox"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// RetryDelays are the seconds before each retry of a failed delivery: 5 retries after the first attempt.
var RetryDelays = []int{5, 300, 1800, 7200, 18000}

// MaxAttempts is the first attempt plus one per retry delay.
var MaxAttempts = len(RetryDelays) + 1

// ResponseBodyLimit is how many code points of a response body the delivery metadata keeps.
const ResponseBodyLimit = 2048

func (e *URLError) PyClass() string { return "WebhookURLError" }

// Sign is the body-only signature, sha256=<hex HMAC-SHA256 of the body>.
func Sign(secret string, payload []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(payload)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// SignV2 is the timestamped signature t=<unix>,v1=<hex HMAC-SHA256 of "<unix>.<body>">.
func SignV2(secret string, payload []byte, timestamp int64) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strconv.FormatInt(timestamp, 10) + "."))
	m.Write(payload)
	return fmt.Sprintf("t=%d,v1=%s", timestamp, hex.EncodeToString(m.Sum(nil)))
}

// Header is one request header line.
type Header struct{ Name, Value string }

// headerDict keeps the insertion order of a Python dict: setting an existing name (case
// sensitive) replaces its value in place.
type headerDict []Header

func (d *headerDict) set(name, value string) {
	for i := range *d {
		if (*d)[i].Name == name {
			(*d)[i].Value = value
			return
		}
	}
	*d = append(*d, Header{name, value})
}

// Delivery is one webhook_delivery task.
type Delivery struct {
	URL         string
	Secret      string
	EventType   string
	EventID     string
	Payload     []byte
	HTTPConfig  outbox.HTTPConfig
	RetryCount  int
	OperationID string
}

// ParseDelivery reads a webhook_delivery task payload; retryCount and operationID come from the
// claimed row.
func ParseDelivery(p *pyjson.OrderedMap, retryCount int, operationID string) (Delivery, error) {
	d := Delivery{RetryCount: retryCount, OperationID: operationID}
	var err error
	if d.URL, err = requiredString(p, "url"); err != nil {
		return d, err
	}
	if v, _ := p.Get("secret"); v != nil {
		d.Secret, _ = v.(string)
	}
	if d.EventType, err = requiredString(p, "event_type"); err != nil {
		return d, err
	}
	raw, ok := p.Get("payload")
	if !ok {
		return d, &pyerrors.Error{Class: "KeyError", Msg: "'payload'"}
	}
	switch x := raw.(type) {
	case string:
		d.Payload = []byte(x)
	case *pyjson.OrderedMap:
		s, err := pyjson.Dumps(x, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return d, err
		}
		d.Payload = []byte(s)
	default:
		s, err := pyfmt.Repr(x)
		if err != nil {
			return d, err
		}
		d.Payload = []byte(s)
	}
	cfg, _ := p.Get("http_config")
	if m, ok := cfg.(*pyjson.OrderedMap); ok && m.Len() == 0 {
		cfg = nil
	}
	if d.HTTPConfig, err = outbox.ParseHTTPConfig(cfg); err != nil {
		return d, &pyerrors.Error{Class: "ValidationError", Msg: err.Error()}
	}
	if v, _ := p.Get("event_id"); v != nil {
		d.EventID, _ = v.(string)
	}
	return d, nil
}

func requiredString(p *pyjson.OrderedMap, key string) (string, error) {
	v, ok := p.Get(key)
	if !ok {
		return "", &pyerrors.Error{Class: "KeyError", Msg: "'" + key + "'"}
	}
	s, ok := v.(string)
	if !ok {
		return "", &pyerrors.Error{Class: "TypeError", Msg: key + " is not a string"}
	}
	return s, nil
}

// Headers are the delivery's request headers in Python's order: Content-Type, the configured
// headers (which may replace Content-Type in place), then the event, id and signature headers,
// which always win over a configured header of the same name.
func (d Delivery) Headers(signing bool, now time.Time) []Header {
	h := headerDict{{"Content-Type", "application/json"}}
	if d.HTTPConfig.Headers != nil {
		for k, v := range d.HTTPConfig.Headers.All() {
			s, _ := v.(string)
			h.set(k, s)
		}
	}
	h.set("X-Hindsight-Event", d.EventType)
	if d.EventID != "" {
		h.set("X-Hindsight-Event-Id", d.EventID)
	}
	if d.OperationID != "" {
		h.set("X-Hindsight-Delivery-Id", d.OperationID)
	}
	if d.Secret != "" && signing {
		sig := Sign(d.Secret, d.Payload)
		h.set("X-Hindsight-Signature", sig)
		h.set("X-Hub-Signature-256", sig)
		h.set("X-Hindsight-Signature-V2", SignV2(d.Secret, d.Payload, now.Unix()))
	}
	return h
}

// Requester sends one delivery request (Client.Request).
type Requester interface {
	Request(ctx context.Context, method, rawURL string, header http.Header, params []Param, body []byte,
		timeout time.Duration) (*Response, error)
}

// Attempt is the outcome of one request as the delivery metadata records it; nil fields are null.
type Attempt struct {
	StatusCode *int
	Body       *string
}

// Deliverer runs webhook_delivery tasks.
type Deliverer struct {
	// Client nil fails every delivery with "HTTP client not initialized".
	Client Requester
	// Signing is false without a webhook manager: no signature headers are sent.
	Signing bool
	Now     func() time.Time
	// Record stores the attempt in the operation's result_metadata (only for a task with an operation id).
	Record func(ctx context.Context, operationID string, a Attempt)
}

// Deliver sends d once. A failure with attempts left is a *tasks.RetryTaskAt on the delay
// schedule; the last failure, and a destination the guard refuses, return the error itself.
func (dl *Deliverer) Deliver(ctx context.Context, d Delivery) error {
	headers := d.Headers(dl.Signing, dl.Now().UTC())
	if dl.Client == nil {
		return &pyerrors.Error{Class: "RuntimeError", Msg: "HTTP client not initialized"}
	}
	method, body := "POST", d.Payload
	if pyfmt.Upper(d.HTTPConfig.Method) == "GET" {
		method, body = "GET", nil
	}
	hdr := http.Header{}
	for _, h := range headers {
		hdr[h.Name] = append(hdr[h.Name], h.Value)
	}
	var params []Param
	if d.HTTPConfig.Params != nil {
		for k, v := range d.HTTPConfig.Params.All() {
			s, _ := v.(string)
			params = append(params, Param{k, s})
		}
	}
	resp, err := dl.Client.Request(ctx, method, d.URL, hdr, params, body, time.Duration(d.HTTPConfig.TimeoutSeconds)*time.Second)
	if err == nil {
		if d.OperationID != "" {
			dl.record(ctx, d.OperationID, &resp.StatusCode, &resp.Body)
		}
		return nil
	}
	var ue *URLError
	if errors.As(err, &ue) {
		slog.ErrorContext(ctx, fmt.Sprintf("webhook_delivery blocked url=%s: %s", d.URL, ue.Msg))
		if d.OperationID != "" {
			dl.record(ctx, d.OperationID, nil, nil)
		}
		return ue
	}
	err = pyError(err, d.URL)
	var status *int
	var respBody *string
	var up *UpstreamHTTPError
	if errors.As(err, &up) {
		status, respBody = &up.StatusCode, &up.Body
	}
	if d.OperationID != "" {
		dl.record(ctx, d.OperationID, status, respBody)
	}
	statusText := "None"
	if status != nil {
		statusText = strconv.Itoa(*status)
	}
	msg := pyerrors.Str(err)
	if d.RetryCount >= MaxAttempts-1 {
		slog.ErrorContext(ctx, fmt.Sprintf("webhook_delivery permanently_failed url=%s attempts=%d status_code=%s error=%s",
			d.URL, d.RetryCount+1, statusText, msg))
		return err
	}
	delay := RetryDelays[len(RetryDelays)-1]
	if d.RetryCount < len(RetryDelays) {
		delay = RetryDelays[pyIndex(d.RetryCount, len(RetryDelays))]
	}
	slog.WarnContext(ctx, fmt.Sprintf("webhook_delivery failed url=%s attempt=%d/%d status_code=%s retry_in=%ds error=%s",
		d.URL, d.RetryCount+1, MaxAttempts, statusText, delay, msg))
	return &tasks.RetryTaskAt{At: dl.Now().UTC().Add(time.Duration(delay) * time.Second), Msg: msg}
}

// pyIndex is a Python list index: a negative i counts from the end.
func pyIndex(i, n int) int {
	if i < 0 {
		return max(i+n, 0)
	}
	return i
}

func (dl *Deliverer) record(ctx context.Context, opID string, status *int, body *string) {
	if dl.Record != nil {
		dl.Record(ctx, opID, Attempt{StatusCode: status, Body: body})
	}
}

// AttemptMetadata is the result_metadata a delivery attempt replaces: status, the first 2048
// code points of the body ("" without one) and the attempt time.
func AttemptMetadata(a Attempt, at time.Time) (string, error) {
	m := pyjson.NewOrderedMap()
	if a.StatusCode != nil {
		m.Set("last_status_code", int64(*a.StatusCode))
	} else {
		m.Set("last_status_code", nil)
	}
	body := ""
	if a.Body != nil {
		body = *a.Body
	}
	m.Set("last_response_body", pyfmt.Slice(body, 0, ResponseBodyLimit))
	m.Set("last_attempt_at", pyfmt.Isoformat(at.UTC()))
	return pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
}

// upstreamError is an UpstreamHTTPError as the worker's classification sees it.
type upstreamError struct{ *UpstreamHTTPError }

func (e upstreamError) PyClass() string { return "UpstreamHTTPError" }
func (e upstreamError) StatusCode() int { return e.UpstreamHTTPError.StatusCode }
func (e upstreamError) Unwrap() error   { return e.UpstreamHTTPError }

// pyError gives a delivery failure the class and text of the aiohttp exception Python sees.
func pyError(err error, rawURL string) error {
	var up *UpstreamHTTPError
	if errors.As(err, &up) {
		return upstreamError{up}
	}
	if pyerrors.Outer(err) != nil {
		return err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		if errors.Is(err, syscall.ECONNREFUSED) {
			if host, port, ok := targetHostPort(rawURL); ok {
				return &pyerrors.Error{Class: "ClientConnectorError", Cause: err, Msg: fmt.Sprintf(
					"Cannot connect to host %s:%d ssl:default [Connect call failed %s]", host, port, sockaddr(op.Addr))}
			}
		}
		if errors.Is(err, context.DeadlineExceeded) || op.Timeout() {
			return &pyerrors.Error{Class: "ConnectionTimeoutError", Cause: err, Msg: "Connection timeout to host " + shownURL(rawURL)}
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, errReadTimeout) {
		return &pyerrors.Error{Class: "SocketTimeoutError", Cause: err, Msg: "Timeout on reading data from socket"}
	}
	return &pyerrors.Error{Class: "ClientOSError", Cause: err, Msg: err.Error()}
}

func targetHostPort(rawURL string) (string, int, bool) {
	t, err := parseTarget(rawURL)
	if err != nil {
		return "", 0, false
	}
	port := t.port
	if port < 0 {
		port = map[string]int{"http": 80, "https": 443}[t.scheme]
	}
	return t.host, port, true
}

func shownURL(rawURL string) string {
	t, err := parseTarget(rawURL)
	if err != nil {
		return rawURL
	}
	u, _ := t.requestURL(nil)
	s := u.Scheme + "://" + u.Host + u.Opaque + u.RawPath
	if u.RawQuery != "" {
		s += "?" + u.RawQuery
	}
	return s
}

// sockaddr is the Python repr of a socket address tuple: ('ip', port) or ('ip', port, 0, 0).
func sockaddr(a net.Addr) string {
	tcp, ok := a.(*net.TCPAddr)
	if !ok {
		return "(" + a.String() + ")"
	}
	if ip4 := tcp.IP.To4(); ip4 != nil {
		return fmt.Sprintf("('%s', %d)", ip4, tcp.Port)
	}
	return fmt.Sprintf("('%s', %d, 0, %d)", strings.SplitN(tcp.IP.String(), "%", 2)[0], tcp.Port, scopeID(tcp.Zone))
}

func scopeID(zone string) int {
	if zone == "" {
		return 0
	}
	if ifi, err := net.InterfaceByName(zone); err == nil {
		return ifi.Index
	}
	n, _ := strconv.Atoi(zone)
	return n
}
