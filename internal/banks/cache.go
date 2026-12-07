package banks

import (
	"container/list"
	"context"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

type cacheKey struct{ schema, key string }

type cacheEntry struct {
	key     cacheKey
	expires time.Time
	value   any
}

type flight struct {
	done  chan struct{}
	value any
	err   error
}

// TTLCache is a per-process cache keyed on (schema, key) with a TTL, an LRU bound and miss
// coalescing. A TTL ≤ 0 disables it: every call runs the loader.
type TTLCache struct {
	ttl  time.Duration
	max  int
	mono func() time.Time

	mu      sync.Mutex
	entries map[cacheKey]*list.Element
	lru     *list.List // front = least recently used
	flights map[cacheKey]*flight
}

// NewTTLCache returns a cache holding values for ttlSeconds, at most maxEntries of them (≤ 0: no
// bound).
func NewTTLCache(ttlSeconds float64, maxEntries int) *TTLCache {
	return &TTLCache{
		ttl:     time.Duration(ttlSeconds * float64(time.Second)),
		max:     max(maxEntries, 0),
		mono:    clock.MonoNow,
		entries: map[cacheKey]*list.Element{},
		lru:     list.New(),
		flights: map[cacheKey]*flight{},
	}
}

// Enabled reports whether values are kept at all.
func (c *TTLCache) Enabled() bool { return c.ttl > 0 }

// GetOrLoad returns the fresh cached value of (schema, key) or runs load; concurrent misses on
// one key share a single load.
func (c *TTLCache) GetOrLoad(ctx context.Context, schema, key string, load func(ctx context.Context) (any, error)) (any, error) {
	if !c.Enabled() {
		return load(ctx)
	}
	k := cacheKey{schema, key}
	c.mu.Lock()
	if v, ok := c.fresh(k); ok {
		c.mu.Unlock()
		return v, nil
	}
	f, waiting := c.flights[k]
	if !waiting {
		f = &flight{done: make(chan struct{})}
		c.flights[k] = f
	}
	c.mu.Unlock()
	if waiting {
		select {
		case <-f.done:
			return f.value, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.value, f.err = load(ctx)
	c.mu.Lock()
	if c.flights[k] == f {
		delete(c.flights, k)
		if f.err == nil {
			c.store(k, f.value)
		}
	}
	c.mu.Unlock()
	close(f.done)
	return f.value, f.err
}

// Invalidate drops (schema, key); a load in flight finishes for its callers but is not stored.
func (c *TTLCache) Invalidate(schema, key string) {
	k := cacheKey{schema, key}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[k]; ok {
		c.lru.Remove(el)
		delete(c.entries, k)
	}
	delete(c.flights, k)
}

func (c *TTLCache) fresh(k cacheKey) (any, bool) {
	el, ok := c.entries[k]
	if !ok {
		return nil, false
	}
	e := el.Value.(*cacheEntry)
	if !e.expires.After(c.mono()) {
		c.lru.Remove(el)
		delete(c.entries, k)
		return nil, false
	}
	c.lru.MoveToBack(el)
	return e.value, true
}

func (c *TTLCache) store(k cacheKey, v any) {
	e := &cacheEntry{key: k, expires: c.mono().Add(c.ttl), value: v}
	if el, ok := c.entries[k]; ok {
		el.Value = e
		c.lru.MoveToBack(el)
	} else {
		c.entries[k] = c.lru.PushBack(e)
	}
	for c.max > 0 && c.lru.Len() > c.max {
		front := c.lru.Front()
		c.lru.Remove(front)
		delete(c.entries, front.Value.(*cacheEntry).key)
	}
}
