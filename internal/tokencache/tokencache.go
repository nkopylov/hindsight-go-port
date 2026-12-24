// Package tokencache keeps an access token and renews it before it ends.
package tokencache

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// Token is an access token. From Renew on a new one is asked for; until Expires the old one serves when that fails.
type Token struct {
	Value          string
	Renew, Expires time.Time
}

// Cache gives the token of Fetch. Callers at the same time share one fetch.
type Cache struct {
	Fetch func(context.Context) (Token, error)
	// Pause is the time after a failed renewal in which the old token serves without another attempt.
	Pause time.Duration

	mu      sync.Mutex
	token   Token
	failed  time.Time
	running *fetch
}

type fetch struct {
	done  chan struct{}
	token Token
	err   error
}

// Get is a token that is still good. A fetch does not end with the call that began it: others may wait for it.
func (c *Cache) Get(ctx context.Context) (string, error) {
	c.mu.Lock()
	now, token := clock.Real{}.Now(), c.token
	usable := token.Value != "" && now.Before(token.Expires)
	if usable && (now.Before(token.Renew) || c.running != nil || now.Sub(c.failed) < c.Pause) {
		c.mu.Unlock()
		return token.Value, nil
	}
	f := c.running
	if f == nil {
		f = &fetch{done: make(chan struct{})}
		c.running = f
		go c.run(context.WithoutCancel(ctx), f)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-f.done:
	}
	if f.err != nil && usable {
		slog.WarnContext(ctx, fmt.Sprintf("Access token not renewed, the old one serves for %ds more: %v", int(token.Expires.Sub(now).Seconds()), f.err))
		return token.Value, nil
	}
	return f.token.Value, f.err
}

func (c *Cache) run(ctx context.Context, f *fetch) {
	f.token, f.err = c.Fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.err == nil {
		c.token = f.token
	} else {
		c.failed = clock.Real{}.Now()
	}
	c.running = nil
	close(f.done)
}
