// Package pg is the memories store on Postgres: the only package that names the store tables
// (fq.StoreTables). One file per store module: banks, documents, curation, counts, writes,
// graph, ops.
package pg

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
)

// ValueError is a Python ValueError raised by the store; Msg is str(e).
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// TypeError is a Python TypeError raised by the store; Msg is str(e).
type TypeError struct{ Msg string }

func (e *TypeError) Error() string { return e.Msg }

// Store builds and runs the store's SQL against the request's schema.
type Store struct {
	Names fq.Names
}

func New(names fq.Names) *Store { return &Store{Names: names} }

// Table is "schema".table in the context's schema; store tables included.
func (s *Store) Table(ctx context.Context, table string) string {
	return s.Names.StoreTable(ctx, table)
}

// TableExplicit is "schema".table for an explicit schema, or the bare table when schema is empty.
func TableExplicit(table, schema string) string {
	return fq.StoreTableExplicit(table, schema)
}
