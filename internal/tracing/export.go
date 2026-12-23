package tracing

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

const (
	maxTries        = 6
	maxRequestBytes = 64 << 20
	shutdownTimeout = 30 * time.Second
	repeatWindow    = 20 * time.Second
)

// exporter posts batches to the collector.
type exporter struct {
	url         string
	header      http.Header
	timeout     time.Duration
	compression string
	client      *http.Client
	stop        chan struct{} // closed when a shutdown has run out of time

	last   string
	lastAt time.Time
}

// logOnce drops a message that repeats the one before it within repeatWindow: a dead collector fails every batch.
func (e *exporter) logOnce(level slog.Level, key, msg string) {
	if key == e.last && clock.Since(e.lastAt) < repeatWindow {
		return
	}
	e.last, e.lastAt = key, clock.MonoNow()
	slog.Log(context.Background(), level, msg)
}

func (e *exporter) compress(data []byte) []byte {
	var buf bytes.Buffer
	var w io.WriteCloser
	switch e.compression {
	case "gzip":
		w = gzip.NewWriter(&buf)
	case "deflate":
		w = zlib.NewWriter(&buf)
	default:
		return data
	}
	_, _ = w.Write(data)
	_ = w.Close()
	return buf.Bytes()
}

func (e *exporter) post(ctx context.Context, data []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header = e.header
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return resp, nil
}

// send posts one batch; a transient failure is retried within the timeout, which covers all the tries.
func (e *exporter) send(data []byte) {
	if len(data) > maxRequestBytes {
		e.logOnce(slog.LevelWarn, "size", fmt.Sprintf("Dropping span batch: serialized size %d bytes exceeds max_request_size %d bytes.",
			len(data), maxRequestBytes))
		return
	}
	data = e.compress(data)
	ctx, cancel := context.WithTimeout(context.Background(), e.timeout)
	defer cancel()
	go func() {
		select {
		case <-e.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	deadline, _ := ctx.Deadline()
	for try := 0; ; try++ {
		resp, err := e.post(ctx, data)
		if err != nil && ctx.Err() == nil {
			resp, err = e.post(ctx, data) // a pooled connection may have gone stale
		}
		backoff := time.Duration(math.Exp2(float64(try)) * (0.8 + 0.4*rand.Float64()) * float64(time.Second))
		code, reason, retry := "None", "", false
		if err != nil {
			reason, retry = err.Error(), !errors.Is(err, context.DeadlineExceeded)
		} else {
			if resp.StatusCode < 400 {
				return
			}
			code, reason = strconv.Itoa(resp.StatusCode), http.StatusText(resp.StatusCode)
			switch resp.StatusCode {
			case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				retry = true
				if d, ok := retryAfter(resp.Header.Get("Retry-After")); ok {
					backoff = d
				}
			}
		}
		switch {
		case !retry:
			e.logOnce(slog.LevelError, "failed", fmt.Sprintf("Failed to export spans batch code: %s, reason: %s", code, reason))
			return
		case try+1 == maxTries || backoff > -clock.Since(deadline):
			e.logOnce(slog.LevelError, "timeout", "Failed to export spans batch due to timeout, max retries or shutdown.")
			return
		}
		e.logOnce(slog.LevelWarn, "transient", fmt.Sprintf("Transient error %s encountered while exporting spans batch, retrying in %.2fs.",
			reason, backoff.Seconds()))
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
	}
}

// retryAfter reads delay-seconds or an HTTP date.
func retryAfter(v string) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		if math.IsNaN(s) || s > math.MaxInt32 {
			return 0, false
		}
		return time.Duration(max(s, 0) * float64(time.Second)), true
	}
	t, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	return max(-clock.Since(t), 0), true
}

// batcher queues finished spans and exports them from its own goroutine: every delay, and as soon as a batch is full.
// A full queue drops its oldest span.
type batcher struct {
	delay    time.Duration
	maxQueue int
	maxBatch int
	export   func([]*Span)
	stopNow  func()

	mu     sync.Mutex
	queue  []*Span
	closed bool
	warned time.Time

	wake chan struct{}
	quit chan struct{}
	done chan struct{}
}

func (b *batcher) start() {
	b.wake, b.quit, b.done = make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	go b.run()
}

func (b *batcher) emit(s *Span) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if len(b.queue) >= b.maxQueue {
		if b.warned.IsZero() || clock.Since(b.warned) >= repeatWindow {
			b.warned = clock.MonoNow()
			slog.Warn("Queue full, dropping Span.")
		}
		b.queue[0] = nil
		b.queue = b.queue[1:]
	}
	b.queue = append(b.queue, s)
	if len(b.queue) >= b.maxBatch {
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
}

// take removes the next batch, one below maxBatch only when partial.
func (b *batcher) take(partial bool) []*Span {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := min(len(b.queue), b.maxBatch)
	if n == 0 || n < b.maxBatch && !partial {
		return nil
	}
	batch := b.queue[:n:n]
	if b.queue = b.queue[n:]; len(b.queue) == 0 {
		b.queue = nil
	}
	return batch
}

func (b *batcher) run() {
	defer close(b.done)
	for {
		partial, last := false, false
		select {
		case <-b.wake:
		case <-time.After(b.delay):
			partial = true
		case <-b.quit:
			partial, last = true, true
		}
		for batch := b.take(partial); batch != nil; batch = b.take(last) {
			b.export(batch)
		}
		if last {
			return
		}
	}
}

// shutdown exports what is queued, for at most timeout.
func (b *batcher) shutdown(timeout time.Duration) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.mu.Unlock()
	close(b.quit)
	select {
	case <-b.done:
	case <-time.After(timeout):
		b.mu.Lock()
		b.queue = nil
		b.mu.Unlock()
		b.stopNow()
		slog.Warn(fmt.Sprintf("Failed to shut down tracing cleanly: spans still in flight after %gs", timeout.Seconds()))
	}
}
