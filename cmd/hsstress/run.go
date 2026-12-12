package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// Fleets.
const (
	fleetMix    = "mix"    // standalone Go and Python workers, hsfront -> Go API (501 -> Python API), no API worker
	fleetPython = "py"     // the control: Python API and Python workers only
	fleetHybrid = "hybrid" // D14: hsfront -> Go API + Python API, each with its embedded worker
)

type runOpts struct {
	goWorkers, pyWorkers int
	hybrid               bool
	tasks, kills         int
	seed                 uint64
	out, goBin           string
	quiesce              time.Duration
	faultRate            float64
	hookFails            int
	keepPG               bool
}

// Meta is DIR/meta.json, the run's own account.
type Meta struct {
	Fleet          string         `json:"fleet"`
	Seed           uint64         `json:"seed"`
	Tasks          int            `json:"tasks"`
	Kills          []KillDone     `json:"kills"`
	Members        []string       `json:"members"`
	Victims        []string       `json:"victims"`
	GoWorkers      int            `json:"go_workers"`
	PyWorkers      int            `json:"py_workers"`
	RunSeconds     float64        `json:"run_seconds"`
	SubmitSeconds  float64        `json:"submit_seconds"`
	FaultSeconds   float64        `json:"fault_seconds"`
	LastRestart    float64        `json:"last_restart"`
	Quiesced       bool           `json:"quiesced"`
	QuiesceSeconds float64        `json:"quiesce_seconds"` // after the last restart
	Parked         map[string]int `json:"parked"`          // pending rows with a future next_retry_at, by type
	StrandedParent int            `json:"stranded_parents"`
	Upstream       map[string]int `json:"upstream"`
	Submits        map[string]int `json:"submits"` // by kind and outcome
	Error          string         `json:"error,omitempty"`
}

// KillDone is one executed kill.
type KillDone struct {
	At        float64 `json:"at"`
	Worker    string  `json:"worker"`
	Pid       int     `json:"pid"`
	Restarted float64 `json:"restarted"`
}

func fleetName(o *runOpts) string {
	switch {
	case o.hybrid:
		return fleetHybrid
	case o.goWorkers == 0:
		return fleetPython
	}
	return fleetMix
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	o := &runOpts{}
	fs.IntVar(&o.goWorkers, "go-workers", 3, "standalone Go workers (hindsight-api worker, hsstress build)")
	fs.IntVar(&o.pyWorkers, "py-workers", 1, "standalone Python workers (hindsight-worker)")
	fs.BoolVar(&o.hybrid, "hybrid", false, "D14 hybrid: hsfront -> Go API + Python API with their embedded workers (worker flags ignored)")
	fs.IntVar(&o.tasks, "tasks", 1000, "submissions")
	fs.IntVar(&o.kills, "kills", 10, "kill -9 of a random fleet member every U(10,30) s, restarted under the same id")
	seed := fs.Uint64("seed", 1, "seed of the task plan, the kill schedule and the faults")
	fs.StringVar(&o.out, "out", "", "run directory (replaced)")
	fs.StringVar(&o.goBin, "go-bin", "", "hindsight-api built with -tags hsstress; hsfront and hswebhook next to it (default: build)")
	fs.DurationVar(&o.quiesce, "quiesce", 10*time.Minute, "quiescence deadline after the last restart (G4.8 p.3)")
	fs.Float64Var(&o.faultRate, "fault-rate", 0.25, "embeddings fault probability in the first 60% of the run")
	fs.IntVar(&o.hookFails, "hook-fails", 20, "hswebhook answers 503 to the first N deliveries, then 200")
	fs.BoolVar(&o.keepPG, "keep-pg", false, "keep the Postgres data directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.seed = *seed
	if o.out == "" {
		return errors.New("run: --out is required")
	}
	if !o.hybrid && o.goWorkers+o.pyWorkers == 0 {
		return errors.New("run: no workers")
	}
	ctx := context.Background()
	t, err := findTools(ctx, o.goBin)
	if err != nil {
		return err
	}
	return runStress(ctx, t, o)
}

type run struct {
	o       *runOpts
	t       *tools
	dir     string
	up      *upstream
	pg      *cluster
	db      *pgx.Conn
	hook    *proc.Process
	hookURL string
	apis    []*member
	front   *proc.Server
	workers []*member
	apiURL  string
	start   time.Time
	meta    Meta
}

func runStress(ctx context.Context, t *tools, o *runOpts) (err error) {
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
	r := &run{o: o, t: t, dir: dir, meta: Meta{Fleet: fleetName(o), Seed: o.seed, Tasks: o.tasks, Submits: map[string]int{}}}
	if !o.hybrid {
		r.meta.GoWorkers, r.meta.PyWorkers = o.goWorkers, o.pyWorkers
	}
	defer func() {
		err = errors.Join(err, r.teardown())
		if err != nil {
			r.meta.Error = err.Error()
		}
		_ = writeJSON(filepath.Join(dir, "meta.json"), r.meta)
	}()
	if err := r.setup(ctx); err != nil {
		return err
	}
	return r.drive(ctx)
}

func (r *run) env(name, side string, port int, extra ...string) ([]string, error) {
	prof, err := proc.LoadProfile(filepath.Join(r.t.root, "harness", "profiles"), "prod-consol")
	if err != nil {
		return nil, err
	}
	env, err := prof.Expand(map[string]string{"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": r.pg.url,
		"HSRUN_PROXY_URL": r.up.url, "HSRUN_FLASHRANK_CACHE": r.t.flash})
	if err != nil {
		return nil, err
	}
	env = setEnv(append(baseEnv(), env...), "HINDSIGHT_API_WEBHOOK_ALLOWED_HOSTS", "127.0.0.1",
		"HINDSIGHT_API_WORKER_ID", name, "HSSTRESS_WORKER", name, "HSSTRESS_EXEC_LOG_URL", r.pg.url)
	if side == "python" {
		env = setEnv(env, "PYTHONPATH", filepath.Join(r.t.root, "harness", "stress", "pyhook"))
	} else {
		env = setEnv(env, "HSSTRESS_GO_CLAIM", "executable")
	}
	return setEnv(env, extra...), nil
}

func (r *run) newMember(name, side, role string, extra ...string) (*member, error) {
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	m := &member{Name: name, Side: side, Role: role, Port: port, dir: r.dir}
	if m.Env, err = r.env(name, side, port, extra...); err != nil {
		return nil, err
	}
	switch {
	case side == "python" && role == "api":
		m.Path, m.Args = r.t.refPy, []string{"-m", "hindsight_api.main"}
	case side == "python":
		m.Path, m.Args = r.t.refPy, []string{"-m", "hindsight_api.worker.main", "--worker-id", name, "--http-host", "127.0.0.1", "--http-port", itoa(port)}
	case role == "api":
		m.Path = r.t.goBin
	default:
		m.Path, m.Args = r.t.goBin, []string{"worker", "--worker-id", name, "--http-host", "127.0.0.1", "--http-port", itoa(port)}
	}
	return m, nil
}

func (r *run) setup(ctx context.Context) error {
	var err error
	if r.up, err = startUpstream(filepath.Join(r.dir, "proxy.jsonl"), r.o.seed, r.o.faultRate); err != nil {
		return err
	}
	hookPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	if r.hook, err = proc.Start(proc.Spec{Name: "hswebhook", Path: r.t.hookBin, Env: baseEnv(), Dir: r.dir,
		Args:    []string{"--port", itoa(hookPort), "--out", filepath.Join(r.dir, "webhook.jsonl"), "--reply", fmt.Sprintf("503x%d", max(1, r.o.hookFails)), "--reply", "200"},
		LogPath: filepath.Join(r.dir, "logs", "hswebhook.log")}); err != nil {
		return err
	}
	r.hookURL = "http://127.0.0.1:" + itoa(hookPort)
	if err := waitTCP(ctx, "127.0.0.1:"+itoa(hookPort), 30*time.Second); err != nil {
		return err
	}
	if r.pg, err = startCluster(ctx, r.t, r.dir); err != nil {
		return err
	}
	if r.db, err = pgx.Connect(ctx, r.pg.url); err != nil {
		return err
	}

	fleet := r.meta.Fleet
	apiWorker := "false"
	if fleet == fleetHybrid {
		apiWorker = "true"
	}
	py, err := r.newMember(map[bool]string{true: "py-api", false: "api-python"}[fleet == fleetHybrid], "python", "api",
		"HINDSIGHT_API_WORKER_ENABLED", apiWorker)
	if err != nil {
		return err
	}
	if err := py.start(ctx); err != nil {
		return err
	}
	r.apis = append(r.apis, py)
	if err := installHarness(ctx, r.db, r.t.root); err != nil {
		return err
	}
	r.apiURL = py.url()
	if fleet != fleetPython {
		gm, err := r.newMember(map[bool]string{true: "go-api", false: "api-go"}[fleet == fleetHybrid], "go", "api",
			"HINDSIGHT_API_WORKER_ENABLED", apiWorker)
		if err != nil {
			return err
		}
		if err := gm.start(ctx); err != nil {
			return err
		}
		r.apis = append(r.apis, gm)
		fp, err := pgctl.FreePort()
		if err != nil {
			return err
		}
		if r.front, err = proc.StartServer(ctx, proc.ServerSpec{Name: "hsfront", Path: r.t.frontBin,
			Args: []string{"-listen", "127.0.0.1:" + itoa(fp), "-go", gm.url(), "-python", py.url(), "-log", filepath.Join(r.dir, "hsfront.jsonl")},
			Env:  baseEnv(), WorkDir: filepath.Join(r.dir, "hsfront-cwd"), Port: fp, LogPath: filepath.Join(r.dir, "logs", "hsfront.log"),
			Ready: 30 * time.Second}); err != nil {
			return err
		}
		r.apiURL = r.front.BaseURL
	}
	if fleet == fleetHybrid {
		r.workers = r.apis
	} else {
		for i := 1; i <= r.o.goWorkers; i++ {
			m, err := r.newMember(fmt.Sprintf("go-%d", i), "go", "worker")
			if err != nil {
				return err
			}
			r.workers = append(r.workers, m)
		}
		for i := 1; i <= r.o.pyWorkers; i++ {
			m, err := r.newMember(fmt.Sprintf("py-%d", i), "python", "worker")
			if err != nil {
				return err
			}
			r.workers = append(r.workers, m)
		}
		var wg sync.WaitGroup
		errs := make([]error, len(r.workers))
		for i, m := range r.workers {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = m.start(ctx) }()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return err
		}
	}
	for _, m := range append(append([]*member{}, r.apis...), r.workers...) {
		if !contains(r.meta.Members, m.Name) {
			r.meta.Members = append(r.meta.Members, m.Name)
		}
	}
	for _, m := range r.workers {
		r.meta.Victims = append(r.meta.Victims, m.Name)
	}
	return r.setupBanks(ctx)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

var client = &http.Client{Timeout: 60 * time.Second}

func (r *run) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.apiURL+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func (r *run) setupBanks(ctx context.Context) error {
	for _, b := range stressBanks {
		st, body, err := r.call(ctx, "PUT", "/v1/default/banks/"+b, map[string]any{"mission": "hsstress bank"})
		if err != nil || st/100 != 2 {
			return fmt.Errorf("create bank %s: %d %s %v", b, st, body, err)
		}
	}
	for _, b := range webhookBanks {
		st, body, err := r.call(ctx, "POST", "/v1/default/banks/"+b+"/webhooks", map[string]any{"url": r.hookURL + "/hook/" + b,
			"secret": "hsstress", "event_types": []string{"retain.completed", "consolidation.completed"}})
		if err != nil || st/100 != 2 {
			return fmt.Errorf("create webhook %s: %d %s %v", b, st, body, err)
		}
	}
	return nil
}

// Submit is one line of submits.jsonl.
type Submit struct {
	Seq         int      `json:"seq"`
	Kind        string   `json:"kind"`
	T           float64  `json:"t"`
	Status      int      `json:"status"`
	Attempts    int      `json:"attempts"`
	OperationID string   `json:"operation_id,omitempty"`
	Error       string   `json:"error,omitempty"`
	Outcome     string   `json:"outcome"` // accepted | rejected | unknown
	Docs        []string `json:"docs,omitempty"`
	Marker      string   `json:"marker,omitempty"`
}

func (r *run) since() float64 { return time.Since(r.start).Seconds() }

func (r *run) sleepUntil(ctx context.Context, at float64) {
	d := time.Duration((at - r.since()) * float64(time.Second))
	if d <= 0 {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// submit sends one task. A failure that may not have reached the server (an error or a 502/503 from
// hsfront while a server restarts) is retried, except for appends, whose repetition is not harmless.
func (r *run) submit(ctx context.Context, t Task) Submit {
	s := Submit{Seq: t.Seq, Kind: t.Kind, T: r.since(), Docs: t.Docs, Marker: t.Marker}
	var body any
	if t.Body != nil {
		body = t.Body
	}
	for {
		s.Attempts++
		st, b, err := r.call(ctx, t.Method, t.Path, body)
		s.Status = st
		transient := err != nil || st == http.StatusBadGateway || st == http.StatusServiceUnavailable
		if !transient {
			var resp struct {
				OperationID string `json:"operation_id"`
			}
			_ = json.Unmarshal(b, &resp)
			s.OperationID, s.Error = resp.OperationID, ""
			s.Outcome = "accepted"
			if st/100 != 2 {
				s.Outcome = "rejected"
				s.Error = string(b)
			}
			return s
		}
		if err != nil {
			s.Error = err.Error()
		} else {
			s.Error = string(b)
		}
		if t.Kind == kindAppend || s.Attempts >= 60 || ctx.Err() != nil {
			s.Outcome = "unknown"
			return s
		}
		time.Sleep(time.Second)
	}
}

func (r *run) drive(ctx context.Context) error {
	plan := Plan(r.o.seed, r.o.tasks)
	kills := Schedule(r.o.seed, r.o.kills, len(r.workers))
	runLen := 120.0
	if len(kills) > 0 {
		runLen = kills[len(kills)-1].At
	}
	r.meta.RunSeconds, r.meta.SubmitSeconds, r.meta.FaultSeconds = runLen, 0.7*runLen, 0.6*runLen
	if err := writeJSON(filepath.Join(r.dir, "plan.json"), plan); err != nil {
		return err
	}
	smp, err := newSampler(ctx, r.pg.url, r.t.root)
	if err != nil {
		return err
	}
	sctx, stopSampler := context.WithCancel(ctx)
	defer stopSampler()
	r.start = time.Now()
	r.up.setFaults(true)
	samplerDone := make(chan struct{})
	go func() { smp.loop(sctx, r.start); close(samplerDone) }()
	faultTimer := time.AfterFunc(time.Duration(r.meta.FaultSeconds*float64(time.Second)), func() { r.up.setFaults(false) })
	defer faultTimer.Stop()

	var wg sync.WaitGroup
	var submits []Submit
	var subMu sync.Mutex
	wg.Add(1)
	go func() {
		defer wg.Done()
		sem := make(chan struct{}, 8)
		var inner sync.WaitGroup
		for _, t := range plan {
			r.sleepUntil(ctx, t.At*r.meta.SubmitSeconds)
			sem <- struct{}{}
			inner.Add(1)
			go func() {
				defer inner.Done()
				s := r.submit(ctx, t)
				<-sem
				subMu.Lock()
				submits = append(submits, s)
				subMu.Unlock()
			}()
		}
		inner.Wait()
	}()
	var killErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, k := range kills {
			r.sleepUntil(ctx, k.At)
			m := r.workers[k.Victim]
			kd := KillDone{At: r.since(), Worker: m.Name}
			pid, _ := m.kill()
			kd.Pid = pid
			if _, err := r.db.Exec(ctx, `INSERT INTO harness._kills (worker_id, pid) VALUES ($1, $2)`, m.Name, pid); err != nil {
				killErr = errors.Join(killErr, err)
			}
			time.Sleep(time.Second)
			if err := m.start(ctx); err != nil {
				killErr = errors.Join(killErr, fmt.Errorf("restart %s: %w", m.Name, err))
				return
			}
			kd.Restarted = r.since()
			r.meta.Kills = append(r.meta.Kills, kd)
			fmt.Printf("hsstress: %6.1fs kill -9 %s (pid %d), back at %.1fs\n", kd.At, m.Name, pid, kd.Restarted)
		}
	}()
	wg.Wait()
	r.meta.LastRestart = r.since()
	for _, s := range submits {
		r.meta.Submits[s.Kind+":"+s.Outcome]++
	}
	sortSubmits(submits)
	if err := writeJSONL(filepath.Join(r.dir, "submits.jsonl"), submits); err != nil {
		stopSampler()
		<-samplerDone
		return err
	}
	if killErr != nil {
		stopSampler()
		<-samplerDone
		return killErr
	}
	fmt.Printf("hsstress: %d submissions done, last restart at %.1fs; waiting for quiescence\n", len(submits), r.meta.LastRestart)
	qerr := r.waitQuiescent(ctx)
	stopSampler()
	<-samplerDone
	if err := writeJSON(filepath.Join(r.dir, "sampler.json"), smp.report()); err != nil {
		return err
	}
	return errors.Join(qerr, r.collect(ctx))
}

func sortSubmits(s []Submit) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].Seq < s[j-1].Seq; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func writeJSONL[T any](path string, xs []T) error {
	var b bytes.Buffer
	for _, x := range xs {
		line, err := json.Marshal(x)
		if err != nil {
			return err
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

const quiesceSQL = `SELECT
  count(*) FILTER (WHERE status = 'processing'),
  count(*) FILTER (WHERE status = 'pending' AND task_payload IS NOT NULL AND (next_retry_at IS NULL OR next_retry_at <= now()))
FROM public.async_operations`

// waitQuiescent waits for G4.8 p.3: no processing row and no claimable pending row, three polls in a row.
func (r *run) waitQuiescent(ctx context.Context) error {
	deadline := time.Now().Add(r.o.quiesce)
	ok := 0
	for time.Now().Before(deadline) {
		var proc, claimable int
		if err := r.db.QueryRow(ctx, quiesceSQL).Scan(&proc, &claimable); err != nil {
			return err
		}
		if proc == 0 && claimable == 0 {
			ok++
			if ok == 3 {
				r.meta.Quiesced = true
				r.meta.QuiesceSeconds = r.since() - r.meta.LastRestart
				fmt.Printf("hsstress: quiescent %.1fs after the last restart\n", r.meta.QuiesceSeconds)
				return nil
			}
		} else {
			ok = 0
		}
		time.Sleep(time.Second)
	}
	r.meta.QuiesceSeconds = r.since() - r.meta.LastRestart
	fmt.Printf("hsstress: not quiescent %s after the last restart\n", r.o.quiesce)
	return nil
}

func (r *run) teardown() error {
	var err error
	if r.front != nil {
		err = errors.Join(err, r.front.Stop())
	}
	for _, m := range r.workers {
		if m.Role == "worker" {
			if e := m.stop(); e != nil && !strings.Contains(e.Error(), "killed after") {
				err = errors.Join(err, e)
			}
		}
	}
	for i := len(r.apis) - 1; i >= 0; i-- {
		if e := r.apis[i].stop(); e != nil && !strings.Contains(e.Error(), "killed after") {
			err = errors.Join(err, e)
		}
	}
	if r.hook != nil {
		_ = r.hook.Stop(15, 5*time.Second)
	}
	if r.up != nil {
		r.meta.Upstream = r.up.close()
	}
	if r.db != nil {
		_ = r.db.Close(context.Background())
	}
	if r.pg != nil {
		err = errors.Join(err, r.pg.stop(r.o.keepPG))
	}
	return err
}

// collect exports what verify reads, after quiescence.
func (r *run) collect(ctx context.Context) error {
	suite, err := invariants.LoadSuite(filepath.Join(r.t.root, "harness", "sql"))
	if err != nil {
		return err
	}
	rep, err := invariants.Run(ctx, r.db, suite, invariants.Options{Phase: invariants.PhaseAfterQuiescence, VectorIndexes: true,
		Schemas: []string{"public"}, Samples: 200})
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(r.dir, "invariants.json"), rep); err != nil {
		return err
	}
	r.meta.Parked = map[string]int{}
	rows, err := r.db.Query(ctx, `SELECT operation_type, count(*) FROM public.async_operations
		WHERE status = 'pending' AND task_payload IS NOT NULL AND next_retry_at > now() GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return err
		}
		r.meta.Parked[k] = n
	}
	rows.Close()
	for _, res := range rep.Results {
		if res.Name == "queue_i9_parent_terminal" {
			r.meta.StrandedParent = res.Rows
		}
	}
	exports := []struct{ file, sql string }{
		{"ops.json", `SELECT json_agg(o ORDER BY o.created_at, o.operation_id) FROM (SELECT operation_id, operation_type, status, bank_id,
			serialization_key, retry_count, worker_id, error_message, created_at, task_payload IS NULL AS parent,
			result_metadata ->> 'parent_operation_id' AS parent_operation_id, next_retry_at > now() AS parked,
			coalesce((SELECT json_agg(DISTINCT c ->> 'document_id') FROM jsonb_array_elements(CASE WHEN jsonb_typeof(task_payload -> 'contents') = 'array'
			THEN task_payload -> 'contents' ELSE '[]'::jsonb END) c), '[]'::json) AS docs
			FROM public.async_operations) o`},
		{"documents.json", `SELECT json_agg(d ORDER BY d.bank_id, d.id) FROM (SELECT bank_id, id, original_text FROM public.documents) d`},
		{"units.json", `SELECT json_agg(u ORDER BY u.bank_id, u.document_id, u.fact_type, u.text) FROM (SELECT id, bank_id, document_id, fact_type, text
			FROM public.memory_units WHERE fact_type IN ('world', 'experience')) u`},
		{"exec_log.json", `SELECT json_agg(e ORDER BY e.seq) FROM harness._exec_log e`},
		{"kills.json", `SELECT json_agg(k ORDER BY k.seq) FROM harness._kills k`},
		{"transitions.json", `SELECT json_agg(t ORDER BY t.old_status, t.new_status) FROM (SELECT old_status, coalesce(new_status, 'deleted') AS new_status,
			payload_null, count(*) AS n FROM harness._status_log GROUP BY 1, 2, 3) t`},
	}
	for _, e := range exports {
		var b []byte
		if err := r.db.QueryRow(ctx, e.sql).Scan(&b); err != nil {
			return fmt.Errorf("%s: %w", e.file, err)
		}
		if b == nil {
			b = []byte("[]")
		}
		if err := os.WriteFile(filepath.Join(r.dir, e.file), append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}
