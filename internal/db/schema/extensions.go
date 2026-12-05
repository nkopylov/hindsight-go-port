package schema

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

const publicSchema = "public"

// managedExtensions are every extension the reference installs in any code path.
var managedExtensions = []string{"vector", "vectorscale", "vchord", "alloydb_scann", "pg_trgm", "btree_gin", "vchord_bm25", "pg_textsearch", "pg_search", "pgroonga"}

type installedExt struct {
	schema      string
	relocatable bool
}

func installedExtension(ctx context.Context, conn *pgx.Conn, name string) (*installedExt, error) {
	var e installedExt
	err := conn.QueryRow(ctx, "SELECT n.nspname, e.extrelocatable FROM pg_extension e "+
		"JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = $1", name).Scan(&e.schema, &e.relocatable)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// createExtension installs an absent extension with the search path pinned to public, so it
// never lands in a tenant schema; the session's search_path is restored afterwards.
func createExtension(ctx context.Context, conn *pgx.Conn, name string, cascade bool) error {
	if e, err := installedExtension(ctx, conn, name); err != nil {
		return err
	} else if e != nil {
		slog.Debug(fmt.Sprintf("Extension %s is already installed; skipping CREATE EXTENSION", name))
		return nil
	}
	var previous string
	if err := conn.QueryRow(ctx, "SELECT current_setting('search_path')").Scan(&previous); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "SELECT set_config('search_path', $1, false)", publicSchema); err != nil {
		return err
	}
	suffix := ""
	if cascade {
		suffix = " CASCADE"
	}
	_, err := conn.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+name+suffix)
	if _, rerr := conn.Exec(context.WithoutCancel(ctx), "SELECT set_config('search_path', $1, false)", previous); rerr != nil {
		slog.Debug(fmt.Sprintf("Could not restore search_path after creating extension %s", name))
	}
	return err
}

// relocateExtensionToPublic moves a misplaced relocatable extension into public; a failure is
// logged and ignored.
func relocateExtensionToPublic(ctx context.Context, conn *pgx.Conn, name string) error {
	e, err := installedExtension(ctx, conn, name)
	if err != nil || e == nil || e.schema == publicSchema {
		return err
	}
	if !e.relocatable {
		slog.Debug(fmt.Sprintf("Extension %s is not relocatable; leaving it in schema '%s'", name, e.schema))
		return nil
	}
	slog.Warn(fmt.Sprintf("Extension %s is installed in schema '%s' instead of '%s'; relocating so the runtime can resolve its operators and types.", name, e.schema, publicSchema))
	if _, err := conn.Exec(ctx, "ALTER EXTENSION "+name+` SET SCHEMA "`+publicSchema+`"`); err != nil {
		slog.Warn(fmt.Sprintf("Could not relocate extension %s from '%s' to '%s': %v. Continuing; queries that rely on it may fail until it is moved by an administrator.", name, e.schema, publicSchema, err))
		return nil
	}
	slog.Info(fmt.Sprintf("Extension %s relocated to the %s schema", name, publicSchema))
	return nil
}

// bootstrapVectorExtension makes sure pgvector is installed in public and moves any managed
// extension a tenant schema holds into public.
func bootstrapVectorExtension(ctx context.Context, conn *pgx.Conn) error {
	slog.Debug("Checking pgvector extension availability...")
	e, err := installedExtension(ctx, conn, "vector")
	if err != nil {
		return err
	}
	if e == nil {
		slog.Info("pgvector extension not found, attempting to install...")
		if cerr := createExtension(ctx, conn, "vector", false); cerr != nil {
			existing, err := installedExtension(ctx, conn, "vector")
			if err != nil {
				return err
			}
			if existing == nil {
				slog.Error(fmt.Sprintf("pgvector extension is not installed and cannot be installed: %v. Please ensure pgvector is installed by a database administrator. See: https://github.com/pgvector/pgvector#installation", cerr))
				return RefError("pgvector extension is required but not installed. Please install it with: CREATE EXTENSION vector;")
			}
			slog.Warn(fmt.Sprintf("Could not install pgvector extension (permission denied?), but extension exists in '%s' schema. Continuing...", existing.schema))
		} else {
			slog.Info("pgvector extension installed in public schema")
		}
	}
	if err := relocateExtensionToPublic(ctx, conn, "vector"); err != nil {
		return err
	}
	if err := createExtension(ctx, conn, "vector", false); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, "SELECT e.extname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace "+
		"WHERE e.extname = ANY($1) AND n.nspname <> $2 AND e.extrelocatable", managedExtensions, publicSchema)
	if err != nil {
		return err
	}
	misplaced, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range misplaced {
		if err := relocateExtensionToPublic(ctx, conn, name); err != nil {
			return err
		}
	}
	return nil
}
