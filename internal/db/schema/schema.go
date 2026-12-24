// Package schema brings each configured schema to the layout of the embedded migration chain's
// head at startup: a missing schema is bootstrapped from the embedded 1.3.0 DDL and takes the
// chain, a schema at a revision of the chain takes the rest of it, the result is verified against
// the expected catalog fingerprint, and the embedding dimension and native text-search indexes
// are reconciled. It also builds and drops the per-bank HNSW indexes.
//
//go:generate go run ./internal/genrevs
package schema

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema/ddl"
)

const (
	headRevision = ddl.Head

	lockPollInterval   = 500 * time.Millisecond
	lockReportAfter    = 5 * time.Second
	lockReportInterval = 30 * time.Second

	envMigrationDatabaseURL = "HINDSIGHT_API_MIGRATION_DATABASE_URL"
)

// Options configures Startup.
type Options struct {
	// Schemas are migrated in order; the server passes the configured schema only.
	Schemas []string
	// Configured is HINDSIGHT_API_DATABASE_SCHEMA: the one schema that carries the routines.
	Configured string
	// Dim is the embedding dimension of the model (P1.35); 0 leaves the columns as they are, a new
	// schema getting the migrations' own.
	Dim int
	// SkipReconcile leaves out the rebuild of missing text-search indexes and the check of the knowledge banks' backends.
	SkipReconcile bool
	// RunMigrations is HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP; false verifies only (DV-17).
	RunMigrations bool
	// Overlay is the migration chain; nil is the embedded one (DefaultOverlay).
	Overlay *Overlay
	// OnApply, when set, is called after each migration file is applied.
	OnApply func(schema, file string)
}

// OptionsFromConfig is the server's startup: the configured schema at the model's dimension.
func OptionsFromConfig(s *config.StaticConfig, dim int) Options {
	schema := s.DatabaseSchema
	if schema == "" {
		schema = "public"
	}
	return Options{Schemas: []string{schema}, Configured: schema, Dim: dim, RunMigrations: s.RunMigrationsOnStartup}
}

// URL is the database the startup steps connect to: MIGRATION_DATABASE_URL when set, else the
// resolved server database URL.
func URL(s *config.StaticConfig, resolved string) string {
	if s.MigrationDatabaseURL != nil && *s.MigrationDatabaseURL != "" {
		return *s.MigrationDatabaseURL
	}
	return resolved
}

// Action is what Startup did to one schema.
type Action string

const (
	Bootstrapped Action = "bootstrap"
	Verified     Action = "verify"
	Upgraded     Action = "upgrade"
)

// RevisionError refuses a schema whose alembic_version is not missing and not the head.
type RevisionError struct {
	Schema   string
	Versions []string
	// Head is the revision the server expects; empty is the bootstrap revision.
	Head string
	// Pending is a revision of the chain below Head, refused because migrations are off.
	Pending bool
}

func (e *RevisionError) Error() string {
	head := e.Head
	if head == "" {
		head = headRevision
	}
	switch {
	case len(e.Versions) == 1 && olderRevisions[e.Versions[0]]:
		return fmt.Sprintf("schema %q is at alembic revision %s, older than hindsight-api 1.3.0 (%s); run hindsight-api 1.3.0 once to migrate it, then start the Go server",
			e.Schema, e.Versions[0], headRevision)
	case len(e.Versions) == 1 && e.Pending:
		return fmt.Sprintf("schema %q is at alembic revision %s, below the head %s, and HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false; start once with it true to migrate it",
			e.Schema, e.Versions[0], head)
	case len(e.Versions) == 1:
		return fmt.Sprintf("schema %q is at alembic revision %s, which this server does not know (head %s); refusing to start",
			e.Schema, e.Versions[0], head)
	default:
		return fmt.Sprintf("schema %q has %d rows in alembic_version (%s); this server expects exactly one (%s); refusing to start",
			e.Schema, len(e.Versions), strings.Join(e.Versions, ", "), head)
	}
}

// Older reports whether the schema is at a known revision below the head (DV-01).
func (e *RevisionError) Older() bool { return len(e.Versions) == 1 && olderRevisions[e.Versions[0]] }

// NotMigratedError refuses an uninitialised schema when migrations are off (DV-17).
type NotMigratedError struct{ Schema string }

func (e *NotMigratedError) Error() string {
	return fmt.Sprintf("schema %q has no Hindsight tables (no alembic_version) and HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false; start once with it true to create the schema", e.Schema)
}

// LockID is the migration advisory lock of a schema, shared with the reference so the two never
// change one schema at the same time.
func LockID(schema string) int64 {
	h := sha256.Sum256([]byte(schema))
	return int64(binary.BigEndian.Uint64(h[:8]) % (1 << 31))
}

// Startup runs the schema steps for every schema in o.Schemas on one dedicated connection to url.
func Startup(ctx context.Context, url string, o Options) ([]Action, error) {
	libpq, err := dburl.ToLibpqURL(url)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, libpq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if o.Overlay == nil {
		if o.Overlay, err = DefaultOverlay(); err != nil {
			return nil, err
		}
	}
	var actions []Action
	for _, s := range o.Schemas {
		var a Action
		if o.RunMigrations {
			a, err = migrate(ctx, conn, s, o)
		} else {
			a, err = verifyOnly(ctx, conn, s, o.Dim, o.Overlay)
		}
		if err != nil {
			return actions, err
		}
		actions = append(actions, a)
	}
	return actions, nil
}

func migrate(ctx context.Context, conn *pgx.Conn, schema string, o Options) (a Action, err error) {
	unlock, err := lock(ctx, conn, schema)
	if err != nil {
		return "", err
	}
	defer unlock()
	slog.Debug("Migration advisory lock acquired")
	if err := bootstrapVectorExtension(ctx, conn); err != nil {
		return "", err
	}
	versions, exists, err := revision(ctx, conn, schema)
	if err != nil {
		return "", err
	}
	ov := o.Overlay
	from := headRevision
	var pending []Migration
	switch {
	case !exists:
		if ov.Base != headRevision {
			return "", fmt.Errorf("schema %q has no alembic_version; the migration chain starts at %s, so it cannot be bootstrapped at %s", schema, ov.Base, headRevision)
		}
		if err := bootstrap(ctx, conn, schema, o); err != nil {
			return "", err
		}
		pending, a = ov.Migrations, Bootstrapped
	case len(versions) == 1 && versions[0] == ov.Head():
		a = Verified
	case len(versions) == 1:
		var ok bool
		if pending, ok = ov.Pending(versions[0]); !ok {
			return "", &RevisionError{Schema: schema, Versions: versions, Head: ov.Head()}
		}
		from, a = versions[0], Upgraded
	default:
		return "", &RevisionError{Schema: schema, Versions: versions, Head: ov.Head()}
	}
	if err := ov.apply(ctx, conn, schema, from, pending, ddl.Params{Schema: fq.Quote(schema), Dim: bootstrapDim(o.Dim)}, o.OnApply); err != nil {
		return "", err
	}
	kbTextSearchOff := false
	if a != Bootstrapped || len(pending) > 0 {
		err := verify(ctx, conn, schema, ov.Head())
		if kbTextSearchOff = kbTextSearchOnly(err); err != nil && !kbTextSearchOff {
			return "", err
		}
	}
	if o.Dim != 0 {
		if err := ensureEmbeddingDimension(ctx, conn, schema, o.Dim); err != nil {
			return "", err
		}
	}
	if !o.SkipReconcile {
		if err := ensureTextSearch(ctx, conn, schema); err != nil {
			return "", err
		}
		if err := ensureKnowledgeBackends(ctx, conn, schema, kbTextSearchOff); err != nil {
			return "", err
		}
	}
	return a, nil
}

// verifyOnly is startup without migrations: a schema at the chain head with its catalog at the
// model's dimension, nothing to rebuild; no DDL and no lock.
func verifyOnly(ctx context.Context, conn *pgx.Conn, schema string, dim int, ov *Overlay) (Action, error) {
	versions, exists, err := revision(ctx, conn, schema)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", &NotMigratedError{Schema: schema}
	}
	head := ov.Head()
	if len(versions) != 1 || versions[0] != head {
		re := &RevisionError{Schema: schema, Versions: versions, Head: head}
		if len(versions) == 1 {
			_, re.Pending = ov.Pending(versions[0])
		}
		return "", re
	}
	verr := verify(ctx, conn, schema, head)
	if verr != nil && !kbTextSearchOnly(verr) {
		return "", verr
	}
	if err := CheckKnowledgeBackends(ctx, conn, schema); err != nil {
		return "", err
	}
	if verr != nil {
		return "", verr
	}
	if err := checkReconciled(ctx, conn, schema, dim); err != nil {
		return "", err
	}
	return Verified, nil
}

func lock(ctx context.Context, conn *pgx.Conn, schema string) (func(), error) {
	id := LockID(schema)
	slog.Debug(fmt.Sprintf("Acquiring migration advisory lock for schema '%s' (id=%d)...", schema, id))
	start := clock.MonoNow()
	next := lockReportAfter
	for {
		var ok bool
		if err := conn.QueryRow(ctx, fmt.Sprintf("SELECT pg_try_advisory_lock(%d)", id)).Scan(&ok); err != nil {
			return nil, err
		}
		if ok {
			break
		}
		if waited := clock.Since(start); waited >= next {
			next = waited + lockReportInterval
			holder := lockHolder(ctx, conn, id)
			if holder == "" {
				holder = "another session (holder not found in pg_locks)"
			}
			slog.Warn(fmt.Sprintf("Waiting for migration advisory lock (id=%d, schema=%s) held by %s; waited %.0fs so far, polling every %gs. If the holder is a stale pooled backend, point %s at the direct PostgreSQL endpoint to bypass the pooler.",
				id, schema, holder, waited.Seconds(), lockPollInterval.Seconds(), envMigrationDatabaseURL))
		}
		if err := sleep(ctx, lockPollInterval); err != nil {
			return nil, err
		}
	}
	return func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), fmt.Sprintf("SELECT pg_advisory_unlock(%d)", id)); err != nil {
			slog.Error(fmt.Sprintf("Failed to release migration advisory lock (id=%d) — the lock may stay on the backend until the connection closes; close pooled connections or recycle the pooler backend manually: %v", id, err))
			return
		}
		slog.Debug("Migration advisory lock released")
	}, nil
}

func lockHolder(ctx context.Context, conn *pgx.Conn, id int64) string {
	var pid int
	var app, client, query string
	err := conn.QueryRow(ctx, "SELECT a.pid, coalesce(a.application_name, ''), coalesce(a.client_addr::text, ''), "+
		"coalesce(a.query, '') "+
		"FROM pg_locks l "+
		"LEFT JOIN pg_stat_activity a ON a.pid = l.pid "+
		"WHERE l.locktype = 'advisory' AND l.classid = 0 AND l.objid = $1 "+
		"AND l.objsubid = 1 AND l.granted "+
		"LIMIT 1", id).Scan(&pid, &app, &client, &query)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Debug(fmt.Sprintf("Could not inspect pg_locks for the migration advisory lock holder: %v", err))
		}
		return ""
	}
	parts := []string{fmt.Sprintf("pid=%d", pid)}
	if app != "" {
		parts = append(parts, "app="+app)
	}
	if client != "" {
		parts = append(parts, "client="+client)
	}
	if q := strings.TrimSpace(query); q != "" {
		if r := []rune(q); len(r) > 120 {
			q = string(r[:120])
		}
		parts = append(parts, "query="+q)
	}
	return strings.Join(parts, ", ")
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// revision returns the rows of the schema's alembic_version and whether that table exists.
func revision(ctx context.Context, conn *pgx.Conn, schema string) ([]string, bool, error) {
	var reg *string
	if err := conn.QueryRow(ctx, "SELECT to_regclass($1)::text", fq.Quote(schema)+".alembic_version").Scan(&reg); err != nil {
		return nil, false, err
	}
	if reg == nil {
		return nil, false, nil
	}
	rows, err := conn.Query(ctx, "SELECT version_num FROM "+fq.Quote(schema)+".alembic_version ORDER BY version_num")
	if err != nil {
		return nil, true, err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return versions, true, err
}

// bootstrap creates the schema from the embedded DDL in one transaction.
func bootstrap(ctx context.Context, conn *pgx.Conn, schema string, o Options) error {
	slog.Info(fmt.Sprintf("Bootstrapping schema '%s' at revision %s (dimension %d)", schema, headRevision, bootstrapDim(o.Dim)))
	for _, ext := range []string{"pg_trgm", "btree_gin"} {
		if err := createExtension(ctx, conn, ext, false); err != nil {
			return fmt.Errorf("schema %q: extension %s is required: %w", schema, ext, err)
		}
	}
	p := ddl.Params{Schema: fq.Quote(schema), Dim: bootstrapDim(o.Dim)}
	var sql strings.Builder
	sql.WriteString("CREATE SCHEMA IF NOT EXISTS " + p.Schema + ";\n")
	if schema == o.Configured {
		r, err := ddl.Routines(p)
		if err != nil {
			return err
		}
		sql.WriteString(r)
	}
	objs, err := ddl.Objects(p)
	if err != nil {
		return err
	}
	sql.WriteString(objs)
	sql.WriteString("INSERT INTO " + p.Schema + ".alembic_version (version_num) VALUES ('" + headRevision + "');\n")
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, sql.String()); err != nil {
		return fmt.Errorf("schema %q: bootstrap: %w", schema, err)
	}
	return tx.Commit(ctx)
}

// bootstrapDim is the dimension the DDL is rendered at: one over the HNSW limit is created at the
// migrations' 384 so the dimension step fails as the reference does, and so is an unset one.
func bootstrapDim(dim int) int {
	if dim == 0 || dim > hnswMaxDim {
		return migrationsDim
	}
	return dim
}
