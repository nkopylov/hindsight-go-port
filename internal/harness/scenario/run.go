package scenario

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// Proxy steps outside the scenario's own: the wait after the first start, and the final wait.
const (
	StepBoot  = "00-boot"
	StepFinal = "final"
)

// Server is the server under test as the runner sees it.
type Server interface {
	// Start launches the server with env overrides for this start only and returns its base URL.
	Start(ctx context.Context, env map[string]string) (string, error)
	Stop() error
	// ClockChanged returns once every process on the harness clock sees the new clock-file value.
	ClockChanged(ctx context.Context) error
}

// Runner executes one scenario into Dir.
type Runner struct {
	Scenario   *Scenario
	Dir        string
	DB         *pgx.Conn
	Schema     string
	ClockFile  string
	Server     Server
	Proxy      *replay.Proxy // nil: steps are not announced to a proxy
	Receiver   *Receiver
	DumpConfig *dump.Config
	Invariants *invariants.Suite
	Dims       int
	Timeout    time.Duration        // per quiescence wait
	Templates  map[string]*Template // corpus/sdk-bodies, for hermes steps
	Log        func(format string, a ...any)
	// RealClock: production mode (prod.env). No clock file; clock steps are skipped, future retries
	// are waited for, and an unexpected status or invariant violation is recorded instead of failing
	// the run.
	RealClock bool
	// SQLMarkers: write StepMarkerSQL on DB at each step boundary (Postgres logs statements, sqllog.go).
	SQLMarkers bool
	// LazyVectorIndexes: the profile's VECTOR_INDEX_MIN_ROWS is at least 1e9 (invariants option).
	LazyVectorIndexes bool
	// VectorIndexes: the profile sets VECTOR_INDEX_MIN_ROWS=0 (invariants option).
	VectorIndexes bool
	// Held operation types (HSRUN_HOLD_OPS, H-37): from the first boot on, their new rows get
	// next_retry_at = HeldRetryAt, so no worker claims them; their pending rows count as settled.
	Held []string
	// InvariantsEachStep: the invariant suite also runs after every step that ends quiescent (G4.6).
	InvariantsEachStep bool

	now        func() (time.Time, error)
	mismatches []string
	invFails   []string

	base       string
	vars       map[string]string
	workerOff  bool
	quiescent  bool
	pending    []*exchange // http steps not yet normalised
	stepByName map[string]*StepResult
	q          *Quiescer
	ck         *clock.File
}

// StepResult is one entry of run.json.
type StepResult struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Endpoint string `json:"endpoint,omitempty"` // http: "METHOD /path" with variables expanded
	Status   int    `json:"status,omitempty"`
	Dump     string `json:"dump,omitempty"` // directory relative to the run dir
	Webhooks int    `json:"webhooks,omitempty"`
	// NoWait: a mutating step that does not wait for quiescence, so a claim of the work it queued can
	// commit before the next step's marker or after it (H-51).
	NoWait bool `json:"no_wait,omitempty"`
}

// Result is what a run produced; hsrun writes it to run.json with the proxy summary.
type Result struct {
	Scenario  string        `json:"scenario"`
	Corpus    string        `json:"corpus"`
	T0        string        `json:"t0"`
	Steps     []*StepResult `json:"steps"`
	FinalDump string        `json:"final_dump"`
	// StatusMismatches and InvariantFailures: RealClock runs only (see Runner.RealClock).
	StatusMismatches  []string `json:"status_mismatches,omitempty"`
	InvariantFailures []string `json:"invariant_failures,omitempty"`
}

// exchange is steps/<name>/exchange.json.
type exchange struct {
	step     *StepResult
	Method   string          `json:"method"`
	Path     string          `json:"path"`
	Request  json.RawMessage `json:"request,omitempty"` // as sent
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body"` // as received (a JSON string if the body is not JSON)
	NormReq  any             `json:"normalized_request,omitempty"`
	NormBody any             `json:"normalized_body"`
}

func (r *Runner) logf(format string, a ...any) {
	if r.Log != nil {
		r.Log(format, a...)
	}
}

// Run executes every step. The server is started first and stopped at the end.
func (r *Runner) Run(ctx context.Context) (res *Result, err error) {
	sc := r.Scenario
	res = &Result{Scenario: sc.Name, Corpus: sc.Corpus, T0: clock.Format(sc.T0)}
	r.vars = map[string]string{}
	if r.Receiver != nil {
		r.vars["webhook_url"] = r.Receiver.URL
	}
	r.stepByName = map[string]*StepResult{}
	for _, st := range sc.Steps {
		if st.Kind != KindHermes {
			continue
		}
		t := r.Templates[st.Hermes.Call]
		if t == nil {
			return res, fmt.Errorf("step %s: no SDK capture template %q (run hsrun capture)", st.Name, st.Hermes.Call)
		}
		st.Hermes.method = t.Method
	}
	defer func() { res.StatusMismatches, res.InvariantFailures = r.mismatches, r.invFails }()
	r.now = func() (time.Time, error) { return clock.Real{}.Now(), nil }
	if !r.RealClock {
		if r.ck, err = clock.NewFile(r.ClockFile); err != nil {
			return res, err
		}
		r.now = r.ck.Read
	}
	r.q = &Quiescer{DB: r.DB, Schema: r.Schema, Now: r.now, Timeout: r.Timeout, RealClock: r.RealClock, Held: r.Held,
		Progress: func(s string) { r.logf("  waiting: %s", s) }}
	if r.Proxy != nil {
		r.q.Proxy = r.Proxy.Idle
		if len(sc.Faults) > 0 {
			if err := r.Proxy.SetFaults(sc.Faults); err != nil {
				return res, err
			}
		}
	} else if len(sc.Faults) > 0 {
		return res, errors.New("the scenario has fault rules but the run has no hsreplay proxy")
	}
	if err := os.MkdirAll(filepath.Join(r.Dir, "steps"), 0o755); err != nil {
		return res, err
	}

	if err := r.announce(ctx, StepBoot); err != nil {
		return res, err
	}
	if r.base, err = r.Server.Start(ctx, nil); err != nil {
		return res, err
	}
	if err := r.announce(ctx, StepBoot); err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, r.Server.Stop()) }()
	if err := r.wait(ctx, WaitOptions{}); err != nil {
		return res, fmt.Errorf("after startup: %w", err)
	}
	if len(r.Held) > 0 {
		if err := InstallHold(ctx, r.DB, r.Schema, r.Held); err != nil {
			return res, fmt.Errorf("hold %v: %w", r.Held, err)
		}
	}

	for _, st := range sc.Steps {
		sr := &StepResult{Name: st.Name, Kind: st.Kind, NoWait: st.Mutating() && !st.WantsQuiescence()}
		res.Steps = append(res.Steps, sr)
		r.stepByName[st.Name] = sr
		if err := os.MkdirAll(filepath.Join(r.Dir, "steps", st.Name), 0o755); err != nil {
			return res, err
		}
		if err := r.announce(ctx, st.Name); err != nil {
			return res, err
		}
		if r.Proxy != nil {
			r.Proxy.Inject(st.Inject)
		}
		r.logf("%s", st.Name)
		if err := r.step(ctx, st, sr); err != nil {
			return res, fmt.Errorf("step %s: %w", st.Name, err)
		}
		if r.quiescent {
			if err := r.flush(ctx, ""); err != nil {
				return res, err
			}
		}
		if r.quiescent && r.InvariantsEachStep && st.Kind != KindInvariants {
			if err := r.invariants(ctx, st); err != nil {
				return res, fmt.Errorf("step %s: %w", st.Name, err)
			}
		}
	}
	if err := r.announce(ctx, StepFinal); err != nil {
		return res, err
	}
	if err := r.wait(ctx, WaitOptions{}); err != nil {
		return res, fmt.Errorf("final: %w", err)
	}
	res.FinalDump = "final-dump"
	return res, r.flush(ctx, filepath.Join(r.Dir, res.FinalDump))
}

func (r *Runner) announce(ctx context.Context, step string) error {
	if r.Proxy != nil {
		r.Proxy.SetStep(step)
	}
	if r.Receiver != nil {
		r.Receiver.SetStep(step)
	}
	if !r.SQLMarkers {
		return nil
	}
	if _, err := r.DB.Exec(ctx, StepMarkerSQL(step)); err != nil {
		return fmt.Errorf("sql step marker: %w", err)
	}
	return nil
}

func (r *Runner) wait(ctx context.Context, o WaitOptions) error {
	o.AllowPending = o.AllowPending || r.workerOff
	if err := r.q.Wait(ctx, o); err != nil {
		return err
	}
	r.quiescent = !o.AllowFutureRetry
	return nil
}

func (r *Runner) step(ctx context.Context, st *Step, sr *StepResult) error {
	if st.Mutating() {
		r.quiescent = false
	}
	if r.RealClock && (st.Kind == KindAdvanceClock || st.Kind == KindAdvanceClockPastRetry) {
		r.logf("  real clock: %s skipped", st.Kind)
		if !st.WantsQuiescence() {
			return nil
		}
		return r.wait(ctx, WaitOptions{})
	}
	switch st.Kind {
	case KindHTTP:
		if err := r.http(ctx, st, sr); err != nil {
			return err
		}
	case KindHermes:
		h := st.Hermes
		args, err := h.HermesArgs()
		if err != nil {
			return err
		}
		t := r.Templates[h.Call]
		method, path, body, err := t.Request(args)
		if err != nil {
			return err
		}
		headers := map[string]string{}
		for _, k := range SentHeaders {
			if v, ok := t.Headers[k]; ok {
				headers[k] = v
			}
		}
		if err := r.send(ctx, st, sr, method, path, body, headers, h.Expect, h.Capture); err != nil {
			return err
		}
	case KindAdvanceClock:
		cur, err := r.ck.Read()
		if err != nil {
			return err
		}
		next := cur
		if st.Advance.By != "" {
			d, _ := ParseDuration(st.Advance.By)
			next = cur.Add(d)
		} else if next, err = clock.Parse(st.Advance.To); err != nil {
			return err
		}
		if !next.After(cur) {
			return fmt.Errorf("clock would not move forward: %s -> %s", clock.Format(cur), clock.Format(next))
		}
		if err := r.setClock(ctx, next); err != nil {
			return err
		}
	case KindAdvanceClockPastRetry:
		if err := r.wait(ctx, WaitOptions{AllowFutureRetry: true}); err != nil {
			return err
		}
		cur, err := r.ck.Read()
		if err != nil {
			return err
		}
		t, ok, err := r.q.MaxPendingRetry(ctx)
		if err != nil {
			return err
		}
		if !ok || !t.After(cur) {
			return errors.New("no pending operation waits for a next_retry_at after the clock file")
		}
		if err := r.setClock(ctx, t.Add(time.Second)); err != nil {
			return err
		}
		if st.PastRetry != nil && st.PastRetry.UntilParked {
			return r.waitParked(ctx, st)
		}
	case KindWaitQuiescent:
		return r.wait(ctx, WaitOptions{})
	case KindRelease:
		if r.Proxy == nil {
			return errors.New("release needs an hsreplay proxy")
		}
		if err := r.Proxy.Release(st.Barrier.Name); err != nil {
			return err
		}
	case KindSQL:
		q, err := Expand(st.SQL, r.vars)
		if err != nil {
			return err
		}
		if _, err := r.q.DB.Exec(ctx, q); err != nil {
			return fmt.Errorf("sql: %w", err)
		}
	case KindWaitSQL:
		q, err := Expand(st.SQL, r.vars)
		if err != nil {
			return err
		}
		return waitSQL(ctx, r.DB, q, 50*time.Millisecond, cmp.Or(r.Timeout, 10*time.Minute))
	case KindWaitHeld:
		if r.Proxy == nil {
			return errors.New("wait_held needs an hsreplay proxy")
		}
		timeout := r.Timeout
		if timeout == 0 {
			timeout = 10 * time.Minute
		}
		wctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return r.Proxy.WaitHeld(wctx, st.Barrier.Name, st.Barrier.Count)
	case KindWaitUntilParked:
		return r.waitParked(ctx, st)
	case KindRestartServer:
		if err := r.Server.Stop(); err != nil {
			return err
		}
		env := make(map[string]string, len(st.Restart.Env))
		for k, v := range st.Restart.Env {
			x, err := Expand(v, r.vars)
			if err != nil {
				return fmt.Errorf("env %s: %w", k, err)
			}
			env[k] = x
		}
		if r.Receiver != nil {
			r.Receiver.AddSecret(env["HINDSIGHT_API_WEBHOOK_SECRET"])
		}
		var err error
		if r.base, err = r.Server.Start(ctx, env); err != nil {
			return err
		}
		if err := r.announce(ctx, st.Name); err != nil { // ends the proxy's startup window
			return err
		}
		r.workerOff = strings.EqualFold(st.Restart.Env["HINDSIGHT_API_WORKER_ENABLED"], "false")
		if w := st.Restart.WaitHeld; w != nil {
			if r.Proxy == nil {
				return errors.New("restart_server wait_held needs an hsreplay proxy")
			}
			timeout := r.Timeout
			if timeout == 0 {
				timeout = 10 * time.Minute
			}
			wctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return r.Proxy.WaitHeld(wctx, w.Name, w.Count)
		}
	case KindAnalyze:
		_, err := r.DB.Exec(ctx, "ANALYZE")
		return err
	case KindDump:
		if !r.quiescent {
			if err := r.wait(ctx, WaitOptions{}); err != nil {
				return err
			}
		}
		sr.Dump = filepath.Join("steps", st.Name, "dump")
		return r.flush(ctx, filepath.Join(r.Dir, sr.Dump))
	case KindInvariants:
		if !r.quiescent {
			if err := r.wait(ctx, WaitOptions{}); err != nil {
				return err
			}
		}
		return r.invariants(ctx, st)
	}
	if st.WantsQuiescence() {
		return r.wait(ctx, WaitOptions{})
	}
	return nil
}

func (r *Runner) setClock(ctx context.Context, t time.Time) error {
	r.logf("  clock -> %s", clock.Format(t))
	if err := clock.WriteFile(r.ClockFile, t); err != nil {
		return err
	}
	return r.Server.ClockChanged(ctx)
}

var httpClient = &http.Client{Timeout: 30 * time.Minute}

func (r *Runner) http(ctx context.Context, st *Step, sr *StepResult) error {
	h := st.HTTP
	path, err := Expand(h.Path, r.vars)
	if err != nil {
		return fmt.Errorf("path: %w", err)
	}
	var body []byte
	if h.Body != nil {
		if body, err = nodeJSON(h.Body, r.vars); err != nil {
			return fmt.Errorf("body: %w", err)
		}
	}
	var headers map[string]string
	if body != nil {
		headers = map[string]string{"Content-Type": "application/json"}
		r.noteSecret(body)
	}
	return r.send(ctx, st, sr, h.Method, path, body, headers, h.Expect, h.Capture)
}

// noteSecret hands a webhook secret in a request body to the receiver, which verifies signatures with it.
func (r *Runner) noteSecret(body []byte) {
	if r.Receiver == nil {
		return
	}
	var v struct {
		Secret any `json:"secret"`
	}
	if json.Unmarshal(body, &v) == nil {
		if s, ok := v.Secret.(string); ok {
			r.Receiver.AddSecret(s)
		}
	}
}

// send makes one request; body nil sends none.
func (r *Runner) send(ctx context.Context, st *Step, sr *StepResult, method, path string, body []byte,
	headers map[string]string, expect int, captures map[string]string) error {
	ex := &exchange{step: sr, Method: method, Path: path}
	sr.Endpoint = method + " " + path
	var rd io.Reader
	if body != nil {
		ex.Request = body
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, rd)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	ex.Status, sr.Status = resp.StatusCode, resp.StatusCode
	if json.Valid(raw) && len(bytes.TrimSpace(raw)) > 0 {
		ex.Body = raw
	} else {
		ex.Body, _ = json.Marshal(string(raw))
	}
	r.pending = append(r.pending, ex)
	if err := writeJSON(filepath.Join(r.Dir, "steps", st.Name, "exchange.json"), ex); err != nil {
		return err
	}
	if expect != 0 && resp.StatusCode != expect || expect == 0 && resp.StatusCode/100 != 2 {
		want := "2xx"
		if expect != 0 {
			want = fmt.Sprint(expect)
		}
		if r.RealClock {
			m := fmt.Sprintf("%s: %s: status %d, want %s", st.Name, sr.Endpoint, resp.StatusCode, want)
			r.mismatches = append(r.mismatches, m)
			r.logf("  status mismatch, recorded: %s", m)
			return nil
		}
		return fmt.Errorf("%s: status %d, want %s: %.500s", sr.Endpoint, resp.StatusCode, want, raw)
	}
	for name, dotted := range captures {
		v, err := capture(raw, dotted)
		if err != nil {
			return fmt.Errorf("capture %s: %w", name, err)
		}
		r.vars[name] = v
	}
	return nil
}

func capture(body []byte, dotted string) (string, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", err
	}
	for _, k := range strings.Split(dotted, ".") {
		if list, ok := v.([]any); ok {
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(list) {
				return "", fmt.Errorf("%s: no index %q in a list of %d", dotted, k, len(list))
			}
			v = list[i]
			continue
		}
		m, ok := v.(map[string]any)
		if !ok {
			return "", fmt.Errorf("%s: %q is not inside an object", dotted, k)
		}
		if v, ok = m[k]; !ok {
			return "", fmt.Errorf("%s: no key %q", dotted, k)
		}
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// waitParked waits as wait_until_parked does and writes the parked rows to the step's parked.json.
func (r *Runner) waitParked(ctx context.Context, st *Step) error {
	parked, err := r.q.wait(ctx, WaitOptions{AllowPending: r.workerOff, Parked: true, AllowHeld: st.Parked != nil && st.Parked.Held})
	if err != nil {
		return err
	}
	r.quiescent = false
	for _, op := range parked {
		at := "-"
		if op.NextRetryAt != nil {
			at = clock.Format(*op.NextRetryAt)
		}
		r.logf("  parked: %s next_retry_at=%s retry_count=%d no_payload=%t", op.Type, at, op.RetryCount, op.NoPayload)
	}
	if parked == nil {
		parked = []Op{}
	}
	return writeJSON(filepath.Join(r.Dir, "steps", st.Name, "parked.json"), parked)
}

// waitSQL polls q, a query of one boolean, on the wall clock (the database clock may be frozen) until it
// returns true.
func waitSQL(ctx context.Context, db *pgx.Conn, q string, poll, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var ok bool
		if err := db.QueryRow(ctx, q).Scan(&ok); err != nil {
			return fmt.Errorf("wait_sql: %w", err)
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wait_sql: still false after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// flush takes a dump of the quiescent database (written to dir if set), normalises the pending http
// exchanges and webhook deliveries with its label map (14 §8.4) and writes them.
func (r *Runner) flush(ctx context.Context, dir string) error {
	deliveries := []Delivery(nil)
	if r.Receiver != nil {
		deliveries = r.Receiver.Take()
	}
	if dir == "" && len(r.pending) == 0 && len(deliveries) == 0 {
		return nil
	}
	res, err := dump.Dump(ctx, r.DB, dump.Options{Schema: r.Schema, T0: r.Scenario.T0, Config: r.DumpConfig})
	if err != nil {
		return fmt.Errorf("dump: %w", err)
	}
	if r.Receiver != nil {
		scrubTables(res, r.Receiver.URL, WebhookURLPlaceholder)
	}
	if r.workerOff { // nothing drains the work queues, so their rows are compared instead
		for name, p := range res.Policies {
			if p == dump.DrainedEmpty {
				res.Policies[name] = dump.Exact
			}
		}
	}
	if dir != "" {
		if err := res.Write(dir); err != nil {
			return err
		}
	}
	norm := func(raw []byte) (any, error) {
		if r.Receiver != nil {
			raw = bytes.ReplaceAll(raw, []byte(r.Receiver.URL), []byte(WebhookURLPlaceholder))
		}
		return dump.NormalizeResponse(raw, res.Labels, r.Scenario.T0, r.DumpConfig)
	}
	for _, ex := range r.pending {
		if ex.Request != nil {
			if ex.NormReq, err = norm(ex.Request); err != nil {
				return err
			}
		}
		if ex.NormBody, err = norm(ex.Body); err != nil {
			return err
		}
		if err := writeJSON(filepath.Join(r.Dir, "steps", ex.step.Name, "exchange.json"), ex); err != nil {
			return err
		}
	}
	r.pending = nil
	for _, d := range deliveries {
		obj := r.Receiver.normalized(d)
		var body any = string(d.Body)
		if v, err := jcs.Decode(d.Body); err == nil {
			body = v
		}
		obj["body"] = body
		raw, err := jcs.Marshal(obj)
		if err != nil {
			return err
		}
		n, err := norm(raw)
		if err != nil {
			return err
		}
		line, err := jcs.Marshal(n)
		if err != nil {
			return err
		}
		step := d.Step
		sr := r.stepByName[step]
		if sr == nil {
			step = "_unattributed"
		} else {
			sr.Webhooks++
		}
		if err := appendLine(filepath.Join(r.Dir, "steps", step, "webhooks.jsonl"), line); err != nil {
			return err
		}
	}
	return nil
}

// WebhookURLPlaceholder replaces the receiver URL (a free port per run) in dumps and bodies.
const WebhookURLPlaceholder = "${webhook_url}"

// scrubTables replaces old with repl in every dumped row and keeps each table's lines sorted.
func scrubTables(res *dump.Result, old, repl string) {
	for name, lines := range res.Tables {
		changed := false
		for i, l := range lines {
			if strings.Contains(l, old) {
				lines[i] = strings.ReplaceAll(l, old, repl)
				changed = true
			}
		}
		if changed {
			slices.Sort(lines)
			res.Tables[name] = lines
		}
	}
}

func (r *Runner) invariants(ctx context.Context, st *Step) error {
	now, err := r.now()
	if err != nil {
		return err
	}
	rep, err := invariants.Run(ctx, r.DB, r.Invariants, invariants.Options{Phase: invariants.PhaseAfterQuiescence,
		Now: now, Dims: r.Dims, Schemas: []string{r.Schema}, LazyVectorIndexes: r.LazyVectorIndexes, VectorIndexes: r.VectorIndexes, HeldOps: r.Held})
	if err != nil {
		return err
	}
	var expect map[string]string
	// Under the real clock an exempted violation may not occur (H-20: an append's timestamps then differ).
	if st.Kind != KindInvariants || r.RealClock {
		expect = seenExpectations(r.Scenario, rep)
	} else if st.Invariants != nil {
		expect = st.Invariants.ExpectViolations
	}
	out := struct {
		invariants.Report
		ExpectedViolations map[string]string `json:"expected_violations,omitempty"`
	}{rep, expect}
	if err := writeJSON(filepath.Join(r.Dir, "steps", st.Name, "invariants.json"), out); err != nil {
		return err
	}
	err = checkInvariants(rep, expect)
	if err != nil && r.RealClock {
		r.invFails = append(r.invFails, st.Name+": "+err.Error())
		r.logf("  invariant failure, recorded: %v", err)
		return nil
	}
	return err
}

// checkInvariants fails on a gate violation not in expect, and on an expected violation that is absent.
func checkInvariants(rep invariants.Report, expect map[string]string) error {
	seen := map[string]bool{}
	ok := true
	for _, res := range rep.Results {
		if _, exp := expect[res.Name]; exp {
			seen[res.Name] = seen[res.Name] || res.Rows > 0
			continue
		}
		ok = ok && res.Status() != "FAIL"
	}
	var stale []string
	for name, id := range expect {
		if !seen[name] {
			stale = append(stale, fmt.Sprintf("%s (%s)", name, id))
		}
	}
	slices.Sort(stale)
	if !ok {
		var b strings.Builder
		_ = rep.WriteText(&b)
		return fmt.Errorf("invariants violated:\n%s", b.String())
	}
	if len(stale) > 0 {
		return fmt.Errorf("expected invariant violations not seen, remove them from the step: %s", strings.Join(stale, ", "))
	}
	return nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func appendLine(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}
