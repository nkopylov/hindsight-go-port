package dimension

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/azureauth"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

const (
	transportInitialDelay = 0.5
	transportMaxDelay     = 8.0
	maxRetryAfter         = 120.0
)

// StatusError is a non-2xx answer of the embeddings endpoint after the transport's retries.
type StatusError struct {
	Code    int
	Message string
	ErrCode string // the string "code" of the error object in the body
}

func (e *StatusError) Error() string { return e.Message }

// StatusCode is the HTTP status of the answer.
func (e *StatusError) StatusCode() int { return e.Code }

// ConnectionError is a transport failure (or timeout) after the transport's retries.
type ConnectionError struct {
	Timeout bool
	Err     error
}

func (e *ConnectionError) Error() string {
	if e.Timeout {
		return "Request timed out."
	}
	return "Connection error."
}

func (e *ConnectionError) Unwrap() error { return e.Err }

// ResponseError is a 2xx answer the probe cannot read a vector from.
type ResponseError struct{ Msg string }

func (e *ResponseError) Error() string { return e.Msg }

// IsTransient reports whether err is worth retrying: a 5xx, 408, 409, 425 or 429 answer, or a
// transport failure.
func IsTransient(err error) bool { return isTransient(err) }

// Post sends body to the embeddings endpoint with the transport's own retries and returns the
// body of the first 2xx answer.
func (b *Backend) Post(ctx context.Context, body []byte) ([]byte, error) { return b.post(ctx, body) }

func isTransient(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code >= 500 || se.Code == 408 || se.Code == 409 || se.Code == 425 || se.Code == 429
	}
	var ce *ConnectionError
	return errors.As(err, &ce)
}

// callWithRetry retries transient failures of call under the backend's policy: at most
// MaxRetries extra attempts, and no more than BudgetSeconds spent on failed attempts and sleeps.
func callWithRetry[T any](ctx context.Context, b *Backend, call func() (T, error)) (T, error) {
	attempts := b.Retry.MaxRetries + 1
	remaining := max(0, b.Retry.BudgetSeconds)
	for attempt := 0; ; attempt++ {
		started := clock.MonoNow()
		v, err := call()
		if err == nil {
			return v, nil
		}
		remaining = max(0, remaining-clock.Since(started).Seconds())
		if !isTransient(err) || attempt >= attempts-1 || remaining <= 0 {
			return v, err
		}
		backoff := min(b.Retry.InitialBackoff*math.Pow(2, float64(attempt)), b.Retry.MaxBackoff)
		sleepFor := min(backoff*(0.8+0.4*b.random()), remaining)
		remaining = max(0, remaining-sleepFor)
		if err := b.sleep(ctx, seconds(sleepFor)); err != nil {
			return v, err
		}
	}
}

// embedDimension posts body to the embeddings endpoint with the transport's own retries and
// returns the length of the first vector.
func (b *Backend) embedDimension(ctx context.Context, body []byte) (int, error) {
	resp, err := b.post(ctx, body)
	if err != nil {
		return 0, err
	}
	var out struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return 0, &ResponseError{Msg: "embeddings response: " + err.Error()}
	}
	if len(out.Data) == 0 {
		return 0, &ResponseError{Msg: "No embedding data received"}
	}
	var s string
	if err := json.Unmarshal(out.Data[0].Embedding, &s); err == nil {
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return 0, &ResponseError{Msg: "embeddings response: " + err.Error()}
		}
		if len(raw)%4 != 0 {
			return 0, &ResponseError{Msg: "buffer size must be a multiple of element size"}
		}
		return len(raw) / 4, nil
	}
	var vec []json.RawMessage
	if err := json.Unmarshal(out.Data[0].Embedding, &vec); err != nil {
		return 0, &ResponseError{Msg: "embeddings response: " + err.Error()}
	}
	return len(vec), nil
}

func (b *Backend) endpoint() string {
	u := b.BaseURL
	if !strings.HasSuffix(u, "/") {
		u += "/"
	}
	u += "embeddings"
	if len(b.DefaultQuery) > 0 {
		q := make([]string, len(b.DefaultQuery))
		for i, kv := range b.DefaultQuery {
			q[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
		}
		u += "?" + strings.Join(q, "&")
	}
	return u
}

func (b *Backend) post(ctx context.Context, body []byte) ([]byte, error) {
	for retries := 0; ; retries++ {
		remaining := b.MaxRetries - retries
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint(), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		token, err := azureauth.Key(ctx, b.APIKey)
		if err != nil {
			return nil, err
		}
		if b.Login != nil {
			token, _ = b.Login.Token()
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, err := b.client().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if remaining > 0 {
				if err := b.sleep(ctx, b.transportDelay(retries, nil)); err != nil {
					return nil, err
				}
				continue
			}
			var ne interface{ Timeout() bool }
			return nil, &ConnectionError{Timeout: errors.As(err, &ne) && ne.Timeout(), Err: err}
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			if remaining > 0 {
				if err := b.sleep(ctx, b.transportDelay(retries, nil)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, &ConnectionError{Err: err}
		}
		if resp.StatusCode < 400 {
			return data, nil
		}
		if remaining > 0 && b.shouldRetry(resp) {
			if err := b.sleep(ctx, b.transportDelay(retries, resp.Header)); err != nil {
				return nil, err
			}
			continue
		}
		return nil, statusError(resp.StatusCode, data)
	}
}

func (b *Backend) shouldRetry(resp *http.Response) bool {
	if ra, ok := b.retryAfter(resp.Header); ok && !math.IsInf(ra, 0) && !math.IsNaN(ra) && ra > maxRetryAfter {
		return false
	}
	switch resp.Header.Get("x-should-retry") {
	case "true":
		return true
	case "false":
		return false
	}
	c := resp.StatusCode
	return c == 408 || c == 409 || c == 429 || c >= 500
}

func (b *Backend) transportDelay(retriesTaken int, h http.Header) time.Duration {
	if ra, ok := b.retryAfter(h); ok && !math.IsInf(ra, 0) && !math.IsNaN(ra) && ra > 0 && ra <= maxRetryAfter {
		return seconds(ra)
	}
	n := min(retriesTaken, 1000)
	d := min(transportInitialDelay*math.Pow(2, float64(n)), transportMaxDelay) * (1 - 0.25*b.random())
	return seconds(max(d, 0))
}

func (b *Backend) retryAfter(h http.Header) (float64, bool) {
	if h == nil {
		return 0, false
	}
	for _, hd := range []struct {
		name    string
		divisor float64
	}{{"retry-after-ms", 1000}, {"retry-after", 1}} {
		vals, ok := h[http.CanonicalHeaderKey(hd.name)]
		if !ok || len(vals) == 0 {
			continue
		}
		v := strings.TrimSpace(vals[0])
		f, err := strconv.ParseFloat(strings.ReplaceAll(v, "_", ""), 64)
		if err != nil {
			var ne *strconv.NumError
			if errors.As(err, &ne) && errors.Is(ne.Err, strconv.ErrRange) && math.IsInf(f, 0) {
				return maxRetryAfter + 1, true
			}
			continue
		}
		return f / hd.divisor, true
	}
	t, err := http.ParseTime(h.Get("retry-after"))
	if err != nil {
		return 0, false
	}
	return t.Sub(b.now()).Seconds(), true
}

func statusError(code int, data []byte) *StatusError {
	msg := fmt.Sprintf("Error code: %d", code)
	var errCode string
	var body any
	if json.Unmarshal(bytes.TrimSpace(data), &body) == nil {
		if m, ok := body.(map[string]any); ok {
			var inner any = m
			if e, ok := m["error"]; ok {
				inner = e
			}
			if im, ok := inner.(map[string]any); ok {
				if s, ok := im["message"].(string); ok && s != "" {
					msg += " - " + s
				}
				errCode, _ = im["code"].(string)
			}
		}
	}
	return &StatusError{Code: code, Message: msg, ErrCode: errCode}
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
