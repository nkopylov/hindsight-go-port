package replay

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Upstream answers requests the store cannot serve (record modes).
type Upstream interface {
	// Do posts body to path (e.g. "/chat/completions") and returns the final answer.
	Do(ctx context.Context, path string, body []byte) (*UpstreamResponse, error)
}

// UpstreamResponse is an upstream answer with only the headers worth recording.
type UpstreamResponse struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

// HTTPUpstream forwards to an OpenAI-compatible base URL, retrying transient failures
// itself so retries never reach the server under test (14 §7.5).
type HTTPUpstream struct {
	BaseURL     string // e.g. https://openrouter.ai/api/v1
	APIKey      string // from the proxy's env only; never recorded
	Client      *http.Client
	MaxAttempts int
	Backoff     time.Duration
}

func (u *HTTPUpstream) Do(ctx context.Context, path string, body []byte) (*UpstreamResponse, error) {
	client := u.Client
	if client == nil {
		client = http.DefaultClient
	}
	attempts := max(u.MaxAttempts, 1)
	var lastErr error
	for i := range attempts {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(u.Backoff << (i - 1)):
			}
		}
		resp, err := u.once(ctx, client, path, body)
		if err == nil && resp.Status != http.StatusTooManyRequests && resp.Status < 500 {
			return resp, nil
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("upstream status %d: %.400s", resp.Status, resp.Body)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("upstream failed after %d attempts: %w", attempts, lastErr)
}

func (u *HTTPUpstream) once(ctx context.Context, client *http.Client, path string, body []byte) (*UpstreamResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(u.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if u.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+u.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &UpstreamResponse{Status: resp.StatusCode, Headers: keptHeaders(resp.Header), Body: data}, nil
}

// keptHeaders selects content-type, retry-after and x-ratelimit-* (14 §7.8).
func keptHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		lk := strings.ToLower(k)
		if lk == "content-type" || lk == "retry-after" || strings.HasPrefix(lk, "x-ratelimit-") {
			out[lk] = strings.Join(v, ", ")
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
