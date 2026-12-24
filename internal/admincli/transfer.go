package admincli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pg0"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	dbschema "github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entities"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/transfer"
)

var (
	historyOption     = option{"--include-history", "", true}
	exportBankOptions = []option{schemaOption, {"--bank", "-b", false}, {"--output", "-o", false}, historyOption}
	importBankOptions = []option{schemaOption, {"--archive", "-a", false}, {"--target-bank", "", false}, historyOption}
)

func required(a args, name, short string) (string, error) {
	v, ok := a.values[name]
	if !ok {
		return "", &usageError{fmt.Sprintf("Missing option '--%s' / '%s'.", name, short)}
	}
	return v, nil
}

func targetSchema(cfg *config.Config, a args) string {
	if s := a.values["schema"]; s != "" {
		return s
	}
	return baseSchema(cfg)
}

// openEngine is an engine on the configured database; model is nil for a command that only reads.
func (c *cli) openEngine(ctx context.Context, cfg *config.Config, model *embeddings.Client) (*engine.Engine, error) {
	auth, err := apikey.FromEnv(c.environ, cfg.Static.DatabaseSchema)
	if err != nil {
		return nil, err
	}
	uri, _, err := pg0.Resolve(ctx, cfg.Static.DatabaseURL)
	if err != nil {
		return nil, err
	}
	modelID := ""
	if model != nil {
		modelID = model.ModelID()
		if _, err := dbschema.Startup(ctx, dbschema.URL(&cfg.Static, uri), dbschema.OptionsFromConfig(&cfg.Static, model.Dimension())); err != nil {
			return nil, err
		}
	}
	p, err := pool.Open(ctx, pool.OptionsFromConfig(&cfg.Static, uri, modelID))
	if err != nil {
		return nil, err
	}
	return engine.New(cfg, p, auth, clock.Real{}), nil
}

func (c *cli) exportBank(ctx context.Context, a args) error {
	bank, err := required(a, "bank", "-b")
	if err != nil {
		return err
	}
	output, err := required(a, "output", "-o")
	if err != nil {
		return err
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	if _, _, err := c.fileStorage(cfg, "export-bank"); err != nil {
		return err
	}
	schema := targetSchema(cfg, a)
	c.echo("Exporting bank '%s' from schema '%s'...", bank, schema)
	e, err := c.openEngine(ctx, cfg, nil)
	if err != nil {
		return err
	}
	defer e.Close()
	svc := &transfer.Service{Engine: e, Banks: banks.New(e)}
	size, err := writeFile(output, func(w io.Writer) error {
		return svc.ExportBank(fq.WithSchema(ctx, schema), w, bank, transfer.Scope{Data: true, BankConfig: true, History: a.flags["include-history"]})
	})
	var missing *transfer.BankNotFoundError
	if errors.As(err, &missing) {
		_, _ = fmt.Fprintf(c.errOut, "Error: bank '%s' not found in schema '%s' of %s; no archive written.\n", bank, schema, maskURL(cfg.Static.DatabaseURL))
		return exitError(1)
	}
	if err != nil {
		return err
	}
	c.echo("Exported bank '%s' to %s (%d bytes)", bank, output, size)
	return nil
}

// writeFile puts what write produces at path once it is complete.
func writeFile(path string, write func(io.Writer) error) (size int64, err error) {
	tmp := path + ".tmp." + ids.NewHex()[:8]
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err = write(f); err == nil {
		size, err = f.Seek(0, io.SeekEnd)
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return 0, err
	}
	return size, os.Rename(tmp, path)
}

func maskURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the configured database"
	}
	credentials := ""
	if u.User != nil {
		credentials = "***:***@"
		u.User = nil
	}
	return strings.Replace(u.String(), "://", "://"+credentials, 1)
}

func (c *cli) importBank(ctx context.Context, a args) error {
	archive, err := required(a, "archive", "-a")
	if err != nil {
		return err
	}
	cfg, err := c.config()
	if err != nil {
		return err
	}
	if _, _, err := c.fileStorage(cfg, "import-bank"); err != nil {
		return err
	}
	schema := targetSchema(cfg, a)
	c.echo("Importing bank archive '%s' into schema '%s'...", archive, schema)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	model, err := embeddings.Open(ctx, &cfg.Static, c.environ)
	if err != nil {
		return err
	}
	e, err := c.openEngine(ctx, cfg, model)
	if err != nil {
		return err
	}
	defer e.Close()
	rec := llmtrace.NewRecorder(&cfg.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
	pl, err := runtime.NewPipeline(e, e.Clock, model, rec, entities.NewResolver(e))
	if err != nil {
		return err
	}
	svc := &transfer.Service{Engine: e, Banks: banks.New(e), Pipeline: pl}
	r, err := svc.ImportBank(fq.WithSchema(ctx, schema), f, st.Size(), a.values["target-bank"],
		transfer.Scope{Data: true, BankConfig: true, History: a.flags["include-history"]}, "")
	if err != nil {
		return err
	}
	c.echo("Imported bank '%s': %d doc(s), %d fact(s), %d observation(s), %d mental model(s), %d mm-history row(s), "+
		"%d page(s), %d directive(s), %d webhook(s), %d history row(s)", r.BankID, r.Documents, r.Facts, r.Observations,
		r.MentalModels, r.MentalModelHistory, r.Pages, r.Directives, r.Webhooks, r.HistoryRows)
	return nil
}
