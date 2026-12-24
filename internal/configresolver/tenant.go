package configresolver

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// UseTenant takes the settings per caller and the rights to change settings from a sign-in plugin that has them.
func (r *Resolver) UseTenant(t plugin.Tenant) {
	r.tenantConfig, _ = t.(plugin.TenantConfig)
	r.tenantFields, _ = t.(plugin.TenantConfigFields)
}

func caller(ctx context.Context) plugin.Caller {
	c := apikey.CallerFrom(ctx)
	return plugin.Caller{Schema: c.Schema, TenantID: c.TenantID, KeyID: c.KeyID, Data: c.Data}
}

// base is the server's configuration with the settings of the caller's tenant over it.
func (r *Resolver) base(ctx context.Context) map[string]any {
	if r.tenantConfig == nil {
		return r.global
	}
	settings, err := r.tenantConfig.Config(ctx, caller(ctx))
	if err == nil && len(settings) > 0 {
		var raw []byte
		var over *pyjson.OrderedMap
		if raw, err = json.Marshal(settings); err == nil {
			if over, err = r.activeOverrides("of the tenant", raw); err == nil {
				return withOverrides(r.global, over)
			}
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "Failed to load the tenant's config, so the server's applies", "error", err)
	}
	return r.global
}

// allowed are the fields the caller may see and change in the bank, false for all. A failing plugin allows all, as
// Hindsight does.
func (r *Resolver) allowed(ctx context.Context, bankID string) ([]string, bool) {
	if r.tenantFields == nil {
		return nil, false
	}
	fields, err := r.tenantFields.ConfigFields(ctx, caller(ctx), bankID)
	if err != nil {
		slog.WarnContext(ctx, "Failed to load the permissions for bank "+bankID+", so every field is allowed", "error", err)
		return nil, false
	}
	return fields, fields != nil
}

// Visible is cfg without the fields the caller may not see.
func (r *Resolver) Visible(ctx context.Context, bankID string, cfg *pyjson.OrderedMap) *pyjson.OrderedMap {
	fields, limited := r.allowed(ctx, bankID)
	if !limited {
		return cfg
	}
	out := pyjson.NewOrderedMap()
	for k, v := range cfg.All() {
		if slices.Contains(fields, k) {
			out.Set(k, v)
		}
	}
	return out
}

func (r *Resolver) checkAllowed(ctx context.Context, bankID string, keys []string) error {
	fields, limited := r.allowed(ctx, bankID)
	if !limited {
		return nil
	}
	refused := slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return slices.Contains(fields, k) })
	switch {
	case len(refused) == 0:
		return nil
	case len(fields) == 0:
		return valueErrorf("Not allowed to modify fields: %s. Your permissions do not allow any config modifications.", sortedRepr(refused))
	}
	fields = slices.Sorted(slices.Values(fields))
	return valueErrorf("Not allowed to modify fields: %s. Your permissions allow: %s...", sortedRepr(refused), pyval.ReprStrings(fields[:min(10, len(fields))]))
}
