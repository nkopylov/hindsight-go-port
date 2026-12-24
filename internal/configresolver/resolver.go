// Package configresolver resolves a bank's configuration (global env config, then the bank's
// banks.config overrides; tenants add none) and validates, persists and resets those overrides.
package configresolver

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Cache is the per-process cache of a bank's raw banks.config column. GetOrLoad must not cache
// an empty result.
type Cache interface {
	GetOrLoad(ctx context.Context, bankID string, load func(ctx context.Context) ([]byte, error)) ([]byte, error)
	Invalidate(ctx context.Context, bankID string)
}

// Resolver resolves and stores bank configuration.
type Resolver struct {
	db     *pool.Pool
	names  fq.Names
	static *config.StaticConfig
	global map[string]any // configurable field -> JSON-decoded value from the env config

	// Cache, when set, serves cached reads of banks.config.
	Cache Cache
	// DefaultTemplateUpdates, when set, returns the config updates of the default bank template
	// (nil when there is none or it is invalid); ValidateForBank validates against it for banks
	// that do not exist yet.
	DefaultTemplateUpdates func() *pyjson.OrderedMap

	tenantConfig plugin.TenantConfig
	tenantFields plugin.TenantConfigFields
}

// New returns a resolver over cfg's values for the banks table of names.
func New(cfg *config.Config, db *pool.Pool, names fq.Names) *Resolver {
	values := cfg.Values()
	global := make(map[string]any, len(fieldTypes))
	for _, f := range fieldTypes {
		global[f.name] = pyValue(values[f.name])
	}
	return &Resolver{db: db, names: names, static: &cfg.Static, global: global}
}

// Resolved is a bank's resolved configuration.
type Resolved struct {
	Static *config.StaticConfig
	values map[string]any
}

// Get returns a configurable field's JSON-decoded value (shared: do not modify).
func (r *Resolved) Get(name string) any { return r.values[name] }

// With is r with one configurable field replaced.
func (r *Resolved) With(name string, v any) *Resolved {
	values := maps.Clone(r.values)
	values[name] = v
	return &Resolved{Static: r.Static, values: values}
}

// Public is the API view: every configurable, non-credential field, containers copied.
func (r *Resolved) Public() *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, f := range publicOrder {
		out.Set(f, deepCopy(r.values[f]))
	}
	return out
}

// Resolve is resolve_full_config: the global configuration with the bank's overrides applied.
// A stored override that breaks the chunking constraints is a ValueError.
func (r *Resolver) Resolve(ctx context.Context, bankID string, cached bool) (*Resolved, error) {
	overrides, err := r.LoadOverrides(ctx, bankID, cached)
	if err != nil {
		return nil, err
	}
	values := withOverrides(r.base(ctx), overrides)
	if err := r.validateChunking(values); err != nil {
		return nil, err
	}
	return &Resolved{Static: r.static, values: values}, nil
}

// BankConfig is get_bank_config: the bank's resolved public configuration.
func (r *Resolver) BankConfig(ctx context.Context, bankID string, cached bool) (*pyjson.OrderedMap, error) {
	res, err := r.Resolve(ctx, bankID, cached)
	if err != nil {
		return nil, err
	}
	return res.Public(), nil
}

// BankConfigs is the batch form of BankConfig for many banks, read in one query and without the
// chunking check. A bank without overrides maps to the global configuration.
func (r *Resolver) BankConfigs(ctx context.Context, bankIDs []string) (map[string]*pyjson.OrderedMap, error) {
	out := map[string]*pyjson.OrderedMap{}
	if len(bankIDs) == 0 {
		return out, nil
	}
	overrides, err := r.loadOverridesMany(ctx, bankIDs)
	if err != nil {
		return nil, err
	}
	base := (&Resolved{values: r.base(ctx)}).Public()
	for _, id := range bankIDs {
		m := copyMap(base)
		if o := overrides[id]; o != nil {
			for k, v := range o.All() {
				if configurable[k] && !credential[k] {
					m.Set(k, v)
				}
			}
		}
		out[id] = m
	}
	return out, nil
}

// LoadOverrides is the bank's active stored overrides: normalized keys, configurable fields
// only, tombstones dropped, values coerced to their field types. A failed read yields none.
func (r *Resolver) LoadOverrides(ctx context.Context, bankID string, cached bool) (*pyjson.OrderedMap, error) {
	read := func(ctx context.Context) ([]byte, error) {
		raw, err := r.readConfig(ctx, bankID)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to load bank config for "+bankID+": "+err.Error())
			return nil, nil
		}
		return raw, nil
	}
	var raw []byte
	var err error
	if cached && r.Cache != nil {
		raw, err = r.Cache.GetOrLoad(ctx, bankID, read)
	} else {
		raw, err = read(ctx)
	}
	if err != nil {
		return nil, err
	}
	return r.activeOverrides(bankID, raw)
}

// BankConfigSQL reads one bank's stored config overrides from the banks table.
func BankConfigSQL(banks string) string {
	return `
                        SELECT config FROM ` + banks + ` WHERE bank_id = $1
                        `
}

func (r *Resolver) readConfig(ctx context.Context, bankID string) ([]byte, error) {
	c, err := r.db.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Release()
	var raw []byte
	err = c.QueryRow(ctx, BankConfigSQL(r.names.Table(ctx, "banks")), bankID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return raw, err
}

func (r *Resolver) loadOverridesMany(ctx context.Context, bankIDs []string) (map[string]*pyjson.OrderedMap, error) {
	out := map[string]*pyjson.OrderedMap{}
	err := func() error {
		c, err := r.db.Acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		rows, err := c.Query(ctx, `
                    SELECT bank_id, config FROM `+r.names.Table(ctx, "banks")+` WHERE bank_id = ANY($1)
                    `, bankIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var raw []byte
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			o, err := r.activeOverrides(id, raw)
			if err != nil {
				return err
			}
			if o.Len() > 0 {
				out[id] = o
			}
		}
		return rows.Err()
	}()
	if err != nil {
		slog.ErrorContext(ctx, "Failed to bulk-load bank configs: "+err.Error())
	}
	return out, nil
}

// activeOverrides parses a stored banks.config value (JSON text, nil for none). Only a JSON
// object is a config; any other stored value, falsy ones included, is an AttributeError.
func (r *Resolver) activeOverrides(bankID string, raw []byte) (*pyjson.OrderedMap, error) {
	out := pyjson.NewOrderedMap()
	if len(raw) == 0 {
		return out, nil
	}
	v, err := pyjson.Loads(raw)
	if err != nil {
		return nil, err
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, &pyval.Exception{Class: "AttributeError", Msg: "'" + pyval.TypeName(v) + "' object has no attribute 'items'"}
	}
	for k, x := range NormalizeDict(m).All() {
		if configurable[k] && x != nil {
			out.Set(k, x)
		}
	}
	return coerceStored(bankID, out, ""), nil
}

// coerceStored makes stored overrides safe to use: a value of the wrong type in a string field
// becomes its JSON text, in any other field it is dropped; retain strategies are coerced too.
func coerceStored(bankID string, overrides *pyjson.OrderedMap, where string) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for k, v := range overrides.All() {
		types, ok := typesOf[k]
		if !ok || v == nil || valueMatchesType(v, types) {
			out.Set(k, v)
			continue
		}
		if slices.Contains(types, "str") {
			out.Set(k, pyval.Dumps(v, false))
			slog.Warn("Bank " + bankID + " config field '" + k + "'" + where + " holds a " + pyval.TypeName(v) +
				" but is a string field; using its JSON encoding. Re-save this field as a string to silence this warning.")
			continue
		}
		slog.Warn("Bank " + bankID + " config field '" + k + "'" + where + " holds a " + pyval.TypeName(v) + " but must be " +
			describeTypes(types) + "; ignoring the override and falling back to the server default.")
	}
	if strategies, ok := out.Get("retain_strategies"); ok {
		if sm, ok := strategies.(*pyjson.OrderedMap); ok {
			coerced := pyjson.NewOrderedMap()
			for name, s := range sm.All() {
				if m, ok := s.(*pyjson.OrderedMap); ok {
					coerced.Set(name, coerceStored(bankID, m, " in retain strategy "+pyval.Repr(name)))
				} else {
					coerced.Set(name, s)
				}
			}
			out.Set("retain_strategies", coerced)
		}
	}
	return out
}

// conflictError is a validated update for a bank that no longer exists.
func conflictError(bankID string) error {
	return pyval.ValueError("Cannot update config for bank '" + bankID + "': the bank does not exist")
}

// Persist merges validated overrides into the bank's config. The bank row stays locked while
// the cross-field constraints are re-checked against its committed overrides.
func (r *Resolver) Persist(ctx context.Context, bankID string, v *Validated) error {
	err := r.db.Transaction(ctx, func(ctx context.Context, c *tx.Conn) error {
		var raw []byte
		err := c.QueryRow(ctx, `
                SELECT config FROM `+r.names.Table(ctx, "banks")+` WHERE bank_id = $1 FOR UPDATE
                `, bankID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return conflictError(bankID)
		}
		if err != nil {
			return err
		}
		if v.parent != nil {
			current, err := r.activeOverrides(bankID, raw)
			if err != nil {
				return err
			}
			if err := r.validateProjected(v.parent, current, v.Updates); err != nil {
				return err
			}
		}
		_, err = c.Exec(ctx, `
                UPDATE `+r.names.Table(ctx, "banks")+`
                SET config = COALESCE(config, '{}'::jsonb) || $1::jsonb,
                    updated_at = now()
                WHERE bank_id = $2
                `, pyval.Dumps(v.Updates, true), bankID)
		return err
	})
	if err != nil {
		return err
	}
	if r.Cache != nil {
		r.Cache.Invalidate(ctx, bankID)
	}
	slog.InfoContext(ctx, "Updated bank config for "+bankID+": "+pyval.ReprStrings(v.Updates.Keys()))
	return nil
}

// Reset removes all of the bank's overrides.
func (r *Resolver) Reset(ctx context.Context, bankID string) error {
	c, err := r.db.Acquire(ctx)
	if err != nil {
		return err
	}
	_, err = c.Exec(ctx, `
                UPDATE `+r.names.Table(ctx, "banks")+`
                SET config = '{}'::jsonb,
                    updated_at = now()
                WHERE bank_id = $1
                `, bankID)
	c.Release()
	if err != nil {
		return err
	}
	if r.Cache != nil {
		r.Cache.Invalidate(ctx, bankID)
	}
	slog.InfoContext(ctx, "Reset bank config for "+bankID+" to defaults")
	return nil
}
