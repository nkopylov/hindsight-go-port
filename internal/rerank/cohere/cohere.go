// Package cohere calls Cohere-compatible /rerank endpoints: {model, query, documents[, top_n]} in,
// {results: [{index, relevance_score}, ...]} out. Cohere, SiliconFlow, ZeroEntropy and OpenRouter
// speak it.
package cohere

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// BankHeader names the bank a request is made for, when the server opts in.
const BankHeader = "X-Hindsight-Bank-Id"

// Client is one endpoint.
type Client struct {
	APIKey string
	Model  string
	URL    string
	// SendTopN adds top_n, the number of documents, to the body.
	SendTopN bool
	// BankID is the value of BankHeader; nil or "" sends none.
	BankID func(context.Context) string
	// ExtraBody is merged last into every request body.
	ExtraBody *pyjson.OrderedMap

	timeout time.Duration
	http    *http.Client
}

// New is a client whose timeout bounds the connect and each wait for data, not the whole request.
func New(apiKey, model, url string, timeout time.Duration, sendTopN bool) *Client {
	return &Client{APIKey: apiKey, Model: model, URL: url, SendTopN: sendTopN, timeout: timeout, http: &http.Client{Transport: Transport(timeout)}}
}

// Transport bounds the connect and the wait for the response headers by timeout (aiohttp's
// per-phase timeout); ReadBody bounds each wait for body data.
func Transport(timeout time.Duration) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = timeout
	tr.ResponseHeaderTimeout = timeout
	tr.MaxIdleConnsPerHost = tr.MaxIdleConns
	return tr
}

// StatusError is an answer of status 400 or above, with its body.
type StatusError struct {
	Code int
	Body string
	URL  string
}

func (e *StatusError) Error() string {
	body := []rune(e.Body)
	return fmt.Sprintf("HTTP %d from %s: %s", e.Code, e.URL, string(body[:min(len(body), 500)]))
}

func (e *StatusError) PyClass() string { return "UpstreamHTTPError" }
func (e *StatusError) StatusCode() int { return e.Code }

// TransportError is a request that got no complete answer.
type TransportError = llm.TransportError

// IsTransient reports whether a retry can help: a 5xx, 408, 409, 425 or 429 answer, or a transport
// failure.
func IsTransient(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code >= 500 || se.Code == 408 || se.Code == 409 || se.Code == 425 || se.Code == 429
	}
	var te *TransportError
	return errors.As(err, &te)
}

// Predict scores (query, document) pairs, one request per distinct query.
func (c *Client) Predict(ctx context.Context, pairs [][2]string) ([]float64, error) {
	var queries []string
	groups := map[string][]int{}
	for i, p := range pairs {
		if _, ok := groups[p[0]]; !ok {
			queries = append(queries, p[0])
		}
		groups[p[0]] = append(groups[p[0]], i)
	}
	out := make([]float64, len(pairs))
	for _, q := range queries {
		docs := make([]string, len(groups[q]))
		for i, at := range groups[q] {
			docs[i] = pairs[at][1]
		}
		scores, err := c.scores(ctx, q, docs)
		if err != nil {
			return nil, err
		}
		for i, at := range groups[q] {
			out[at] = scores[i]
		}
	}
	return out, nil
}

func (c *Client) body(query string, docs []string) ([]byte, error) {
	m := pyjson.NewOrderedMap()
	m.Set("model", c.Model)
	m.Set("query", query)
	documents := make([]any, len(docs))
	for i, d := range docs {
		documents[i] = d
	}
	m.Set("documents", documents)
	m.Set("return_documents", false)
	if c.SendTopN {
		m.Set("top_n", int64(len(docs)))
	}
	if c.ExtraBody != nil {
		for k, v := range c.ExtraBody.All() {
			m.Set(k, v)
		}
	}
	s, err := pyjson.Dumps(m, pyjson.Options{EnsureASCII: true})
	return []byte(s), err
}

// scores is one request: a score per document, 0.0 for one the endpoint left out.
func (c *Client) scores(ctx context.Context, query string, docs []string) ([]float64, error) {
	body, err := c.body(query, docs)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "hindsight/"+version.API)
	req.Header.Set("Accept", "*/*")
	if c.BankID != nil {
		if id := c.BankID(ctx); id != "" {
			req.Header.Set(BankHeader, id)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := ReadBody(resp.Body, c.timeout, cancel)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if resp.StatusCode >= 400 {
		if err != nil {
			data = nil
		}
		return nil, &StatusError{Code: resp.StatusCode, Body: string(data), URL: resp.Request.URL.String()}
	}
	if err != nil {
		return nil, err
	}
	return parse(data, len(docs))
}

// ReadBody is the whole body; a wait for data longer than timeout calls cancel, which must end
// the request.
func ReadBody(body io.Reader, timeout time.Duration, cancel func()) ([]byte, error) {
	var out bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		expired := func() bool { return false }
		if timeout > 0 {
			timer := time.AfterFunc(timeout, cancel)
			expired = func() bool { return !timer.Stop() }
		}
		n, err := body.Read(buf)
		late := expired()
		out.Write(buf[:n])
		switch {
		case errors.Is(err, io.EOF):
			return out.Bytes(), nil
		case err != nil && late:
			return nil, readTimeout(err)
		case err != nil:
			return nil, &TransportError{Class: "ClientPayloadError", Msg: "Response payload is not completed: " + err.Error(), Err: err}
		}
	}
}

func readTimeout(err error) error {
	return &TransportError{Class: "SocketTimeoutError", Msg: "Timeout on reading data from socket", Err: err}
}

// TransportErrorFor is the aiohttp exception a request to u that got no answer raises.
func TransportErrorFor(u *url.URL, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var op *net.OpError
	dial := errors.As(err, &op) && op.Op == "dial"
	var ne net.Error
	timeout := errors.As(err, &ne) && ne.Timeout()
	switch {
	case dial && timeout:
		return &TransportError{Class: "ConnectionTimeoutError", Msg: "Connection timeout to host " + u.String(), Err: err}
	case dial:
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443"}[u.Scheme]
		}
		if port == "" {
			port = "80"
		}
		return &TransportError{Class: "ClientConnectorError",
			Msg: fmt.Sprintf("Cannot connect to host %s:%s ssl:default [%v]", u.Hostname(), port, err), Err: err}
	case timeout:
		return readTimeout(err)
	case errors.Is(err, io.EOF):
		return &TransportError{Class: "ServerDisconnectedError", Msg: "Server disconnected", Err: err}
	}
	return &TransportError{Class: "ClientOSError", Msg: err.Error(), Err: err}
}

// AnswerError is a 2xx answer without readable scores.
type AnswerError struct{ Class, Msg string }

func (e *AnswerError) Error() string   { return e.Msg }
func (e *AnswerError) PyClass() string { return e.Class }

func raise(class, format string, args ...any) error {
	return &AnswerError{Class: class, Msg: fmt.Sprintf(format, args...)}
}

// parse reads the scores of n documents; an index may count from the end, and one the answer does
// not name scores 0.0.
func parse(data []byte, n int) ([]float64, error) {
	var v any
	if len(bytes.TrimSpace(data)) > 0 {
		var err error
		if v, err = pyjson.Loads(data); err != nil {
			return nil, raise("JSONDecodeError", "%v", err)
		}
	}
	obj, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, raise("AttributeError", "'%s' object has no attribute 'get'", pyval.TypeName(v))
	}
	scores := make([]float64, n)
	raw, ok := obj.Get("results")
	if !ok {
		return scores, nil
	}
	var results []any
	switch x := raw.(type) {
	case []any:
		results = x
	case *pyjson.OrderedMap:
		for k := range x.All() {
			results = append(results, k)
		}
	default:
		return nil, raise("TypeError", "'%s' object is not iterable", pyval.TypeName(raw))
	}
	for _, r := range results {
		item, _ := r.(*pyjson.OrderedMap)
		switch r.(type) {
		case *pyjson.OrderedMap:
		case string:
			return nil, raise("TypeError", "string indices must be integers, not 'str'")
		case []any:
			return nil, raise("TypeError", "list indices must be integers or slices, not str")
		default:
			return nil, raise("TypeError", "'%s' object is not subscriptable", pyval.TypeName(r))
		}
		for _, key := range []string{"relevance_score", "index"} {
			if _, ok := item.Get(key); !ok {
				return nil, raise("KeyError", "'%s'", key)
			}
		}
		rawScore, _ := item.Get("relevance_score")
		rawIndex, _ := item.Get("index")
		i, ok := rawIndex.(int64)
		if !ok {
			return nil, raise("TypeError", "list indices must be integers or slices, not %s", pyval.TypeName(rawIndex))
		}
		if i < 0 {
			i += int64(n)
		}
		if i < 0 || i >= int64(n) {
			return nil, raise("IndexError", "list assignment index out of range")
		}
		switch s := rawScore.(type) {
		case float64:
			scores[i] = s
		case int64:
			scores[i] = float64(s)
		default:
			return nil, raise("TypeError", "float() argument must be a string or a real number, not '%s'", pyval.TypeName(s))
		}
	}
	return scores, nil
}
