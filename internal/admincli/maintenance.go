package admincli

import (
	"context"
	"fmt"
	"maps"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/admin"
	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/plugins"
)

const envFileStorageType = "HINDSIGHT_API_FILE_STORAGE_TYPE"

var (
	migrationOptions = []option{schemaOption, {"--embedding-dimension", "", false}, {"--skip-extension-reconcile", "", true}}
	repairOptions    = []option{schemaOption, dryRunOption, {"--bank", "-b", false}, {"--all", "", true}, {"--attachments", "", true}}
	repairKBOptions  = []option{schemaOption, dryRunOption, {"--all", "", true}}
	renameOptions    = []option{schemaOption, dryRunOption, {"--from", "", false}, {"--to", "", false}}
	reembedOptions   = []option{
		schemaOption, {"--all-schemas", "", true}, {"--finish", "", true},
		{"--batch-size", "", false}, {"--concurrency", "", false}, {"--sleep", "", false},
	}
)

// interruptible lets a command clean up on SIGINT or SIGTERM and then exit as the signal asks.
func interruptible(fn func(context.Context, args) error) func(context.Context, args) error {
	return func(ctx context.Context, a args) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(signals)
		code := make(chan exitError, 1)
		go func() {
			select {
			case s := <-signals:
				code <- exitError(128 + int(s.(syscall.Signal)))
				cancel()
			case <-ctx.Done():
			}
		}()
		err := fn(ctx, a)
		select {
		case c := <-code:
			if err != nil {
				return c
			}
		default:
		}
		return err
	}
}

func intOption(a args, name string, def, least int) (int, error) {
	v, ok := a.values[name]
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, &usageError{fmt.Sprintf("Invalid value for '--%s': '%s' is not a valid integer.", name, v)}
	}
	if n < least {
		return 0, &usageError{fmt.Sprintf("Invalid value for '--%s': %d is not in the range x>=%d.", name, n, least)}
	}
	return n, nil
}

func baseSchema(cfg *config.Config) string {
	if cfg.Static.DatabaseSchema == "" {
		return "public"
	}
	return cfg.Static.DatabaseSchema
}

// schemas is the one asked for, else the base schema and the tenant extension's.
func (c *cli) schemas(ctx context.Context, cfg *config.Config, a args) ([]string, error) {
	if s := a.values["schema"]; s != "" {
		return []string{s}, nil
	}
	base := baseSchema(cfg)
	auth, err := apikey.FromEnv(c.environ, base)
	if err != nil {
		return nil, err
	}
	out := []string{base}
	if _, ok := auth.(*apikey.Plugin); ok {
		uri, _, err := pg0.Resolve(ctx, cfg.Static.DatabaseURL)
		if err != nil {
			return nil, err
		}
		return plugins.AddSchemas(ctx, auth, uri, out)
	}
	for _, t := range auth.Tenants() {
		if t.Schema != "" && !slices.Contains(out, t.Schema) {
			out = append(out, t.Schema)
		}
	}
	if s, ok := auth.(*apikey.Supabase); ok {
		conn, err := c.connect(ctx, cfg.Static.DatabaseURL)
		if err != nil {
			return nil, err
		}
		defer func() { _ = conn.Close(context.Background()) }()
		return s.Schemas(ctx, conn, out...)
	}
	return out, nil
}

// fileStorage is the bucket of the stored files, nil if they are in the database, and refuses files elsewhere. lost: the
// operator says they are in the database, so a file without bytes is lost.
func (c *cli) fileStorage(cfg *config.Config, command string) (bucket *filestore.Bucket, lost bool, err error) {
	s := &cfg.Static
	if s.FileStorageExtension != nil && *s.FileStorageExtension != "" {
		return nil, false, fmt.Errorf("%s does not know where the files are, because HINDSIGHT_API_FILE_STORAGE_EXTENSION is set; "+
			"run this command with Hindsight's own hindsight-admin. Nothing was changed", command)
	}
	bucket, err = filestore.OpenBucket(s, c.environ)
	return bucket, bucket == nil && slices.Contains(c.environ, envFileStorageType+"=native"), err
}

func (c *cli) runDBMigration(ctx context.Context, a args) error {
	dim, err := intOption(a, "embedding-dimension", 0, 1)
	if err != nil {
		return err
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	if s := a.values["schema"]; s != "" {
		c.echo("Running database migrations for schema: %s...", s)
	} else {
		c.echo("Running database migrations for base schema and all discovered tenant schemas...")
	}
	skip := a.flags["skip-extension-reconcile"]
	if skip {
		c.echo("Skipping post-migration extension reconcile (--skip-extension-reconcile).")
	}
	schemas, err := c.schemas(ctx, cfg, a)
	if err != nil {
		return err
	}
	uri, _, err := pg0.Resolve(ctx, cfg.Static.DatabaseURL)
	if err != nil {
		return err
	}
	if _, err := dbschema.Startup(ctx, dbschema.URL(&cfg.Static, uri), dbschema.Options{
		Schemas: schemas, Configured: baseSchema(cfg), Dim: dim, SkipReconcile: skip, RunMigrations: true,
	}); err != nil {
		return err
	}
	c.echo("Database migrations completed successfully for %d schema(s)", len(schemas))
	return nil
}

func (c *cli) repairBank(ctx context.Context, a args) error {
	bank := a.values["bank"]
	if (bank != "") == a.flags["all"] {
		_, _ = fmt.Fprintln(c.errOut, "Error: pass exactly one of --bank <id> or --all.")
		return exitError(2)
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	o := admin.RepairOptions{
		Bank: bank, DryRun: a.flags["dry-run"], Attachments: a.flags["attachments"],
		MinRows: cfg.Static.VectorIndexMinRows, Now: clock.Real{}.Now(), Out: c.out, ErrOut: c.errOut,
	}
	if o.Attachments {
		if o.Bucket, o.FilesLost, err = c.fileStorage(cfg, "repair-bank --attachments"); err != nil {
			return err
		}
	}
	if o.Schemas, err = c.schemas(ctx, cfg, a); err != nil {
		return err
	}
	target, scope := "all banks", "base schema and all discovered tenant schemas"
	if bank != "" {
		target = "bank '" + bank + "'"
	}
	if s := a.values["schema"]; s != "" {
		scope = "schema '" + s + "'"
	}
	c.echo("Repairing %s across %s...", target, scope)
	if o.DryRun {
		c.echo("Dry run: nothing will be created, dropped or deleted.")
	}
	conn, err := c.connect(ctx, cfg.Static.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	sweep, err := admin.RepairBanks(ctx, conn, o)
	if err != nil {
		return err
	}
	x := &sweep.Indexes
	c.echo("Done: %d bank(s) scanned, %d already present, %d created, %d dropped, %s",
		sweep.Banks, x.AlreadyPresent, x.Created, x.Dropped, sweep.Tail(o))
	if x.Failed > 0 {
		_, _ = fmt.Fprintf(c.errOut, "Failed indexes (dropped, retry with a re-run): %s\n", strings.Join(x.FailedIndexes, ", "))
	}
	if n := len(sweep.Skipped); n > 0 {
		_, _ = fmt.Fprintf(c.errOut, "Skipped %d schema(s): %s. Re-run once the cause is cleared.\n", n, strings.Join(sweep.Skipped, ", "))
	}
	if x.Failed > 0 || len(sweep.Skipped) > 0 {
		return exitError(1)
	}
	return nil
}

func (c *cli) repairKnowledgeBank(ctx context.Context, a args) error {
	if !a.flags["all"] {
		_, _ = fmt.Fprintln(c.errOut, "Error: pass --all (the repair covers every knowledge bank in a schema).")
		return exitError(2)
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	schemas, err := c.schemas(ctx, cfg, a)
	if err != nil {
		return err
	}
	uri, _, err := pg0.Resolve(ctx, cfg.Static.DatabaseURL)
	if err != nil {
		return err
	}
	dryRun := a.flags["dry-run"]
	dropped, converted := "dropped", "converted"
	if dryRun {
		dropped, converted = "would be dropped", "would be converted"
	}
	c.echo("Backends: vector=%s, text search=%s", cfg.Static.VectorExtension, cfg.Static.TextSearchExtension)
	var failed []string
	for _, s := range schemas {
		r, err := admin.RepairKnowledgeBanks(ctx, uri, s, dryRun)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			_, _ = fmt.Fprintf(c.errOut, "  %s: FAILED: %v\n", s, err)
			failed = append(failed, s)
		case r.NoTables:
			c.echo("  %s: no knowledge-bank tables (migrations not run), skipped", s)
		default:
			textSearch := "already matching"
			if r.TextSearchConverted {
				textSearch = converted
			}
			c.echo("  %s: %d vector index(es) %s, text search %s", s, len(r.DroppedVectorIndexes), dropped, textSearch)
		}
	}
	if len(failed) > 0 {
		_, _ = fmt.Fprintf(c.errOut, "Failed on %d schema(s): %s. Re-run once the cause is cleared.\n", len(failed), strings.Join(failed, ", "))
		return exitError(1)
	}
	if dryRun {
		c.echo("Without --dry-run, every knowledge bank's missing vector index would then be built.")
	} else {
		c.echo("Done. Knowledge banks are on the configured backends; start the server.")
	}
	return nil
}

func (c *cli) renameBank(ctx context.Context, a args) error {
	for _, name := range []string{"from", "to"} {
		if _, ok := a.values[name]; !ok {
			return &usageError{"Missing option '--" + name + "'."}
		}
	}
	from, to := a.values["from"], a.values["to"]
	if strings.TrimSpace(to) == "" || to == from {
		_, _ = fmt.Fprintln(c.errOut, "Error: --to must be a non-empty id different from --from.")
		return exitError(2)
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	o := admin.RenameOptions{
		Schema: a.values["schema"], From: from, To: to, DryRun: a.flags["dry-run"],
		MinRows: cfg.Static.VectorIndexMinRows, Out: c.out, ErrOut: c.errOut,
	}
	if o.Schema == "" {
		o.Schema = baseSchema(cfg)
	}
	if o.Bucket, o.FilesLost, err = c.fileStorage(cfg, "rename-bank"); err != nil {
		return err
	}
	c.echo("Renaming bank '%s' -> '%s' in schema '%s'...", from, to, o.Schema)
	moved, err := admin.RenameBank(ctx, func(ctx context.Context) (*pgx.Conn, error) {
		return c.connect(ctx, cfg.Static.DatabaseURL)
	}, o)
	if err != nil {
		return err
	}
	var total int64
	for _, table := range slices.Sorted(maps.Keys(moved)) {
		c.echo("  %s: %d", table, moved[table])
		total += moved[table]
	}
	if o.DryRun {
		c.echo("Dry run: %d row(s) would move; rolled back.", total)
		return nil
	}
	c.echo("Renamed: %d row(s) moved. Point clients and API keys at '%s'; "+
		"API servers may serve the old id from cache until bank_info_cache_ttl_seconds elapses.", total, to)
	return nil
}

func (c *cli) reembed(ctx context.Context, a args) error {
	if (a.values["schema"] != "") == a.flags["all-schemas"] {
		_, _ = fmt.Fprintln(c.errOut, "Error: pass exactly one of --schema <name> or --all-schemas.")
		return exitError(2)
	}
	batch, err := intOption(a, "batch-size", 256, 1)
	if err != nil {
		return err
	}
	concurrency, err := intOption(a, "concurrency", 4, 1)
	if err != nil {
		return err
	}
	var sleep float64
	if v, ok := a.values["sleep"]; ok {
		if sleep, err = strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil || math.IsNaN(sleep) || math.IsInf(sleep, 0) {
			return &usageError{fmt.Sprintf("Invalid value for '--sleep': '%s' is not a valid float.", v)}
		}
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	schemas, err := c.schemas(ctx, cfg, a)
	if err != nil {
		return err
	}
	finish := a.flags["finish"]
	var model *embeddings.Client
	if !finish {
		if model, err = embeddings.Open(ctx, &cfg.Static, c.environ); err != nil {
			return err
		}
		c.echo("New embedding model: %s", model.ModelID())
	}
	conn, err := c.connect(ctx, cfg.Static.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var results []*admin.ReembedResult
	for _, s := range schemas {
		var r *admin.ReembedResult
		if finish {
			r, err = admin.FinishReembed(ctx, conn, s)
		} else {
			c.echo("Re-embedding schema '%s'...", s)
			r, err = admin.ReembedSchema(ctx, conn, s, model, admin.ReembedOptions{
				BatchSize: batch, Concurrency: concurrency, Sleep: time.Duration(sleep * float64(time.Second)),
				MinRows: cfg.Static.VectorIndexMinRows,
			})
		}
		if err != nil {
			return err
		}
		results = append(results, r)
	}
	for _, r := range results {
		rows := ""
		if r.Rows > 0 {
			rows = fmt.Sprintf(", %d rows embedded", r.Rows)
		}
		c.echo("  %s: %s%s", r.Schema, r.Status, rows)
	}
	if !finish {
		c.echo("Next: restart every server with the new model, then run `hindsight-admin reembed --finish`.")
	}
	return nil
}
