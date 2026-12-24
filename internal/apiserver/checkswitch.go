package apiserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/plugins"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

const (
	checkSwitchTimeout = 60 * time.Second
	usedWithinDays     = 30
)

type switchReport struct {
	out        io.Writer
	stop, lose int
}

func (r *switchReport) section(name string)      { _, _ = fmt.Fprintf(r.out, "%s\n", name) }
func (r *switchReport) line(mark, msg string)    { _, _ = fmt.Fprintf(r.out, "  %-5s %s\n", mark, msg) }
func (r *switchReport) ok(f string, a ...any)    { r.line("ok", fmt.Sprintf(f, a...)) }
func (r *switchReport) note(f string, a ...any)  { r.line("note", fmt.Sprintf(f, a...)) }
func (r *switchReport) stops(f string, a ...any) { r.stop++; r.line("STOP", fmt.Sprintf(f, a...)) }
func (r *switchReport) loses(f string, a ...any) { r.lose++; r.line("LOSE", fmt.Sprintf(f, a...)) }

// runCheckSwitch answers whether a running Hindsight can be replaced by this server: it reads the settings and, in a
// read-only transaction, the database, and names everything in use that the port does not have.
func runCheckSwitch(args, environ []string, stdout, stderr io.Writer) int {
	environ, code := serverEnviron("check-switch", args, environ, stderr)
	if code != 0 || environ == nil {
		return code
	}
	r := &switchReport{out: stdout}
	r.section("Settings")
	r.settings(environ, stderr)
	r.section("Database")
	ctx, cancel := context.WithTimeout(context.Background(), checkSwitchTimeout)
	defer cancel()
	checked := r.database(ctx, environ)
	r.section("Result")
	switch {
	case r.stop > 0:
		r.line("", fmt.Sprintf("Not yet: solve the %d STOP above first.", r.stop))
	case !checked:
		r.line("", "Unknown: the database was not checked.")
	case r.lose > 0:
		r.line("", fmt.Sprintf("You can switch, without the %d LOSE above.", r.lose))
	default:
		r.line("", "You can switch. Nothing you use was found missing.")
	}
	r.line("", "This check cannot see which routes and MCP tools your clients call. The missing ones:")
	r.line("", "https://github.com/nkopylov/hindsight-go-port/blob/main/docs/migrate-from-hindsight.md#features")
	if r.stop > 0 || !checked {
		return 1
	}
	return 0
}

func (r *switchReport) settings(environ []string, stderr io.Writer) {
	before := r.stop + r.lose
	for _, err := range checkEnviron(environ, stderr) {
		r.stops("%v", err)
	}
	for _, w := range ignoredSettings(environ) {
		r.loses("%s", w)
	}
	for _, kv := range environ {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "HINDSIGHT_API_") && strings.HasSuffix(k, "_API_KEY") && v == "azure-entra" {
			r.stops("%s=azure-entra: there is no Entra sign-in; set a real key", k)
		}
	}
	if r.stop+r.lose == before {
		r.ok("every setting is supported")
	}
}

// database reports false when it could not read the database.
func (r *switchReport) database(ctx context.Context, environ []string) bool {
	cfg, err := config.Parse(environ)
	if err != nil {
		r.note("not checked: the settings cannot be read")
		return false
	}
	u, err := dburl.ParsePg0URL(cfg.Static.DatabaseURL)
	if err != nil {
		r.stops("HINDSIGHT_API_DATABASE_URL: %v", err)
		return false
	}
	url := cfg.Static.DatabaseURL
	if u.IsPg0 {
		in := &pg0.Instance{Name: u.Instance}
		if !in.IsRunning(ctx) {
			r.note("not checked: the embedded database %q is not running; run this while Hindsight runs", u.Instance)
			return false
		}
		if url, _, err = pg0.Resolve(ctx, url); err != nil {
			r.note("not checked: %v", err)
			return false
		}
	}
	libpq, err := dburl.ToLibpqURL(url)
	if err != nil {
		r.stops("HINDSIGHT_API_DATABASE_URL: %v", err)
		return false
	}
	conn, err := pgx.Connect(ctx, libpq)
	if err != nil {
		r.note("not checked: %v", err)
		return false
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.note("not checked: %v", err)
		return false
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := r.schemas(ctx, tx, cfg, environ); err != nil {
		r.note("the check stopped: %v", err)
		return false
	}
	return true
}

func (r *switchReport) schemas(ctx context.Context, tx pgx.Tx, cfg *config.Config, environ []string) error {
	names := []string{cmp.Or(cfg.Static.DatabaseSchema, "public")}
	if a, err := apikey.FromEnv(environ, names[0]); err == nil {
		if !apikey.PerUser(a) {
			names = nil
		}
		if _, ok := a.(*apikey.Plugin); ok {
			if names, err = plugins.AddSchemas(ctx, a, tx.Conn().Config().ConnString(), names); err != nil {
				return err
			}
		} else {
			for _, t := range a.Tenants() {
				names = append(names, cmp.Or(t.Schema, "public"))
			}
		}
		if s, ok := a.(*apikey.Supabase); ok {
			if names, err = s.Schemas(ctx, tx, names...); err != nil {
				return err
			}
		}
	}
	var missing []string
	err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(e ORDER BY e), '{}') FROM unnest($1::text[]) e
		WHERE NOT EXISTS (SELECT 1 FROM pg_available_extensions WHERE name = e)`, []string{"vector", "pg_trgm", "btree_gin"}).Scan(&missing)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		r.stops("this Postgres does not have the extensions %s", strings.Join(missing, ", "))
	}
	for _, name := range names {
		if len(names) > 1 {
			r.line("", "schema "+name)
		}
		if err := r.schema(ctx, tx, name, cfg, environ); err != nil {
			return err
		}
	}
	return nil
}

func (r *switchReport) schema(ctx context.Context, tx pgx.Tx, name string, cfg *config.Config, environ []string) error {
	st, err := schema.Inspect(ctx, tx, name)
	var refused *schema.RevisionError
	switch {
	case errors.As(err, &refused):
		r.stops("%v", err)
		return nil
	case err != nil:
		return err
	case !st.Exists:
		r.note("schema %q has no Hindsight tables: the server creates them on its first start", name)
		return nil
	case st.Pending > 0 && !cfg.Static.RunMigrationsOnStartup:
		r.stops("schema %q is at revision %s and needs a migration, but HINDSIGHT_API_RUN_MIGRATIONS_ON_STARTUP=false", name, st.Revision)
	case st.Pending > 0:
		r.note("schema %q is at revision %s: the first start migrates it to %s, one way. Back it up first", name, st.Revision, st.Head)
	default:
		r.ok("schema %q is at revision %s: nothing to migrate", name, st.Revision)
	}
	table := func(t string) string { return fq.Quote(name) + "." + t }
	for _, check := range []func() error{
		func() error { return r.embeddings(ctx, tx, table, cfg) },
		func() error { return r.queue(ctx, tx, table, runnable(cfg, environ)) },
		func() error { return r.knowledge(ctx, tx, name, table, cfg, environ) },
		func() error { return r.files(ctx, tx, table, cfg, environ) },
		func() error { return r.features(ctx, tx, table) },
		func() error { return r.bankSettings(ctx, tx, table) },
		func() error { return r.sessions(ctx, tx, table, cfg) },
	} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (r *switchReport) embeddings(ctx context.Context, tx pgx.Tx, table func(string) string, cfg *config.Config) error {
	var stored int
	if err := tx.QueryRow(ctx, "SELECT COALESCE((SELECT vector_dims(embedding) FROM "+table("memory_units")+" WHERE embedding IS NOT NULL LIMIT 1), 0)").Scan(&stored); err != nil {
		return err
	}
	if stored == 0 {
		return nil
	}
	provider, model, dim := embeddingModel(&cfg.Static)
	switch {
	case dim == 0:
		r.note("your memories have vectors of %d dimensions; check that %s %s is the model that made them", stored, provider, model)
	case dim != stored:
		r.stops("your memories have vectors of %d dimensions, and %s %s makes %d: set the model that made them", stored, provider, model, dim)
	default:
		r.ok("the vectors of your memories and %s %s have %d dimensions", provider, model, dim)
	}
	return nil
}

// embeddingModel is the configured model with its dimension; 0 when only the model itself can tell.
func embeddingModel(s *config.StaticConfig) (provider, model string, dim int) {
	provider = strings.ToLower(s.EmbeddingsProvider)
	switch provider {
	case "local":
		if s.EmbeddingsLocalModel == "BAAI/bge-small-en-v1.5" {
			dim = 384
		}
		return provider, s.EmbeddingsLocalModel, dim
	case "tei":
		return provider, "", 0
	}
	c, err := embeddings.FromConfig(s, nil)
	if err != nil {
		return provider, "", 0
	}
	if c.Hosted != nil {
		return provider, c.Hosted.Model, c.Hosted.Dim
	}
	b := c.Backend
	if b.Dimensions != nil {
		return provider, b.Model, *b.Dimensions
	}
	dim, _ = dimension.KnownDimension(b.Model)
	return provider, b.Model, dim
}

func (r *switchReport) queue(ctx context.Context, tx pgx.Tx, table func(string) string, runs []string) error {
	rows, err := tx.Query(ctx, `SELECT operation_type, count(*) FROM `+table("async_operations")+`
		WHERE status IN ('pending', 'processing') AND operation_type <> ALL($1)
		GROUP BY 1 ORDER BY 1`, runs)
	if err != nil {
		return err
	}
	waiting, err := countLines(rows)
	if err != nil {
		return err
	}
	if len(waiting) > 0 {
		r.stops("tasks wait in the queue that would fail here: %s. Let Hindsight finish them", strings.Join(waiting, ", "))
	} else {
		r.ok("no waiting task needs a missing feature")
	}
	return nil
}

// files looks one stored file up when they are in a bucket.
func (r *switchReport) files(ctx context.Context, tx pgx.Tx, table func(string) string, cfg *config.Config, environ []string) error {
	if cfg.Static.FileStorageType == "native" {
		return nil
	}
	var n int64
	var key *string
	if err := tx.QueryRow(ctx, "SELECT count(*), max(storage_key) FROM (SELECT storage_key FROM "+table("attachments")+
		" UNION ALL SELECT storage_key FROM "+table("kb_documents")+" WHERE storage_key IS NOT NULL) f").Scan(&n, &key); err != nil {
		return err
	}
	bucket, err := filestore.OpenBucket(&cfg.Static, environ)
	if err != nil {
		return nil // among the settings
	}
	if key == nil {
		r.ok("files are kept in %s; there is none yet to try the bucket with", bucket.Storage)
		return nil
	}
	_, err = bucket.Size(ctx, *key)
	var missing *filestore.NotFoundError
	switch {
	case errors.As(err, &missing):
		r.note("the file %s is not in the bucket. Files stored before the change to %s stay in Postgres, where Hindsight does not read them either", *key, bucket.Storage)
	case err != nil:
		r.stops("the %s bucket with %d attachments and documents cannot be read: %v", bucket.Storage, n, err)
	default:
		r.ok("the %s bucket with %d attachments and documents can be read", bucket.Storage, n)
	}
	return nil
}

func (r *switchReport) features(ctx context.Context, tx pgx.Tx, table func(string) string) error {
	rows, err := tx.Query(ctx, `SELECT operation_type, count(*) FROM `+table("async_operations")+`
		WHERE operation_type = ANY($1) AND created_at > now() - make_interval(days => $2) GROUP BY 1 ORDER BY 1`, worker.NotPorted(), usedWithinDays)
	if err != nil {
		return err
	}
	used, err := countLines(rows)
	if err != nil {
		return err
	}
	if len(used) > 0 {
		r.loses("used in the last %d days and missing here: %s", usedWithinDays, strings.Join(used, ", "))
	}
	return nil
}

func (r *switchReport) bankSettings(ctx context.Context, tx pgx.Tx, table func(string) string) error {
	rows, err := tx.Query(ctx, `SELECT s.key, COALESCE(s.value #>> '{}', ''), count(*) FROM `+table("banks")+` b,
		jsonb_each(CASE jsonb_typeof(b.config) WHEN 'object' THEN b.config ELSE '{}' END) s GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	var key, value string
	var n int64
	banks := map[string]int64{}
	why := map[string]string{}
	if _, err := pgx.ForEachRow(rows, []any{&key, &value, &n}, func() error {
		if reason := config.IgnoredBankSetting(key, value); reason != "" {
			banks[key] += n
			why[key] = reason
		}
		return nil
	}); err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(banks)) {
		r.loses("the bank setting %s does nothing (banks that set it: %d): %s", k, banks[k], why[k])
	}
	return nil
}

// sessions names the turns the first retention sweep deletes: Hindsight 1.4.0 keeps them (#7781).
func (r *switchReport) sessions(ctx context.Context, tx pgx.Tx, table func(string) string, cfg *config.Config) error {
	if !cfg.Static.EnableSessions {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", table("session_turns")).Scan(&exists); err != nil || !exists {
		return err
	}
	var n int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table("session_turns")+` t JOIN (
		SELECT bank_id, CASE WHEN jsonb_typeof(config->'session_retention_days') = 'number'
			THEN (config->>'session_retention_days')::numeric ELSE $1 END AS days FROM `+table("banks")+`) b USING (bank_id)
		WHERE b.days > 0 AND t.created_at < now() - b.days * interval '1 day'`, cfg.Bank.SessionRetentionDays).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		r.note("session turns past their retention (%d) are deleted soon after the start; to keep them, set "+
			"HINDSIGHT_API_SESSION_RETENTION_DAYS=0 and the banks' own session_retention_days to 0", n)
	}
	return nil
}

func countLines(rows pgx.Rows) ([]string, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var name string
		var n int64
		err := row.Scan(&name, &n)
		return fmt.Sprintf("%s (%d)", name, n), err
	})
}
