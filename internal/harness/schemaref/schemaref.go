// Package schemaref runs the schema steps of startup on both sides for the schema gate (G1.3)
// and the schema integration tests: the reference through ref.py in the reference venv, the port
// through internal/db/schema. Until internal/banks exists, the port's bank create and delete are
// stand-ins here built from the reference's SQL and the schema package's index functions.
package schemaref

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
)

//go:embed ref.py
var refScript []byte

// Side is the reference or the port.
type Side string

const (
	Py Side = "py"
	Go Side = "go"
)

// Env is a server environment built from a harness profile.
type Env struct {
	Profile string
	Vars    []string // KEY=value, later entries win
}

// LoadEnv expands harness/profiles/<profile>.env under root; the placeholders get inert values
// (the schema steps reach no proxy and bind no port) and the database URL.
func LoadEnv(root, profile, dbURL, scratch string) (Env, error) {
	p, err := proc.LoadProfile(filepath.Join(root, "harness", "profiles"), profile)
	if err != nil {
		return Env{}, err
	}
	vars, err := p.Expand(map[string]string{
		"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": dbURL, "HSRUN_PROXY_URL": "http://127.0.0.1:9", "HSRUN_FLASHRANK_CACHE": scratch,
	})
	if err != nil {
		return Env{}, err
	}
	return Env{Profile: profile, Vars: vars}, nil
}

// With returns e with KEY=value entries appended.
func (e Env) With(kv ...string) Env {
	return Env{Profile: e.Profile, Vars: append(append([]string(nil), e.Vars...), kv...)}
}

// Runner runs the steps; Py is the reference interpreter, Dir a scratch directory.
type Runner struct {
	Py  string
	Dir string
}

// RefPython is $REF_PY, else $HS_REF_PY, else .venv-ref/bin/python under root.
func RefPython(root string) string {
	for _, v := range []string{"REF_PY", "HS_REF_PY"} {
		if p := os.Getenv(v); p != "" {
			return p
		}
	}
	return filepath.Join(root, ".venv-ref", "bin", "python")
}

// Result is one reference step: its log (stderr) and the exception text when it failed.
type Result struct {
	Log   string
	Error string
	Type  string
}

func (r *Runner) script() (string, error) {
	path := filepath.Join(r.Dir, "schemaref.py")
	if b, err := os.ReadFile(path); err == nil && bytes.Equal(b, refScript) {
		return path, nil
	}
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, refScript, 0o644)
}

// RunPy runs one ref.py command with env plus HINDSIGHT_API_DATABASE_SCHEMA=schema.
func (r *Runner) RunPy(ctx context.Context, env Env, cmd, url, schemaName, arg string) (Result, error) {
	script, err := r.script()
	if err != nil {
		return Result{}, err
	}
	c := exec.CommandContext(ctx, r.Py, "-I", "-B", script, cmd, url, schemaName, arg)
	c.Env = append([]string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME")}, env.With("HINDSIGHT_API_DATABASE_SCHEMA="+schemaName).Vars...)
	c.Dir = r.Dir
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	runErr := c.Run()
	res := Result{Log: stderr.String()}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Type  string `json:"type"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &out); err != nil {
		return res, fmt.Errorf("ref.py %s: no result (exit %v)\n%s", cmd, runErr, tail(res.Log))
	}
	res.Error, res.Type = out.Error, out.Type
	return res, nil
}

func tail(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	return strings.Join(lines, "\n")
}

// GoConfig loads the port's configuration from env for one schema.
func GoConfig(env Env, schemaName string) (*config.Config, error) {
	return config.Load(env.With("HINDSIGHT_API_DATABASE_SCHEMA=" + schemaName).Vars)
}

// Start runs one side's startup schema steps for schemaName at dim; a reference failure comes
// back as an error with the exception text.
func (r *Runner) Start(ctx context.Context, side Side, env Env, url, schemaName string, dim int) (Result, error) {
	if side == Py {
		res, err := r.RunPy(ctx, env, "migrate", url, schemaName, strconv.Itoa(dim))
		if err == nil && res.Error != "" {
			err = errors.New(res.Error)
		}
		return res, err
	}
	cfg, err := GoConfig(env, schemaName)
	if err != nil {
		return Result{}, err
	}
	actions, err := schema.Startup(ctx, schema.URL(&cfg.Static, url), schema.OptionsFromConfig(&cfg.Static, dim))
	res := Result{Log: fmt.Sprint(actions)}
	if err != nil {
		res.Error = err.Error()
	}
	return res, err
}

// CreateBank creates a bank on one side; the port side opens a small pool on url.
func (r *Runner) CreateBank(ctx context.Context, side Side, env Env, url, schemaName, bank string) error {
	if side == Py {
		return r.pyStep(ctx, env, "create-bank", url, schemaName, bank)
	}
	cfg, err := GoConfig(env, schemaName)
	if err != nil {
		return err
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		return err
	}
	defer p.Close()
	return GoCreateBank(ctx, p, schemaName, bank, cfg.Static.VectorIndexMinRows)
}

// DeleteBank deletes a bank on one side.
func (r *Runner) DeleteBank(ctx context.Context, side Side, env Env, url, schemaName, bank string) error {
	if side == Py {
		return r.pyStep(ctx, env, "delete-bank", url, schemaName, bank)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		return err
	}
	defer p.Close()
	return GoDeleteBank(ctx, p, schemaName, bank)
}

func (r *Runner) pyStep(ctx context.Context, env Env, cmd, url, schemaName, bank string) error {
	res, err := r.RunPy(ctx, env, cmd, url, schemaName, bank)
	if err == nil && res.Error != "" {
		err = fmt.Errorf("ref.py %s: %s: %s", cmd, res.Type, res.Error)
	}
	return err
}

// GoCreateBank is the lazy bank create: the reference's row insert and, when per-bank indexes
// are eager, the three indexes, in one transaction retried as a whole.
func GoCreateBank(ctx context.Context, p *pool.Pool, schemaName, bank string, minRows int) error {
	return p.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		internalID := ids.NewUUID().String()
		var inserted *string
		err := c.QueryRow(ctx, `
        INSERT INTO `+fq.Quote(schemaName)+`.banks (bank_id, name, disposition, mission, internal_id)
        VALUES ($1, $2, $3::jsonb, $4, $5)
        ON CONFLICT (bank_id) DO NOTHING
        RETURNING bank_id
        `, bank, bank, `{"skepticism": 3, "literalism": 3, "empathy": 3}`, "", internalID).Scan(&inserted)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && inserted == nil {
			return nil
		}
		if err != nil {
			return err
		}
		if !schema.PerBankIndexesEager(minRows) {
			return nil
		}
		return schema.CreateBankVectorIndexes(ctx, c, schemaName, bank, internalID)
	})
}

// GoDeleteBank deletes the bank row, then drops its indexes on an autocommit connection, retried
// as the reference retries it.
func GoDeleteBank(ctx context.Context, p *pool.Pool, schemaName, bank string) error {
	var internalID *string
	err := p.RetryTx(ctx, func(ctx context.Context, c *tx.Conn) error {
		return c.QueryRow(ctx, "DELETE FROM "+fq.Quote(schemaName)+".banks WHERE bank_id = $1 RETURNING internal_id::text", bank).Scan(&internalID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || internalID == nil {
		return err
	}
	return pool.Retry(ctx, 7, func(ctx context.Context) error {
		c, err := p.Acquire(ctx)
		if err != nil {
			return err
		}
		defer c.Release()
		return schema.DropBankVectorIndexes(ctx, c, schemaName, *internalID)
	})
}
