// Package remote calls hosted model APIs over plain HTTP the way Hindsight does with aiohttp: one
// timeout per phase, the errors of that client, bounded retries.
package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

// UserAgent is what every request sends.
const UserAgent = "hindsight/" + version.API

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
	Code   int
	Body   string
	URL    string
	Header http.Header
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

// Post sends a JSON body and returns the body of an answer below 400. header adds to the request's
// own Content-Type, User-Agent and Accept; timeout bounds each wait for data of the answer.
func Post(ctx context.Context, hc *http.Client, url string, header http.Header, body []byte, timeout time.Duration) ([]byte, error) {
	a, err := PostAnswer(ctx, hc, url, header, body, timeout)
	if err != nil {
		return nil, err
	}
	return a.Body, nil
}

// Answer is an answer below 400.
type Answer struct {
	Body   []byte
	Status int
	Header http.Header
	URL    string
}

// PostAnswer is Post with the answer's status and headers.
func PostAnswer(ctx context.Context, hc *http.Client, url string, header http.Header, body []byte, timeout time.Duration) (*Answer, error) {
	h := http.Header{"Content-Type": {"application/json"}}
	maps.Copy(h, header)
	return Send(ctx, hc, http.MethodPost, url, h, body, timeout)
}

// Send is PostAnswer for any method and content type.
func Send(ctx context.Context, hc *http.Client, method, url string, header http.Header, body []byte, timeout time.Duration) (*Answer, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "*/*")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := ReadBody(resp.Body, timeout, cancel)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if resp.StatusCode >= 400 {
		if err != nil {
			data = nil
		}
		return nil, &StatusError{Code: resp.StatusCode, Body: string(data), URL: resp.Request.URL.String(), Header: resp.Header}
	}
	if err != nil {
		return nil, err
	}
	return &Answer{Body: data, Status: resp.StatusCode, Header: resp.Header, URL: resp.Request.URL.String()}, nil
}

// JSON is the value of an answer's body; nil for a blank one.
func JSON(data []byte) (any, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	v, err := pyjson.Loads(data)
	if err != nil {
		return nil, Raise("JSONDecodeError", "%v", err)
	}
	return v, nil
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

// Raise is an AnswerError named like the Python exception it stands for.
func Raise(class, format string, args ...any) error {
	return &AnswerError{Class: class, Msg: fmt.Sprintf(format, args...)}
}
