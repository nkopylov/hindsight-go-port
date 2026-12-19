// Package tei is the HTTP client of a Text Embeddings Inference server as 1.3.0's tei providers use it
// (RemoteTEIEmbeddings, RemoteTEICrossEncoder, tei_retry.py).
package tei

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/rerank/cohere"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const (
	// MaxRetryDelaySeconds caps one backoff sleep, whatever Retry-After says.
	MaxRetryDelaySeconds = 5.0
	keepAliveSeconds     = 15.0
	jitterRatio          = 0.5
)

// Client is one TEI server.
type Client struct {
	BaseURL    string // without a trailing "/"
	Timeout    time.Duration
	MaxRetries int
	RetryDelay float64 // seconds before the first retry; doubles after each
	// StrictOSErrors retries a socket error only for the errnos of tei_retry (the reranker); the
	// embeddings client retries every connection error.
	StrictOSErrors bool

	HTTP  *http.Client
	Sleep func(context.Context, time.Duration) error
	// Uniform is random.uniform(lo, hi).
	Uniform func(lo, hi float64) float64
	Now     func() time.Time
}

// New is a client with 1.3.0's defaults: three retries, 0.5 s first delay, idle sockets dropped
// after min(timeout, 15 s).
func New(baseURL string, timeout time.Duration) *Client {
	tr := cohere.Transport(timeout)
	tr.IdleConnTimeout = time.Duration(min(timeout.Seconds(), keepAliveSeconds) * float64(time.Second))
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Timeout: timeout, MaxRetries: 3, RetryDelay: 0.5,
		HTTP: &http.Client{Transport: tr}}
}

// IsTransient reports whether a retry can help: a 5xx, 408, 409, 425 or 429 answer, or a transport
// failure (remote_retry.is_transient_remote_error on the errors this package returns).
func IsTransient(err error) bool { return cohere.IsTransient(err) }

// Do sends one request, retrying transient failures, and returns the body of the first answer
// below 400; the last failure is returned unwrapped. A nil body sends no JSON.
func (c *Client) Do(ctx context.Context, method, path string, body []byte, header http.Header) ([]byte, error) {
	url := c.BaseURL + path
	delay := c.RetryDelay
	var last error
	for attempt := 0; attempt <= c.MaxRetries; attempt++ {
		started := clock.MonoNow()
		data, h, err := c.once(ctx, method, url, body, header)
		if err == nil {
			return data, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var se *cohere.StatusError
		if errors.As(err, &se) {
			if (se.Code != 429 && se.Code < 500) || attempt >= c.MaxRetries {
				return nil, err
			}
			last = err
			wait := RetryDelay(h, delay, c.Timeout.Seconds(), c.uniform, c.now)
			slog.Warn(fmt.Sprintf("TEI transient error (attempt %d/%d): %s. Retrying in %.2fs...", attempt+1, c.MaxRetries+1, err, wait))
			llm.RecordRetriedAttempt(ctx, err, clock.Since(started))
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			delay *= 2
			continue
		}
		if !c.retryable(err) {
			return nil, err
		}
		last = err
		if attempt < c.MaxRetries {
			slog.Warn(fmt.Sprintf("TEI request failed (attempt %d/%d): %s. Retrying in %ss...", attempt+1, c.MaxRetries+1, err, pyfmt.FloatRepr(delay)))
			llm.RecordRetriedAttempt(ctx, err, clock.Since(started))
			if err := c.sleep(ctx, delay); err != nil {
				return nil, err
			}
			delay *= 2
		}
	}
	return nil, last
}

func (c *Client) once(ctx context.Context, method, url string, body []byte, header http.Header) ([]byte, http.Header, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, url, rd)
	if err != nil {
		return nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "hindsight/"+version.API)
	req.Header.Set("Accept", "*/*")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := c.HTTP.Do(req)
	if err != nil && method == http.MethodGet && ctx.Err() == nil && resend(cohere.TransportErrorFor(req.URL, err)) {
		resp, err = c.HTTP.Do(req)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, cohere.TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := cohere.ReadBody(resp.Body, c.Timeout, cancel)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if resp.StatusCode >= 400 {
		if err != nil {
			data = nil
		}
		return nil, resp.Header, &cohere.StatusError{Code: resp.StatusCode, Body: string(data), URL: resp.Request.URL.String()}
	}
	if err != nil {
		return nil, nil, err
	}
	return data, nil, nil
}

// resend is aiohttp's one retry of an idempotent request whose connection broke (RFC 9112 §9.3.1).
func resend(err error) bool {
	var te *llm.TransportError
	return errors.As(err, &te) && (te.Class == "ServerDisconnectedError" || te.Class == "ClientOSError")
}

// retryableErrnos are tei_retry.RETRYABLE_OS_ERRNOS.
var retryableErrnos = []syscall.Errno{syscall.EBADF, syscall.ECONNABORTED, syscall.ECONNREFUSED, syscall.ECONNRESET,
	syscall.EHOSTDOWN, syscall.EHOSTUNREACH, syscall.ENETDOWN, syscall.ENETRESET, syscall.ENETUNREACH, syscall.EPIPE,
	syscall.ETIMEDOUT}

func (c *Client) retryable(err error) bool {
	var te *llm.TransportError
	if !errors.As(err, &te) {
		return false
	}
	if te.Class != "ClientOSError" || !c.StrictOSErrors {
		return true
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return true
	}
	for _, e := range retryableErrnos {
		if errno == e {
			return true
		}
	}
	return false
}

// RetryDelay is tei_retry_delay: Retry-After (seconds or an HTTP date) wins over the fallback,
// both capped at min(timeout, 5 s), spread by up to half the delay so callers do not resume together.
func RetryDelay(h http.Header, fallback, timeout float64, uniform func(lo, hi float64) float64, now func() time.Time) float64 {
	limit := MaxRetryDelaySeconds
	if !math.IsInf(timeout, 0) && !math.IsNaN(timeout) && timeout >= 0 {
		limit = min(timeout, MaxRetryDelaySeconds)
	}
	if math.IsInf(fallback, 0) || math.IsNaN(fallback) {
		fallback = 0
	}
	ra, _ := retryAfter(h.Get("Retry-After"), now)
	requested := max(fallback, ra, 0)
	delay := min(requested, limit)
	if delay <= 0 {
		return 0
	}
	spread := delay * jitterRatio
	if requested >= limit {
		return delay - uniform(0, spread)
	}
	return delay + uniform(0, min(spread, limit-delay))
}

func retryAfter(v string, now func() time.Time) (float64, bool) {
	if v == "" {
		return 0, false
	}
	s, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(v), "_", ""), 64)
	if err != nil {
		t, derr := mail.ParseDate(v)
		if derr != nil {
			return 0, false
		}
		s = t.Sub(now()).Seconds()
	}
	if math.IsInf(s, 0) || math.IsNaN(s) {
		return 0, false
	}
	return max(0, s), true
}

func (c *Client) sleep(ctx context.Context, seconds float64) error {
	d := time.Duration(seconds * float64(time.Second))
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) uniform(lo, hi float64) float64 {
	if c.Uniform != nil {
		return c.Uniform(lo, hi)
	}
	return lo + (hi-lo)*rand.Float64()
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return clock.Real{}.Now()
}
