// Package fq names tables and routines with their schema. The tenant schema of a request
// travels in the context; without one the configured schema applies. Schema names are always
// quoted (DV-07).
package fq

import (
	"context"
	"fmt"
	"strings"
)

// StoreTables are owned by the memories store (internal/store/pg): only StoreTable and
// StoreTableExplicit may name them.
var StoreTables = map[string]bool{
	"memory_units":             true,
	"memory_links":             true,
	"unit_entities":            true,
	"documents":                true,
	"chunks":                   true,
	"entities":                 true,
	"entity_cooccurrences":     true,
	"invalidated_memory_units": true,
}

// StoreTableAccessError is the panic value when code outside the store names a store table.
type StoreTableAccessError struct{ Table string }

func (e StoreTableAccessError) Error() string {
	return fmt.Sprintf("'%s' belongs to the memories store; go through get_memories() instead of SQL (#4969)", e.Table)
}

type schemaKey struct{}

// WithSchema returns ctx carrying the tenant schema of the current operation.
func WithSchema(ctx context.Context, schema string) context.Context {
	return context.WithValue(ctx, schemaKey{}, schema)
}

// CurrentSchema is the schema ctx carries, or "" when no caller was authenticated on it.
func CurrentSchema(ctx context.Context) string {
	s, _ := ctx.Value(schemaKey{}).(string)
	return s
}

// Names resolves names against the configured schema (HINDSIGHT_API_DATABASE_SCHEMA).
type Names struct {
	Configured string
}

// Schema is the context's tenant schema, else the configured one.
func (n Names) Schema(ctx context.Context) string {
	if s, ok := ctx.Value(schemaKey{}).(string); ok {
		return s
	}
	return n.Configured
}

// Table is "schema".table in the current schema; it panics for a store table.
func (n Names) Table(ctx context.Context, table string) string {
	guard(table)
	return n.StoreTable(ctx, table)
}

// StoreTable is Table without the guard, for the memories store only.
func (n Names) StoreTable(ctx context.Context, table string) string {
	return Quote(n.Schema(ctx)) + "." + table
}

// Routine names a cross-tenant routine: it lives in the configured schema whatever the
// context says.
func (n Names) Routine(name string) string {
	s := n.Configured
	if s == "" {
		s = "public"
	}
	return Quote(s) + "." + name
}

// TableExplicit is "schema".table for an explicit schema, or the bare table when schema is
// empty; it panics for a store table.
func TableExplicit(table, schema string) string {
	guard(table)
	return StoreTableExplicit(table, schema)
}

// StoreTableExplicit is TableExplicit without the guard, for the memories store only.
func StoreTableExplicit(table, schema string) string {
	if schema == "" {
		return table
	}
	return Quote(schema) + "." + table
}

// Quote is a double-quoted SQL identifier.
func Quote(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func guard(table string) {
	if StoreTables[table] {
		panic(StoreTableAccessError{Table: table})
	}
}
