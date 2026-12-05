package banks

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

// Info kinds: the bank row parts cached per bank.
const (
	InfoProfile = "profile"
	InfoConfig  = "config"
	InfoKind    = "kind"
)

// InfoCache caches a bank's profile, raw config and kind per (schema, bank). An empty answer
// (no such bank) is never kept, and every bank-row write invalidates.
type InfoCache struct {
	c     *TTLCache
	names fq.Names
}

// GetOrLoad reads kind for bankID through the cache; empty reports a value not worth keeping.
func (ic *InfoCache) GetOrLoad(ctx context.Context, bankID, kind string, load func(ctx context.Context) (any, error), empty func(any) bool) (any, error) {
	schema, key := ic.names.Schema(ctx), kind+":"+bankID
	v, err := ic.c.GetOrLoad(ctx, schema, key, load)
	if err != nil {
		return nil, err
	}
	if empty(v) {
		ic.c.Invalidate(schema, key)
	}
	return v, nil
}

// Invalidate drops the bank's cached kinds; none given drops all three.
func (ic *InfoCache) Invalidate(ctx context.Context, bankID string, kinds ...string) {
	if len(kinds) == 0 {
		kinds = []string{InfoProfile, InfoConfig, InfoKind}
	}
	schema := ic.names.Schema(ctx)
	for _, k := range kinds {
		ic.c.Invalidate(schema, k+":"+bankID)
	}
}

// configCache serves the resolver's raw banks.config reads from the info cache.
type configCache struct{ ic *InfoCache }

func (cc configCache) GetOrLoad(ctx context.Context, bankID string, load func(ctx context.Context) ([]byte, error)) ([]byte, error) {
	v, err := cc.ic.GetOrLoad(ctx, bankID, InfoConfig,
		func(ctx context.Context) (any, error) { return load(ctx) },
		func(v any) bool { b, _ := v.([]byte); return len(b) == 0 })
	b, _ := v.([]byte)
	return b, err
}

func (cc configCache) Invalidate(ctx context.Context, bankID string) {
	cc.ic.Invalidate(ctx, bankID, InfoConfig)
}
