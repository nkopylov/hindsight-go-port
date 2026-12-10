package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

// The handover test (plan risk R5): rows written by one side are executed by the other, both fresh
// rows and rows the first side's worker retried or deferred (its retry_count, next_retry_at and
// result_metadata), before the full stress.

// HandoverPhase is one phase of handover.json.
type HandoverPhase struct {
	Name       string         `json:"name"`
	Bank       string         `json:"bank"`
	Writer     string         `json:"writer"`
	Runner     string         `json:"runner"`
	First      string         `json:"first_worker,omitempty"` // the worker that retried or deferred under faults
	Submitted  int            `json:"submitted"`
	Statuses   map[string]int `json:"statuses"`
	Handed     []string       `json:"handed_over,omitempty"` // rows parked by the first worker: type, retry_count, metadata keys
	ExecBySide map[string]int `json:"exec_by_side"`
	OK         bool           `json:"ok"`
	Detail     string         `json:"detail,omitempty"`
}

type handover struct {
	*run
	py, gw *member // API servers
}

func cmdHandover(args []string) error {
	fs := flag.NewFlagSet("handover", flag.ContinueOnError)
	o := &runOpts{seed: 7, quiesce: 5 * time.Minute, hookFails: 1}
	fs.StringVar(&o.out, "out", "", "output directory (replaced)")
	fs.StringVar(&o.goBin, "go-bin", "", "hindsight-api built with -tags hsstress (default: build)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.out == "" {
		return errors.New("handover: --out is required")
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
	h := &handover{run: &run{o: o, t: t, dir: dir, meta: Meta{Fleet: "handover"}}}
	defer func() { _ = h.teardown() }()
	phases, err := h.do(ctx)
	if werr := writeJSON(filepath.Join(dir, "handover.json"), phases); werr != nil {
		err = errors.Join(err, werr)
	}
	ok := err == nil
	for _, p := range phases {
		mark := "PASS"
		if !p.OK {
			mark, ok = "FAIL", false
		}
		fmt.Printf("%s %-22s writer=%-6s runner=%-6s first=%-6s %v handed=%d exec=%v %s\n", mark, p.Name, p.Writer, p.Runner, p.First,
			p.Statuses, len(p.Handed), p.ExecBySide, p.Detail)
	}
	if !ok {
		return errors.Join(err, errors.New("handover failed"))
	}
	fmt.Println("hsstress handover: PASS")
	return nil
}

func (h *handover) do(ctx context.Context) ([]HandoverPhase, error) {
	var err error
	if h.up, err = startUpstream(filepath.Join(h.dir, "proxy.jsonl"), 7, 1.0); err != nil {
		return nil, err
	}
	if h.pg, err = startCluster(ctx, h.t, h.dir); err != nil {
		return nil, err
	}
	if h.db, err = pgx.Connect(ctx, h.pg.url); err != nil {
		return nil, err
	}
	if h.py, err = h.newMember("api-python", "python", "api", "HINDSIGHT_API_WORKER_ENABLED", "false"); err != nil {
		return nil, err
	}
	if err := h.py.start(ctx); err != nil {
		return nil, err
	}
	h.apis = append(h.apis, h.py)
	if err := installHarness(ctx, h.db, h.t.root); err != nil {
		return nil, err
	}
	if h.gw, err = h.newMember("api-go", "go", "api", "HINDSIGHT_API_WORKER_ENABLED", "false"); err != nil {
		return nil, err
	}
	if err := h.gw.start(ctx); err != nil {
		return nil, err
	}
	h.apis = append(h.apis, h.gw)
	goW, err := h.newMember("go-h", "go", "worker")
	if err != nil {
		return nil, err
	}
	pyW, err := h.newMember("py-h", "python", "worker")
	if err != nil {
		return nil, err
	}
	h.workers = []*member{goW, pyW}
	specs := []struct {
		name   string
		writer *member
		first  *member
		runner *member
	}{
		{"go-writes-python-runs", h.gw, nil, pyW},
		{"python-writes-go-runs", h.py, nil, goW},
		{"go-retries-python-runs", h.gw, goW, pyW},
		{"python-retries-go-runs", h.py, pyW, goW},
	}
	var phases []HandoverPhase
	for i, s := range specs {
		p := HandoverPhase{Name: s.name, Bank: fmt.Sprintf("hand-%c", 'a'+i), Writer: s.writer.Side, Runner: s.runner.Side}
		if s.first != nil {
			p.First = s.first.Side
		}
		perr := h.phase(ctx, &p, s.writer, s.first, s.runner)
		if perr != nil {
			p.Detail = perr.Error()
		}
		phases = append(phases, p)
		if perr != nil {
			return phases, perr
		}
	}
	suite, err := invariants.LoadSuite(filepath.Join(h.t.root, "harness", "sql"))
	if err != nil {
		return phases, err
	}
	rep, err := invariants.Run(ctx, h.db, suite, invariants.Options{Phase: invariants.PhaseAfterQuiescence, VectorIndexes: true,
		Schemas: []string{"public"}, Samples: 10})
	if err != nil {
		return phases, err
	}
	_ = writeJSON(filepath.Join(h.dir, "invariants.json"), rep)
	var bad []string
	for _, r := range rep.Results {
		if r.Rows > 0 && r.Severity == invariants.Gate {
			bad = append(bad, fmt.Sprintf("%s=%d %v", r.Name, r.Rows, r.Sample))
		}
	}
	if len(bad) > 0 {
		return phases, fmt.Errorf("invariants: %s", strings.Join(bad, "; "))
	}
	return phases, nil
}

func (h *handover) submitTo(ctx context.Context, api *member, bank string) (int, error) {
	h.apiURL = api.url()
	if st, b, err := h.call(ctx, "PUT", "/v1/default/banks/"+bank, map[string]any{"mission": "handover"}); err != nil || st/100 != 2 {
		return 0, fmt.Errorf("bank %s: %d %s %v", bank, st, b, err)
	}
	n := 0
	reqs := []struct {
		method, path string
		body         map[string]any
	}{
		{"POST", retainPath(bank), map[string]any{"async": true, "items": []any{map[string]any{"content": "Anna Keller booked the garden shed repair in Munich on 3 March 2026.", "timestamp": "2026-03-01T10:00:00+01:00", "document_id": "single", "tags": []string{"topic:home"}, "observation_scopes": [][]string{{"topic:home"}}}}}},
		{"POST", retainPath(bank), map[string]any{"async": true, "items": []any{
			map[string]any{"content": "Bruno Weiss renewed the insurance contract in Vienna on 4 April 2026.", "timestamp": "2026-04-04T09:00:00+01:00", "document_id": "batch-1"},
			map[string]any{"content": "Clara Novak organized the school trip to Graz on 9 May 2026.", "timestamp": "2026-05-09T09:00:00+01:00", "document_id": "batch-2"},
			map[string]any{"content": "David Moreau inspected the heating system in Lyon on 2 June 2026.", "timestamp": "2026-06-02T09:00:00+01:00", "document_id": "batch-3"}}}},
	}
	for i := range 3 {
		reqs = append(reqs, struct {
			method, path string
			body         map[string]any
		}{"POST", retainPath(bank), map[string]any{"async": true, "items": []any{map[string]any{
			"content":   fmt.Sprintf("Turn %d: Elena Rossi planned the birthday party in Turin for %d June 2026.", i+1, 10+i),
			"timestamp": fmt.Sprintf("2026-06-0%dT12:00:00+01:00", i+1), "document_id": "session", "update_mode": "append",
			"tags": []string{"session:h"}, "observation_scopes": "shared"}}}})
	}
	reqs = append(reqs, struct {
		method, path string
		body         map[string]any
	}{"POST", "/v1/default/banks/" + bank + "/consolidate", map[string]any{}})
	for _, q := range reqs {
		st, b, err := h.call(ctx, q.method, q.path, q.body)
		if err != nil || st/100 != 2 {
			return n, fmt.Errorf("%s %s: %d %s %v", q.method, q.path, st, b, err)
		}
		n++
	}
	return n, nil
}

const bankStateSQL = `SELECT
  count(*) FILTER (WHERE status = 'processing'),
  count(*) FILTER (WHERE status = 'pending' AND task_payload IS NOT NULL AND (next_retry_at IS NULL OR next_retry_at <= now())),
  count(*) FILTER (WHERE status = 'pending' AND task_payload IS NOT NULL AND next_retry_at > now())
FROM public.async_operations WHERE bank_id = $1`

// waitBank waits until the bank has no processing and no claimable row; parked says whether rows
// with a future next_retry_at must exist (true) or must not (false).
func (h *handover) waitBank(ctx context.Context, bank string, parked bool) error {
	deadline := time.Now().Add(h.o.quiesce)
	for time.Now().Before(deadline) {
		var proc, claimable, wait int
		if err := h.db.QueryRow(ctx, bankStateSQL, bank).Scan(&proc, &claimable, &wait); err != nil {
			return err
		}
		if proc == 0 && claimable == 0 && (wait > 0) == parked {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("bank %s did not settle (parked=%t) in %s", bank, parked, h.o.quiesce)
}

func (h *handover) phase(ctx context.Context, p *HandoverPhase, writer, first, runner *member) error {
	if first != nil {
		if err := first.start(ctx); err != nil {
			return err
		}
		h.up.setFaults(true)
	}
	n, err := h.submitTo(ctx, writer, p.Bank)
	p.Submitted = n
	if err != nil {
		return err
	}
	if first != nil {
		werr := h.waitBank(ctx, p.Bank, true)
		if err := first.stop(); err != nil {
			return err
		}
		if werr != nil {
			return werr
		}
		rows, err := h.db.Query(ctx, `SELECT operation_type || ' retry_count=' || retry_count || ' keys=' ||
			coalesce((SELECT string_agg(k, ',' ORDER BY k) FROM jsonb_object_keys(result_metadata) k), '')
			FROM public.async_operations WHERE bank_id = $1 AND status = 'pending' AND next_retry_at > now() ORDER BY created_at, operation_id`, p.Bank)
		if err != nil {
			return err
		}
		if p.Handed, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		h.up.setFaults(false)
		if _, err := h.db.Exec(ctx, `UPDATE public.async_operations SET next_retry_at = now()
			WHERE bank_id = $1 AND status = 'pending' AND next_retry_at > now()`, p.Bank); err != nil {
			return err
		}
	}
	if err := runner.start(ctx); err != nil {
		return err
	}
	werr := h.waitBank(ctx, p.Bank, false)
	if err := runner.stop(); err != nil {
		return err
	}
	if werr != nil {
		return werr
	}
	p.Statuses, p.ExecBySide = map[string]int{}, map[string]int{}
	rows, err := h.db.Query(ctx, `SELECT operation_type || ':' || status, count(*) FROM public.async_operations WHERE bank_id = $1 GROUP BY 1`, p.Bank)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		var c int
		if err := rows.Scan(&k, &c); err != nil {
			rows.Close()
			return err
		}
		p.Statuses[k] = c
	}
	rows.Close()
	rows, err = h.db.Query(ctx, `SELECT e.side, count(*) FROM harness._exec_log e
		WHERE EXISTS (SELECT 1 FROM public.async_operations o WHERE o.operation_id = ANY(e.operation_ids) AND o.bank_id = $1) GROUP BY 1`, p.Bank)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		var c int
		if err := rows.Scan(&k, &c); err != nil {
			rows.Close()
			return err
		}
		p.ExecBySide[k] = c
	}
	rows.Close()
	var problems []string
	for k, c := range p.Statuses {
		if !strings.HasSuffix(k, ":completed") {
			problems = append(problems, fmt.Sprintf("%s=%d", k, c))
		}
	}
	if p.ExecBySide[runner.Side] == 0 {
		problems = append(problems, "runner executed nothing")
	}
	if first != nil && len(p.Handed) == 0 {
		problems = append(problems, "nothing was handed over parked")
	}
	if first == nil && p.ExecBySide[otherSide(runner.Side)] > 0 {
		problems = append(problems, "the writer's side executed rows")
	}
	p.OK = len(problems) == 0
	if !p.OK {
		return fmt.Errorf("%s: %s", p.Name, strings.Join(problems, ", "))
	}
	return nil
}

func otherSide(s string) string {
	if s == "go" {
		return "python"
	}
	return "go"
}
