// Command hindsight-admin is the administrative CLI: backup, restore, decommission-worker,
// decommission-workers and worker-status.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/admin"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/dotenv"
)

func main() {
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
}

type args struct {
	positional []string
	schema     string
	yes        bool
}

const usageText = `Usage: hindsight-admin COMMAND [ARGS]...

Commands:
  backup OUTPUT [--schema S]                 Backup the Hindsight database to a zip file.
  restore INPUT [--schema S] [--yes]         Restore the database from a backup file.
  decommission-worker ID [--schema S] [--yes]
                                             Release all tasks owned by a worker.
  decommission-workers [--schema S] [--yes]  Release all processing tasks from all workers.
  worker-status [--schema S]                 Show all currently processing tasks grouped by worker.
`

type usageError struct{ msg string }

func (e *usageError) Error() string { return e.msg }

func parseArgs(in []string, withYes bool) (args, error) {
	a := args{schema: "public"}
	for i := 0; i < len(in); i++ {
		s := in[i]
		switch {
		case s == "--schema" || s == "-s":
			if i+1 >= len(in) {
				return a, &usageError{fmt.Sprintf("Option '%s' requires an argument.", s)}
			}
			i++
			a.schema = in[i]
		case strings.HasPrefix(s, "--schema="):
			a.schema = strings.TrimPrefix(s, "--schema=")
		case withYes && (s == "--yes" || s == "-y"):
			a.yes = true
		case strings.HasPrefix(s, "-") && s != "-":
			return a, &usageError{fmt.Sprintf("No such option: %s", s)}
		default:
			a.positional = append(a.positional, s)
		}
	}
	return a, nil
}

func run(argv, environ []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &cli{environ: environ, in: bufio.NewReader(stdin), out: stdout, errOut: stderr}
	if len(argv) == 0 || argv[0] == "--help" || argv[0] == "-h" {
		_, _ = io.WriteString(stdout, usageText)
		return 0
	}
	cmd, rest := argv[0], argv[1:]
	type spec struct {
		npos    int
		withYes bool
		fn      func(context.Context, args) error
	}
	specs := map[string]spec{
		"backup":               {1, false, c.backup},
		"restore":              {1, true, c.restore},
		"decommission-worker":  {1, true, c.decommissionWorker},
		"decommission-workers": {0, true, c.decommissionWorkers},
		"worker-status":        {0, false, c.workerStatus},
	}
	sp, ok := specs[cmd]
	if !ok {
		_, _ = fmt.Fprintf(stderr, "%sError: No such command '%s'.\n", usageText, cmd)
		return 2
	}
	a, err := parseArgs(rest, sp.withYes)
	if err == nil && len(a.positional) != sp.npos {
		err = &usageError{fmt.Sprintf("expected %d argument(s), got %d", sp.npos, len(a.positional))}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%sError: %v\n", usageText, err)
		return 2
	}
	err = sp.fn(context.Background(), a)
	var exit exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return int(exit)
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
	cfg, err := config.Load(c.environ)
	if err != nil {
		return "", err
	}
	if cfg.Static.DatabaseURL == "" {
		_, _ = fmt.Fprintln(c.errOut, "Error: Database URL not configured.")
		_, _ = fmt.Fprintln(c.errOut, "Set HINDSIGHT_API_DATABASE_URL environment variable.")
		return "", exitError(1)
	}
	return cfg.Static.DatabaseURL, nil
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
	return pgx.Connect(ctx, uri)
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
