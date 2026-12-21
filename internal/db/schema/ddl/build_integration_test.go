//go:build integration

package ddl_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/schemadump"
)

// Schemas bootstrapped from the embedded templates and taken through the embedded migration chain
// dump exactly like the reference-migrated ones in testdata/schema (public alone, then public +
// tenant_a).
func TestTemplatesBuildReferenceSchemas(t *testing.T) {
	admin := os.Getenv("HS_PG_URL")
	if admin == "" {
		t.Skip("HS_PG_URL not set")
	}
	pgBin, err := pgctl.FindBinDir()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, dim := range []int{384, 1536} {
		t.Run(fmt.Sprint(dim), func(t *testing.T) {
			db := fmt.Sprintf("ddl_build_test_%d", dim)
			ident := pgx.Identifier{db}.Sanitize()
			if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = conn.Exec(ctx, "DROP DATABASE "+ident) }()
			u, err := url.Parse(admin)
			if err != nil {
				t.Fatal(err)
			}
			u.Path = "/" + db
			dumps := make([][]byte, 2)
			for i, s := range []string{"public", "tenant_a"} {
				if _, err := schema.Startup(ctx, u.String(), schema.Options{Schemas: []string{s}, Configured: "public", Dim: dim, RunMigrations: true}); err != nil {
					t.Fatal(err)
				}
				raw, err := schemadump.Run(ctx, pgBin, u.String())
				if err == nil {
					dumps[i], err = schemadump.Canonical(raw, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			first, all := dumps[0], dumps[1]
			for name, got := range map[string][]byte{fmt.Sprintf("py-%d", dim): first, fmt.Sprintf("py-%d-tenant_a", dim): all} {
				want, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "testdata", "schema", name+".canon.sql"))
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Errorf("%s: canonical dump of the built database differs", name)
				}
			}
		})
	}
}
