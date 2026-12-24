//go:build integration

package worker

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
)

// TestSupabaseSchemas finds the schemas of Supabase's users in the database and no others.
func TestSupabaseSchemas(t *testing.T) {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dbtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const id = "_a1b2c3d4_e5f6_7890_abcd_ef123456789"
	for name, table := range map[string]bool{"Supa_it" + id + "0": true, "Supa_it" + id + "1": true, "Supa_it" + id + "2": false,
		"supa_it" + id + "0": true, "Supa_it_x" + id + "0": true, "Supa_it" + id: true, "Supa_it" + id + "00": true, "Supa_it_ada": true} {
		sql := "CREATE SCHEMA " + pgx.Identifier{name}.Sanitize()
		if table {
			sql += " CREATE TABLE async_operations (id int)"
		}
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	a, err := apikey.FromEnv([]string{"HINDSIGHT_API_TENANT_EXTENSION=hindsight_ext_supabase_tenant:SupabaseTenantExtension",
		"HINDSIGHT_API_TENANT_SUPABASE_URL=https://x.supabase.co", "HINDSIGHT_API_TENANT_SCHEMA_PREFIX=Supa_it"}, "public")
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.(*apikey.Supabase).Schemas(ctx, tx, "base")
	if want := []string{"base", "Supa_it" + id + "0", "Supa_it" + id + "1"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v, want %v", got, err, want)
	}
}
