package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
)

// Retry defaults: 3 retries, equal-jitter backoff from 0.5 s capped at 5 s.
const (
	DefaultMaxRetries = 3
	defaultBaseDelay  = 0.5
	defaultMaxDelay   = 5.0
)

var (
	randFloat = rand.Float64
	sleep     = func(ctx context.Context, d time.Duration) error {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
)

func backoffDelay(attempt int, base, maxDelay float64) time.Duration {
	ceil := min(base*float64(int(1)<<attempt), maxDelay)
	return time.Duration((ceil/2 + randFloat()*ceil/2) * float64(time.Second))
}

// IsRetryable reports a transient failure worth retrying: a deadlock (40P01), too many
// connections (53300), a broken or refused connection, or a timeout (acquire or statement).
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "40P01" || pgErr.Code == "53300"
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, ErrAcquireTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var connErr *pgconn.ConnectError
	var netErr net.Error
	var errno syscall.Errno
	return errors.As(err, &connErr) || errors.As(err, &netErr) || errors.As(err, &errno) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		pgconn.SafeToRetry(err)
}

// IsDeadlock reports that the database aborted the transaction as a deadlock victim.
func IsDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// Retry runs fn and, while it fails with a retryable error, runs it again up to maxRetries
// more times; the last error is returned.
func Retry(ctx context.Context, maxRetries int, fn func(ctx context.Context) error) error {
	return RetryIf(ctx, maxRetries, IsRetryable, fn)
}

// RetryIf is Retry with retryIf choosing which errors run fn again.
func RetryIf(ctx context.Context, maxRetries int, retryIf func(error) bool, fn func(ctx context.Context) error) error {
	var last error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		err := fn(ctx)
		if err == nil {
			return nil
		}
		if !retryIf(err) || ctx.Err() != nil {
			return err
		}
		last = err
		if attempt == maxRetries {
			slog.Error(fmt.Sprintf("Database operation failed after %d attempts: %v", maxRetries+1, err))
			break
		}
		delay := backoffDelay(attempt, defaultBaseDelay, defaultMaxDelay)
		if IsDeadlock(err) {
			slog.Warn(fmt.Sprintf("Deadlock detected during parallel document processing — this is expected and will resolve automatically (attempt %d/%d, retrying in %.1fs)", attempt+1, maxRetries+1, delay.Seconds()))
		} else {
			slog.Warn(fmt.Sprintf("Database operation failed (attempt %d/%d): %v. Retrying in %.1fs...", attempt+1, maxRetries+1, err, delay.Seconds()))
		}
		if err := sleep(ctx, delay); err != nil {
			return err
		}
	}
	return last
}

// RetryTx runs fn in a transaction on a fresh connection, retrying the whole transaction on
// retryable errors (DefaultMaxRetries).
func (p *Pool) RetryTx(ctx context.Context, fn func(ctx context.Context, c *tx.Conn) error) error {
	return Retry(ctx, DefaultMaxRetries, func(ctx context.Context) error { return p.Transaction(ctx, fn) })
}

// AcquireWithRetry retries only the acquire itself on retryable errors (DefaultMaxRetries).
func (p *Pool) AcquireWithRetry(ctx context.Context, slowThreshold time.Duration) (*Conn, error) {
	start := clock.MonoNow()
	var c *Conn
	err := Retry(ctx, DefaultMaxRetries, func(ctx context.Context) error {
		var err error
		c, err = p.Acquire(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	if d := clock.Since(start); slowThreshold > 0 && d > slowThreshold {
		slog.Warn(fmt.Sprintf("[DB POOL] Slow acquire: %.3fs", d.Seconds()))
	}
	return c, nil
}
