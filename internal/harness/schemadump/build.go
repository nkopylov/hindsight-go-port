package schemadump

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema/ddl"
)

// Render renders one DDL template for p.
type Render func(p ddl.Params) (string, error)

// Build creates the schemas in the empty database at dbURL from the templates: the extensions in
// public, then each schema in turn; the first is the configured one (routines, DocFK). It returns
// the canonical dump after the first schema and after all of them.
func Build(ctx context.Context, pgBin, dbURL string, dim int, schemas []string, objects, routines Render) (first, all []byte, err error) {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, ext := range []string{"vector", "pg_trgm", "btree_gin"} {
		if _, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+ext+" WITH SCHEMA public"); err != nil {
			return nil, nil, err
		}
	}
	for i, s := range schemas {
		p := ddl.Params{Schema: pgx.Identifier{s}.Sanitize(), Dim: dim, DocFK: i == 0}
		sql := "CREATE SCHEMA IF NOT EXISTS " + p.Schema + ";\n"
		if i == 0 {
			r, err := routines(p)
			if err != nil {
				return nil, nil, err
			}
			sql += r
		}
		o, err := objects(p)
		if err != nil {
			return nil, nil, err
		}
		if _, err := conn.Exec(ctx, sql+o); err != nil {
			return nil, nil, fmt.Errorf("schema %s: %w", s, err)
		}
		raw, err := Run(ctx, pgBin, dbURL)
		if err != nil {
			return nil, nil, err
		}
		c, err := Canonical(raw, nil)
		if err != nil {
			return nil, nil, err
		}
		if i == 0 {
			first = c
		}
		all = c
	}
	return first, all, nil
}
