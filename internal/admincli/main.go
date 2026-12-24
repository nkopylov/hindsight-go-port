// Package admincli is the command hindsight-admin, the administrative CLI: backup, restore, run-db-migration, repair-bank,
// repair-knowledge-bank, rename-bank, export-bank, import-bank, reembed, decommission-worker, decommission-workers, worker-status,
// and the sign-ins chatgpt, cloud and xai-oauth.
package admincli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/admin"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbconn"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/dotenv"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
)

// Main runs the command and exits.
func Main() {
	environ, err := loadDotenv(os.Environ(), os.Stderr)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	os.Exit(run(os.Args[1:], environ, os.Stdin, os.Stdout, os.Stderr))
}

// loadDotenv applies the .env of the working directory or above it, which wins over the environment.
func loadDotenv(environ []string, stderr io.Writer) ([]string, error) {
	environ, f, err := dotenv.Apply(".", environ)
	if err != nil || f == nil {
		return environ, err
	}
	for _, kv := range environ { // the PG* and PG0_* variables are read by libraries
		k, v, _ := strings.Cut(kv, "=")
		if slices.Contains(f.Names, k) {
			if err := os.Setenv(k, v); err != nil {
				return nil, err
			}
		}
	}
	_, _ = fmt.Fprintf(stderr, "Read %s\n", f)
	return environ, nil
}

type cli struct {
	environ []string
	in      *bufio.Reader
	out     io.Writer
	errOut  io.Writer

	// openBrowser and transport serve the sign-ins; a nil transport is each one's own.
	openBrowser func(string) bool
	transport   http.RoundTripper
}

type args struct {
	positional []string
	schema     string
	yes        bool
	values     map[string]string // options by long name, without the dashes
	flags      map[string]bool
}

type option struct {
	name, short string
	flag        bool
}

var (
	schemaOption = option{"--schema", "-s", false}
	yesOption    = option{"--yes", "-y", true}
	dryRunOption = option{"--dry-run", "", true}
)

const usageText = `Usage: hindsight-admin COMMAND [ARGS]...

Commands:
  backup OUTPUT [--schema S]                 Backup the Hindsight database to a zip file.
  restore INPUT [--schema S] [--yes]         Restore the database from a backup file.
  decommission-worker ID [--schema S] [--yes]
                                             Release all tasks owned by a worker.
  decommission-workers [--schema S] [--yes]  Release all processing tasks from all workers.
  worker-status [--schema S]                 Show all currently processing tasks grouped by worker.
  run-db-migration [--schema S] [--embedding-dimension N] [--skip-extension-reconcile]
                                             Run database migrations to the latest version.
  repair-bank (--bank ID | --all) [--schema S] [--dry-run] [--attachments]
                                             Repair vector indexes and remove orphan observations.
  repair-knowledge-bank --all [--schema S] [--dry-run]
                                             Move knowledge banks onto the configured backends and build
                                             their missing vector indexes. Stop the server first.
  rename-bank --from ID --to ID [--schema S] [--dry-run]
                                             Rename a bank, keeping everything in it.
  export-bank --bank ID --output FILE [--schema S] [--include-history]
                                             Export an entire bank to a portable zip file.
  import-bank --archive FILE [--schema S] [--target-bank ID] [--include-history]
                                             Restore a bank from an export-bank archive.
  reembed (--schema S | --all-schemas) [--finish] [--batch-size N] [--concurrency N] [--sleep SECONDS]
                                             Re-embed every stored vector with the configured model.
  chatgpt login [--port N] [--no-browser] [--enable-plan-usage] | login --from-file FILE [--force] | status |
          logout [--local-only]   [--home DIR]
                                             Sign in with ChatGPT for the chatgpt LLM provider.
  cloud login [--port N] [--no-browser] | login --from-file FILE | status | logout   [--home DIR]
                                             Sign in to Hindsight Cloud for the hindsight decision model.
  xai-oauth login [--token-path FILE]        Sign in to xAI for the xai-oauth LLM provider.
`

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func parseArgs(in []string, options []option) (args, error) {
	a := args{schema: "public", values: map[string]string{}, flags: map[string]bool{}}
	for i := 0; i < len(in); i++ {
		s := in[i]
		if !strings.HasPrefix(s, "-") || s == "-" {
			a.positional = append(a.positional, s)
			continue
		}
		name, value, attached := strings.Cut(s, "=")
		if !strings.HasPrefix(s, "--") {
			name, value, attached = s[:2], s[2:], len(s) > 2
		}
		k := slices.IndexFunc(options, func(o option) bool { return name == o.name || name == o.short })
		if k < 0 {
			return a, &usageError{fmt.Sprintf("No such option: %s", name)}
		}
		o := options[k]
		if o.flag {
			if attached {
				return a, &usageError{fmt.Sprintf("Option '%s' does not take a value.", name)}
			}
			a.flags[o.name[2:]] = true
			continue
		}
		if !attached {
			if i+1 >= len(in) {
				return a, &usageError{fmt.Sprintf("Option '%s' requires an argument.", name)}
			}
			i++
			value = in[i]
		}
		a.values[o.name[2:]] = value
	}
	if v, ok := a.values["schema"]; ok {
		a.schema = v
	}
	a.yes = a.flags["yes"]
	return a, nil
}

func run(argv, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{environ: environ, in: bufio.NewReader(stdin), out: stdout, errOut: stderr, openBrowser: oauthstore.OpenBrowser}
	return c.run(argv)
}

func (c *cli) run(argv []string) int {
	stdout, stderr := c.out, c.errOut
	if len(argv) == 0 || argv[0] == "--help" || argv[0] == "-h" {
		_, _ = io.WriteString(stdout, usageText)
		return 0
	}
	cmd, rest := argv[0], argv[1:]
	type spec struct {
		npos    int
		options []option
		fn      func(context.Context, args) error
	}
	specs := map[string]spec{
		"backup":                {1, []option{schemaOption}, c.backup},
		"restore":               {1, []option{schemaOption, yesOption}, c.restore},
		"decommission-worker":   {1, []option{schemaOption, yesOption}, c.decommissionWorker},
		"decommission-workers":  {0, []option{schemaOption, yesOption}, c.decommissionWorkers},
		"worker-status":         {0, []option{schemaOption}, c.workerStatus},
		"run-db-migration":      {0, migrationOptions, interruptible(c.runDBMigration)},
		"repair-bank":           {0, repairOptions, interruptible(c.repairBank)},
		"repair-knowledge-bank": {0, repairKBOptions, interruptible(c.repairKnowledgeBank)},
		"rename-bank":           {0, renameOptions, interruptible(c.renameBank)},
		"export-bank":           {0, exportBankOptions, interruptible(c.exportBank)},
		"import-bank":           {0, importBankOptions, interruptible(c.importBank)},
		"reembed":               {0, reembedOptions, interruptible(c.reembed)},
		"chatgpt":               {1, chatgptOptions, interruptible(c.chatgpt)},
		"cloud":                 {1, cloudOptions, interruptible(c.cloud)},
		"xai-oauth":             {1, xaiOptions, interruptible(c.xaiOAuth)},
	}
	sp, ok := specs[cmd]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "%sError: No such command '%s'.\n", usageText, cmd)
		return 2
	}
	if slices.Contains(rest, "--help") {
		_, _ = io.WriteString(stdout, usageText)
		return 0
	}
	a, err := parseArgs(rest, sp.options)
	if err == nil && len(a.positional) != sp.npos {
		err = &usageError{fmt.Sprintf("expected %d argument(s), got %d", sp.npos, len(a.positional))}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%sError: %v\n", usageText, err)
		return 2
	}
	err = sp.fn(context.Background(), a)
	var exit exitError
	var usage *usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return int(exit)
	case errors.As(err, &usage):
		_, _ = fmt.Fprintf(stderr, "%sError: %v\n", usageText, err)
		return 2
	}
	if class := admin.ErrorClass(err); class != "" {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", class, err)
	} else {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
	}
	return 1
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func (c *cli) echo(format string, a ...any) { _, _ = fmt.Fprintf(c.out, format+"\n", a...) }

func (c *cli) databaseURL() (string, error) {
	cfg, err := c.config()
	if err != nil {
		return "", err
	}
	return cfg.Static.DatabaseURL, nil
}

func (c *cli) config() (*config.Config, error) {
	cfg, err := config.Load(c.environ)
	if err != nil {
		return nil, err
	}
	if cfg.Static.DatabaseURL == "" {
		_, _ = fmt.Fprintln(c.errOut, "Error: Database URL not configured.")
		_, _ = fmt.Fprintln(c.errOut, "Set HINDSIGHT_API_DATABASE_URL environment variable.")
		return nil, exitError(1)
	}
	dbconn.UseCommand(cfg.DatabasePasswordCommand)
	return cfg, nil
}

func (c *cli) connect(ctx context.Context, dbURL string) (*pgx.Conn, error) {
	u, err := dburl.ParsePg0URL(dbURL)
	if err != nil {
		return nil, err
	}
	if u.IsPg0 {
		c.echo("Starting embedded PostgreSQL (instance: %s)...", u.Instance)
	}
	uri, _, err := pg0.Resolve(ctx, dbURL)
	if err != nil {
		return nil, err
	}
	return dbconn.Connect(ctx, uri)
}

func (c *cli) confirm(prompt string) error {
	for {
		_, _ = fmt.Fprintf(c.out, "%s [y/N]: ", prompt)
		line, err := c.in.ReadString('\n')
		if err != nil && line == "" {
			_, _ = fmt.Fprintln(c.errOut, "Aborted.")
			return exitError(1)
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return nil
		case "", "n", "no":
			_, _ = fmt.Fprintln(c.errOut, "Aborted.")
			return exitError(1)
		}
		_, _ = fmt.Fprintln(c.errOut, "Error: invalid input")
	}
}

func (c *cli) backup(ctx context.Context, a args) error {
	dbURL, err := c.databaseURL()
	if err != nil {
		return err
	}
	output := a.positional[0]
	if ext := filepath.Ext(output); ext != ".zip" {
		output = strings.TrimSuffix(output, ext) + ".zip"
	}
	c.echo("Backing up database (schema: %s) to %s...", a.schema, output)
	conn, err := c.connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	manifest, err := admin.Backup(ctx, conn, output, admin.Options{Schema: a.schema, Out: c.out, Clock: clock.Real{}})
	if err != nil {
		return err
	}
	rows, tables := admin.TotalRows(manifest)
	c.echo("Backed up %d rows across %d tables", rows, tables)
	c.echo("Backup saved to %s", output)
	return nil
}

func (c *cli) restore(ctx context.Context, a args) error {
	dbURL, err := c.databaseURL()
	if err != nil {
		return err
	}
	input := a.positional[0]
	if _, err := os.Stat(input); err != nil {
		_, _ = fmt.Fprintf(c.errOut, "Error: File not found: %s\n", input)
		return exitError(1)
	}
	if !a.yes {
		if err := c.confirm("This will DELETE all existing data and replace it with the backup. Continue?"); err != nil {
			return err
		}
	}
	c.echo("Restoring database (schema: %s) from %s...", a.schema, input)
	conn, err := c.connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	manifest, err := admin.Restore(ctx, conn, input, admin.Options{Schema: a.schema, Out: c.out, Clock: clock.Real{}})
	if err != nil {
		return err
	}
	rows, tables := admin.TotalRows(manifest)
	c.echo("Restored %d rows across %d tables", rows, tables)
	c.echo("Restore complete")
	return nil
}

func (c *cli) decommissionWorker(ctx context.Context, a args) error {
	dbURL, err := c.databaseURL()
	if err != nil {
		return err
	}
	id := a.positional[0]
	if !a.yes {
		if err := c.confirm(fmt.Sprintf("This will release all tasks owned by worker '%s' back to pending. Continue?", id)); err != nil {
			return err
		}
	}
	c.echo("Decommissioning worker '%s' (schema: %s)...", id, a.schema)
	conn, err := c.connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	n, err := admin.DecommissionWorker(ctx, conn, id, a.schema)
	if err != nil {
		return err
	}
	if n > 0 {
		c.echo("Released %d task(s) from worker '%s'", n, id)
	} else {
		c.echo("No tasks found for worker '%s'", id)
	}
	return nil
}

func workerName(id *string) string {
	if id == nil || *id == "" {
		return "unknown"
	}
	return *id
}

func (c *cli) decommissionWorkers(ctx context.Context, a args) error {
	dbURL, err := c.databaseURL()
	if err != nil {
		return err
	}
	if !a.yes {
		if err := c.confirm("This will release ALL processing tasks from ALL workers back to pending. Continue?"); err != nil {
			return err
		}
	}
	c.echo("Decommissioning all workers (schema: %s)...", a.schema)
	conn, err := c.connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	released, err := admin.DecommissionAllWorkers(ctx, conn, a.schema)
	if err != nil {
		return err
	}
	if len(released) == 0 {
		c.echo("No processing tasks found")
		return nil
	}
	var order []string
	counts := map[string]int{}
	for _, r := range released {
		w := workerName(r.WorkerID)
		if _, ok := counts[w]; !ok {
			order = append(order, w)
		}
		counts[w]++
	}
	c.echo("Released %d task(s):", len(released))
	for _, w := range order {
		c.echo("  %s: %d task(s)", w, counts[w])
	}
	return nil
}

func (c *cli) workerStatus(ctx context.Context, a args) error {
	dbURL, err := c.databaseURL()
	if err != nil {
		return err
	}
	conn, err := c.connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := admin.WorkerStatus(ctx, conn, a.schema)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		c.echo("No processing tasks found")
		return nil
	}
	var order []string
	byWorker := map[string][]admin.Processing{}
	for _, r := range rows {
		w := workerName(r.WorkerID)
		if _, ok := byWorker[w]; !ok {
			order = append(order, w)
		}
		byWorker[w] = append(byWorker[w], r)
	}
	c.echo("Processing tasks across %d worker(s):\n", len(order))
	for _, w := range order {
		tasks := byWorker[w]
		c.echo("Worker: %s (%d task(s))", w, len(tasks))
		for _, t := range tasks {
			c.echo("  %s  %-20s bank=%s  running=%s  last_update=%s ago",
				t.OperationID.String()[:8], t.OperationType, t.BankID, admin.Timedelta(t.RunningFor), admin.Timedelta(t.LastUpdateAgo))
		}
		c.echo("")
	}
	return nil
}
