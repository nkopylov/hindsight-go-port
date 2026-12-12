package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
)

// The self-link repro: a streaming retain commits its units, then records the facts_committed
// checkpoint on its operation and runs the final semantic ANN pass. A worker killed between the
// commit and the checkpoint leaves committed units that the retry does not pass to the ANN, so they
// never get their semantic self-link (links_semantic_self_once). The barrier is a trigger that makes
// the checkpoint UPDATE wait on an advisory lock the harness holds; the waiting backend is terminated
// after the kill, so the checkpoint never lands.

const reproTrigger = `
CREATE OR REPLACE FUNCTION harness.hold_checkpoint() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.result_metadata ? 'facts_committed' AND NOT coalesce(OLD.result_metadata ? 'facts_committed', false) THEN
        PERFORM pg_advisory_xact_lock(431431);
    END IF;
    RETURN NEW;
END
$$;
CREATE OR REPLACE TRIGGER harness_hold_checkpoint BEFORE UPDATE ON public.async_operations
    FOR EACH ROW EXECUTE FUNCTION harness.hold_checkpoint();`

// ReproResult is DIR/repro-<side>.json.
type ReproResult struct {
	Side            string `json:"side"`
	HeldCheckpoint  bool   `json:"held_checkpoint"`
	UnitsAtKill     int    `json:"units_at_kill"`
	OpStatus        string `json:"op_status"`
	RetryCount      int    `json:"retry_count"`
	Units           int    `json:"units"`
	UnitsWithSelf   int    `json:"units_with_self_link"`
	InvariantRows   int    `json:"links_semantic_self_once_rows"`
	ReproducedState bool   `json:"reproduced"` // committed units without a self-link after the retry
}

func cmdRepro(args []string) error {
	fs := flag.NewFlagSet("repro-selflink", flag.ContinueOnError)
	o := &runOpts{quiesce: 3 * time.Minute}
	side := fs.String("side", "python", "worker side: python or go")
	fs.StringVar(&o.out, "out", "", "output directory (replaced)")
	fs.StringVar(&o.goBin, "go-bin", "", "hindsight-api built with -tags hsstress (default: build)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.out == "" || (*side != "python" && *side != "go") {
		return errors.New("repro-selflink: --out and --side python|go are required")
	}
	ctx := context.Background()
	t, err := findTools(ctx, o.goBin)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(o.out); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(o.out, "logs"), 0o755); err != nil {
		return err
	}
	dir, err := filepath.Abs(o.out)
	if err != nil {
		return err
	}
	h := &handover{run: &run{o: o, t: t, dir: dir, meta: Meta{Fleet: "repro"}}}
	defer func() { _ = h.teardown() }()
	res, err := h.reproSelfLink(ctx, *side)
	if werr := writeJSON(filepath.Join(dir, "repro-"+*side+".json"), res); werr != nil {
		err = errors.Join(err, werr)
	}
	fmt.Printf("repro-selflink %s: %+v\n", *side, res)
	return err
}

func (h *handover) reproSelfLink(ctx context.Context, side string) (ReproResult, error) {
	res := ReproResult{Side: side}
	var err error
	if h.up, err = startUpstream(filepath.Join(h.dir, "proxy.jsonl"), 1, 0); err != nil {
		return res, err
	}
	if h.pg, err = startCluster(ctx, h.t, h.dir); err != nil {
		return res, err
	}
	if h.db, err = pgx.Connect(ctx, h.pg.url); err != nil {
		return res, err
	}
	if h.py, err = h.newMember("api-python", "python", "api", "HINDSIGHT_API_WORKER_ENABLED", "false"); err != nil {
		return res, err
	}
	if err := h.py.start(ctx); err != nil {
		return res, err
	}
	h.apis = append(h.apis, h.py)
	if err := installHarness(ctx, h.db, h.t.root); err != nil {
		return res, err
	}
	w, err := h.newMember(side+"-r", side, "worker")
	if err != nil {
		return res, err
	}
	h.workers = []*member{w}
	if err := w.start(ctx); err != nil {
		return res, err
	}
	if _, err := h.db.Exec(ctx, reproTrigger); err != nil {
		return res, err
	}
	holder, err := pgx.Connect(ctx, h.pg.url)
	if err != nil {
		return res, err
	}
	defer func() { _ = holder.Close(context.Background()) }()
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_lock(431431)"); err != nil {
		return res, err
	}
	h.apiURL = h.py.url()
	bank := "repro-selflink"
	if st, b, err := h.call(ctx, "PUT", "/v1/default/banks/"+bank, map[string]any{"mission": "repro"}); err != nil || st/100 != 2 {
		return res, fmt.Errorf("bank: %d %s %v", st, b, err)
	}
	st, b, err := h.call(ctx, "POST", retainPath(bank), map[string]any{"async": true, "items": []any{map[string]any{
		"content":   "Greta Lind repaired the kitchen window in Basel on 12 May 2026.",
		"timestamp": "2026-05-12T09:00:00+01:00", "document_id": "held"}}})
	if err != nil || st/100 != 2 {
		return res, fmt.Errorf("retain: %d %s %v", st, b, err)
	}
	var waiter int
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		err := h.db.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = 431431 AND NOT granted`).Scan(&waiter)
		if err != nil {
			return res, err
		}
		if waiter > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	res.HeldCheckpoint = waiter > 0
	if !res.HeldCheckpoint {
		return res, errors.New("the checkpoint UPDATE never reached the barrier")
	}
	if err := h.db.QueryRow(ctx, `SELECT count(*) FROM public.memory_units WHERE bank_id = $1`, bank).Scan(&res.UnitsAtKill); err != nil {
		return res, err
	}
	pid, _ := w.kill()
	if _, err := h.db.Exec(ctx, `INSERT INTO harness._kills (worker_id, pid) VALUES ($1, $2)`, w.Name, pid); err != nil {
		return res, err
	}
	if _, err := h.db.Exec(ctx, `SELECT pg_terminate_backend(l.pid) FROM pg_locks l
		WHERE l.locktype = 'advisory' AND l.objid = 431431 AND NOT l.granted`); err != nil {
		return res, err
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := holder.Exec(ctx, "SELECT pg_advisory_unlock(431431)"); err != nil {
		return res, err
	}
	if _, err := h.db.Exec(ctx, `DROP TRIGGER harness_hold_checkpoint ON public.async_operations`); err != nil {
		return res, err
	}
	if err := w.start(ctx); err != nil {
		return res, err
	}
	if err := h.waitBank(ctx, bank, false); err != nil {
		return res, err
	}
	if err := h.db.QueryRow(ctx, `SELECT status, retry_count FROM public.async_operations
		WHERE bank_id = $1 AND operation_type = 'retain'`, bank).Scan(&res.OpStatus, &res.RetryCount); err != nil {
		return res, err
	}
	if err := h.db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE EXISTS (SELECT 1 FROM public.memory_links l
		WHERE l.from_unit_id = u.id AND l.to_unit_id = u.id AND l.link_type = 'semantic'))
		FROM public.memory_units u WHERE u.bank_id = $1 AND u.fact_type IN ('world', 'experience')`, bank).Scan(&res.Units, &res.UnitsWithSelf); err != nil {
		return res, err
	}
	inv, err := os.ReadFile(filepath.Join(h.t.root, "harness", "sql", "invariants", "links_semantic_self_once.sql"))
	if err != nil {
		return res, err
	}
	if err := h.db.QueryRow(ctx, "SELECT count(*) FROM (\n"+string(inv)+"\n) x").Scan(&res.InvariantRows); err != nil {
		return res, err
	}
	res.ReproducedState = res.UnitsAtKill > 0 && res.Units > res.UnitsWithSelf && res.InvariantRows > 0
	return res, nil
}
