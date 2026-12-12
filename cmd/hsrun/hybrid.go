package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/worker"
)

// The hybrid server under test is the dogfood topology (DF-DV-22, DF-DV-31): hsfront in front of
// the Go server, replaying a Go 501 to the Python server; both workers share the database, the Go
// worker claims only the task types it runs.
const (
	kindHybrid     = "hybrid"
	hybridGoWorker = "hsrun-hybrid-go"
	// HybridLog is the hsfront request log of a hybrid run, appended across server restarts.
	HybridLog = "hsfront.jsonl"
	// HybridWorkers is the hybrid run's queue by operation type, status and worker side.
	HybridWorkers = "hybrid-workers.json"
)

func checkRunKind(k string) error {
	if k == kindHybrid {
		return nil
	}
	if err := checkKind(k); err != nil {
		return fmt.Errorf("server %q: want python, go or hybrid", k)
	}
	return nil
}

// frontBinary returns --front-bin, or builds ./cmd/hsfront into runs/cache/bin.
func (t *tools) frontBinary(ctx context.Context, flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	out := filepath.Join(t.Root, "runs", "cache", "bin", "hsfront")
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./cmd/hsfront")
	cmd.Dir = t.Root
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/hsfront: %w\n%s", err, b)
	}
	return out, nil
}

// Go worker claims of --hybrid-go-claim: the deployed one (worker.PortedOnly), or every type the
// worker executes (worker.ExecutableOnly; the hsstress build's HSSTRESS_GO_CLAIM=executable).
const (
	claimPorted     = "ported"
	claimExecutable = "executable"
)

func checkHybridClaim(c string) error {
	if c != claimPorted && c != claimExecutable {
		return fmt.Errorf("--hybrid-go-claim %q: want %s or %s", c, claimPorted, claimExecutable)
	}
	return nil
}

func hybridGoClaims(claim string) []string {
	if claim == claimExecutable {
		return slices.Clone(worker.ExecutableOnly().OperationTypes)
	}
	return slices.Clone(worker.PortedOnly().OperationTypes)
}

// hybridEnv is the Go side's env: the Python side's with its own port, worker id and claim filter.
func hybridEnv(env []string, goPort int, claim string) []string {
	o := map[string]string{
		"HINDSIGHT_API_PORT":                    strconv.Itoa(goPort),
		"HINDSIGHT_API_WORKER_ID":               hybridGoWorker,
		"HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY": "true",
	}
	if claim == claimExecutable {
		delete(o, "HINDSIGHT_GO_WORKER_CLAIM_PORTED_ONLY")
		o["HSSTRESS_GO_CLAIM"] = claimExecutable
	}
	return applyOverrides(append([]string(nil), env...), o)
}

// hybridPythonEnv is the Python side's env; without its worker every task waits for the Go claim.
func hybridPythonEnv(env []string, worker bool) []string {
	if worker {
		return env
	}
	return applyOverrides(append([]string(nil), env...), map[string]string{"HINDSIGHT_API_WORKER_ENABLED": "false"})
}

// startHybrid starts Python on the expanded env's port, then Go and hsfront on ports of their own,
// and returns hsfront's URL. Each server start opens a startup window of the proxy.
func (p *harnessServer) startHybrid(ctx context.Context, env []string, pyPort int) (string, error) {
	goPort, err := pgctl.FreePort()
	if err != nil {
		return "", err
	}
	frontPort, err := pgctl.FreePort()
	if err != nil {
		return "", err
	}
	maint := p.s.profile.Meta("MAINTENANCE")
	p.proxy.ServerStart()
	py, err := p.s.tools.startSUT(ctx, sutSpec{Kind: kindPython, Name: fmt.Sprintf("python-%d", p.starts), Dir: p.dir,
		Env: hybridPythonEnv(env, p.s.flags.hybridPyWorker), Port: pyPort, Pre: p.pre, Maintenance: maint})
	if err != nil {
		return "", err
	}
	p.hybrid = append(p.hybrid, py)
	p.proxy.ServerStart()
	gs, err := p.s.tools.startSUT(ctx, sutSpec{Kind: kindGo, Name: fmt.Sprintf("go-%d", p.starts), Dir: p.dir,
		Env: hybridEnv(env, goPort, p.s.flags.hybridClaim), Port: goPort, Pre: p.pre, GoBin: p.s.goBin, Maintenance: maint})
	if err != nil {
		return "", errors.Join(err, p.stopHybrid())
	}
	p.hybrid = append(p.hybrid, gs)
	front, err := proc.StartServer(ctx, proc.ServerSpec{Name: fmt.Sprintf("hsfront-%d", p.starts), Path: p.s.frontBin,
		Args: []string{"-listen", "127.0.0.1:" + strconv.Itoa(frontPort), "-go", gs.BaseURL, "-python", py.BaseURL,
			"-log", filepath.Join(p.dir, HybridLog)},
		Env: baseEnv(), WorkDir: filepath.Join(p.dir, "hsfront-cwd"), Port: frontPort,
		LogPath: filepath.Join(p.dir, fmt.Sprintf("hsfront-%d.log", p.starts)), Ready: 30 * time.Second})
	if err != nil {
		return "", errors.Join(err, p.stopHybrid())
	}
	p.hybrid = append(p.hybrid, front)
	return front.BaseURL, nil
}

// stopHybrid writes the queue's worker split, then stops hsfront, Go and Python.
func (p *harnessServer) stopHybrid() error {
	err := p.writeHybridWorkers(context.Background())
	for i := len(p.hybrid) - 1; i >= 0; i-- {
		err = errors.Join(err, p.hybrid[i].Stop())
	}
	p.hybrid = nil
	return err
}

type hybridRow struct {
	OperationType string `json:"operation_type"`
	Status        string `json:"status"`
	Worker        string `json:"worker"` // go | python | none
	N             int    `json:"n"`
}

type hybridWorkers struct {
	GoWorkerID string      `json:"go_worker_id"`
	GoClaims   []string    `json:"go_claims"` // operation types the Go worker may claim
	Rows       []hybridRow `json:"rows"`
}

func (p *harnessServer) writeHybridWorkers(ctx context.Context) error {
	rows, err := p.db.Query(ctx, `SELECT operation_type, status,
		CASE WHEN worker_id IS NULL THEN 'none' WHEN worker_id = $1 THEN 'go' ELSE 'python' END, count(*)
		FROM `+pgx.Identifier{p.s.schema, "async_operations"}.Sanitize()+` GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, hybridGoWorker)
	if err != nil {
		return fmt.Errorf("hybrid worker split: %w", err)
	}
	w := hybridWorkers{GoWorkerID: hybridGoWorker, GoClaims: hybridGoClaims(p.s.flags.hybridClaim), Rows: []hybridRow{}}
	for rows.Next() {
		var r hybridRow
		if err := rows.Scan(&r.OperationType, &r.Status, &r.Worker, &r.N); err != nil {
			rows.Close()
			return err
		}
		w.Rows = append(w.Rows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	return writeFile(filepath.Join(p.dir, HybridWorkers), w)
}

// restoreSeed loads a pg_dump -Fc archive into the run's database before the first server start. Under a
// lazy-vector-index profile the archive's per-bank HNSW indexes are dropped (H-39): their build is
// randomized, so recall over them is not reproducible between runs.
func (s *session) restoreSeed(ctx context.Context, pc *pgCluster, dir string) error {
	if s.flags.seed == "" {
		return nil
	}
	if _, err := os.Stat(s.flags.seed); err != nil {
		return fmt.Errorf("--seed: %w", err)
	}
	if err := pgRestore(ctx, s.tools.PGBin, pc.pg.DatabaseURL(), s.flags.seed, filepath.Join(dir, "pg_restore.log")); err != nil {
		return err
	}
	if !s.lazyIdx {
		return nil
	}
	rows, err := pc.db.Query(ctx, `SELECT n.nspname, c.relname FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE i.indrelid = (quote_ident($1) || '.memory_units')::regclass AND c.relname LIKE 'idx\_mu\_emb\_%'
		ORDER BY 2`, s.schema)
	if err != nil {
		return fmt.Errorf("seed vector indexes: %w", err)
	}
	var drop []string
	for rows.Next() {
		var ns, name string
		if err := rows.Scan(&ns, &name); err != nil {
			rows.Close()
			return err
		}
		drop = append(drop, pgx.Identifier{ns, name}.Sanitize())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ix := range drop {
		if _, err := pc.db.Exec(ctx, "DROP INDEX "+ix); err != nil {
			return fmt.Errorf("seed: drop %s: %w", ix, err)
		}
	}
	fmt.Printf("   seed: %d per-bank vector index(es) dropped (lazy-vector-index profile, H-39)\n", len(drop))
	return nil
}
