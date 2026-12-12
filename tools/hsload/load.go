package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/ids"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/scenario"
)

type runOpts struct {
	suites          []string
	out             string
	bank            string
	restore         string
	seedCache       string
	seedUnits       int
	locomo          string
	idle, recall    time.Duration
	soak            time.Duration
	soakWindow      time.Duration
	interval        time.Duration
	rps, soakRPS    float64
	retains         int
	soakRetainEvery time.Duration
	cpus            string
	arch            string
	rev             string
	sets            map[string]string
	pySets          map[string]string
	debugHostPort   int
}

type setFlag map[string]string

func (s setFlag) String() string { return fmt.Sprint(map[string]string(s)) }
func (s setFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("want KEY=VALUE, got %q", v)
	}
	s[k] = val
	return nil
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("hsload", flag.ExitOnError)
	o := &runOpts{sets: setFlag{}, pySets: setFlag{}}
	suites := fs.String("suite", "all", "all, or a comma list of idle, recall, retain, soak")
	fs.StringVar(&o.out, "out", "", "output directory, recreated (required)")
	fs.StringVar(&o.bank, "bank", "family10", "seeded data: family10 (one Hermes bank of --seed-units units) or locomo10 (one bank per LoCoMo conversation)")
	fs.StringVar(&o.restore, "restore", "", "pg_dump -Fc archive to load instead of seeding (e.g. the familyclaw copy)")
	fs.StringVar(&o.seedCache, "seed-cache", "", "pg_dump -Fc of the seeded database: loaded when it exists, written after seeding otherwise")
	fs.IntVar(&o.seedUnits, "seed-units", 1200, "family10: seed until the bank holds this many memory units (production family x10)")
	fs.StringVar(&o.locomo, "locomo", "runs/p026/data/locomo-locomo10.jsonl", "AMB LoCoMo10 export (P0.26): sessions and questions")
	fs.DurationVar(&o.idle, "idle", 30*time.Minute, "idle suite length")
	fs.DurationVar(&o.recall, "recall", 30*time.Minute, "recall suite length")
	fs.Float64Var(&o.rps, "rps", 2, "recall suite: Hermes recalls per second")
	fs.IntVar(&o.retains, "retains", 50, "retain suite: Hermes append retains in the burst")
	fs.DurationVar(&o.soak, "soak", 6*time.Hour, "soak suite length")
	fs.DurationVar(&o.soakWindow, "soak-window", 4*time.Hour, "trailing window of the soak slope (recorded for check)")
	fs.Float64Var(&o.soakRPS, "soak-rps", 0.5, "soak suite: recalls per second")
	fs.DurationVar(&o.soakRetainEvery, "soak-retain-every", 3*time.Minute, "soak suite: one Hermes append retain this often")
	fs.DurationVar(&o.interval, "interval", 5*time.Second, "sampling interval")
	fs.StringVar(&o.cpus, "cpus", "2", "docker --cpus of the Go container")
	fs.StringVar(&o.arch, "arch", "", "Go binary and container architecture (amd64 or arm64; default: docker's own)")
	fs.StringVar(&o.rev, "rev", "", "build the Go server from this git revision (git archive) instead of the working tree")
	fs.Var(setFlag(o.sets), "set", "Go server env override KEY=VALUE (repeatable)")
	fs.Var(setFlag(o.pySets), "py-set", "Python server env override KEY=VALUE (repeatable)")
	_ = fs.Parse(args)
	if o.out == "" || fs.NArg() > 0 {
		return errors.New("usage: hsload [--suite all|idle,recall,retain,soak] --out DIR [flags]; hsload check DIR")
	}
	o.suites = allSuites
	if *suites != "all" {
		o.suites = strings.Split(*suites, ",")
		for _, s := range o.suites {
			if !slices.Contains(allSuites, s) {
				return fmt.Errorf("--suite: unknown suite %q", s)
			}
		}
	}
	if o.bank != "family10" && o.bank != "locomo10" {
		return fmt.Errorf("--bank: want family10 or locomo10, got %q", o.bank)
	}
	var err error
	for _, p := range []*string{&o.out, &o.restore, &o.seedCache, &o.locomo} {
		if *p != "" {
			if *p, err = filepath.Abs(*p); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(o.out); err != nil {
		return err
	}
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s := &stack{o: o}
	defer s.close()
	return s.runAll(ctx)
}

// runInfo is <out>/run.json.
type runInfo struct {
	Bank          string            `json:"bank"`
	Restore       string            `json:"restore,omitempty"`
	Suites        []string          `json:"suites"`
	GoArch        string            `json:"go_arch"`
	GoRev         string            `json:"go_rev"`
	Cpus          string            `json:"cpus"`
	GoBinaryBytes int64             `json:"go_binary_bytes"`
	GoEnvDelta    map[string]string `json:"go_env_overrides,omitempty"`
	PyEnvDelta    map[string]string `json:"py_env_overrides,omitempty"`
	BankUnits     map[string]int    `json:"bank_units"`
	SeedSeconds   float64           `json:"seed_seconds,omitempty"`
	Sources       string            `json:"llm_sources"`
	Tokenizer     string            `json:"tokenizer_footprint,omitempty"`
}

func (s *stack) runAll(ctx context.Context) error {
	if err := s.prepare(ctx); err != nil {
		return err
	}
	data, err := loadLocomo(s.o.locomo)
	if err != nil {
		return err
	}
	info := runInfo{Bank: s.o.bank, Suites: s.o.suites, GoArch: s.goArch, GoRev: s.goRev, Cpus: s.o.cpus,
		GoEnvDelta: s.o.sets, PyEnvDelta: s.o.pySets, Sources: "hsfakellm in process: deterministic chat answers (retain extraction, consolidation) and devstub embeddings; no recordings, no paid calls"}
	if st, err := os.Stat(filepath.Join(s.bin, "linux", "hindsight-api")); err == nil {
		info.GoBinaryBytes = st.Size()
	}
	if s.o.restore != "" {
		info.Bank, info.Restore = "restore", filepath.Base(s.o.restore)
	}
	t0 := clock.MonoNow()
	switch {
	case s.o.restore != "":
		err = s.pgRestore(ctx, s.o.restore)
	case s.o.seedCache != "" && fileExists(s.o.seedCache):
		err = s.pgRestore(ctx, s.o.seedCache)
	default:
		err = s.seed(ctx, data)
		info.SeedSeconds = clock.Since(t0).Seconds()
		if err == nil && s.o.seedCache != "" {
			err = s.pgDump(ctx, s.o.seedCache)
		}
	}
	if err != nil {
		return err
	}
	if info.BankUnits, err = s.queryInts(ctx, `SELECT bank_id, count(*)::int FROM public.memory_units GROUP BY 1`); err != nil {
		return err
	}
	fmt.Printf("hsload: banks %v\n", info.BankUnits)
	w, err := s.newWorkload(data, info.BankUnits)
	if err != nil {
		return err
	}
	if out, err := run(ctx, s.root, "go", "test", "-count=1", "-v", "-run", "^TestTokenizerFootprint$", "./internal/tokenizer"); err == nil {
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, "footprint total") {
				info.Tokenizer = strings.TrimSpace(l[strings.Index(l, "footprint total"):])
			}
		}
		_ = os.WriteFile(filepath.Join(s.o.out, "tokenizer.txt"), out, 0o644)
	}
	if err := writeJSON(filepath.Join(s.o.out, "run.json"), info); err != nil {
		return err
	}
	for _, suite := range s.o.suites {
		if err := s.runSuite(ctx, suite, w); err != nil {
			return fmt.Errorf("suite %s: %w", suite, err)
		}
	}
	rep, err := runCheck(s.o.out, checkOpts{suites: s.o.suites, minIdle: s.o.idle, minRecall: s.o.recall, minSoak: s.o.soak,
		soakWindow: s.o.soakWindow}, os.Stdout)
	if err != nil {
		return err
	}
	fmt.Printf("hsload: done (this run's lengths: pass=%v); the plan's thresholds: hsload check %s\n", rep.Pass, s.o.out)
	return nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// --- data ---

type utterance struct {
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

type session struct {
	Unit, ID, Timestamp string
	Turns               []utterance
}

type locomo struct {
	Sessions []session
	Queries  map[string][]string // unit -> questions
	Units    []string
}

func loadLocomo(path string) (*locomo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("--locomo: %w (the AMB export of scripts/harness/amb-run.sh)", err)
	}
	defer func() { _ = f.Close() }()
	d := &locomo{Queries: map[string][]string{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var r struct {
			Kind, ID, Unit, Timestamp, Content, Query string
		}
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if !slices.Contains(d.Units, r.Unit) {
			d.Units = append(d.Units, r.Unit)
		}
		switch r.Kind {
		case "doc":
			ss := session{Unit: r.Unit, ID: r.ID, Timestamp: r.Timestamp}
			if err := json.Unmarshal([]byte(r.Content), &ss.Turns); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", path, r.ID, err)
			}
			d.Sessions = append(d.Sessions, ss)
		case "query":
			d.Queries[r.Unit] = append(d.Queries[r.Unit], r.Query)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(d.Sessions) == 0 {
		return nil, fmt.Errorf("%s: no sessions", path)
	}
	return d, nil
}

// familyQueries are Hermes-shaped questions of a family assistant, including a cron prompt as production sends them (17 F6).
var familyQueries = []string{
	"Когда у Инес занятия по керамике?",
	"Что нужно купить на выходных?",
	"Какие напоминания на эту неделю?",
	"Wann ist der Elternabend in der Grundschule?",
	"Was steht am Wochenende an?",
	"What did we plan for the holidays?",
	"Who is picking up the kids on Friday?",
	"[IMPORTANT: You are running as a scheduled cron job. Do not ask questions.] Summarize the family's plans, appointments and open reminders for today and tomorrow, and list anything that needs to be bought.",
}

type message struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	Timestamp string `json:"timestamp"`
}

// messages turns utterances into the plugin's message list: the first speaker is the user.
func messages(turns []utterance, ts string) string {
	var ms []message
	for _, u := range turns {
		role := "user"
		if u.Speaker != turns[0].Speaker {
			role = "assistant"
		}
		ms = append(ms, message{Role: role, Content: u.Speaker + ": " + u.Text, Timestamp: ts})
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(ms)
	return strings.TrimSpace(b.String())
}

func sessionID(ts string, n int) string {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	}
	return fmt.Sprintf("%s_%08x", t.Format("20060102_150405"), n)
}

// --- requests ---

type client struct {
	base      string
	templates map[string]*scenario.Template
	http      *http.Client
	mu        sync.Mutex
	counts    map[string]int
	failed    int
	lat       []float64
}

func (c *client) do(ctx context.Context, call string, args map[string]string) (int, []byte, error) {
	t := c.templates[call]
	method, path, body, err := t.Request(args)
	if err != nil {
		return 0, nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	for _, h := range scenario.SentHeaders {
		if v, ok := t.Headers[h]; ok {
			req.Header.Set(h, v)
		}
	}
	start := clock.MonoNow()
	resp, err := c.http.Do(req)
	kind := strings.SplitN(call, "-", 2)[0]
	if err != nil {
		c.record(kind, "error", true, 0)
		return 0, nil, err
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	c.record(kind, fmt.Sprint(resp.StatusCode), resp.StatusCode != http.StatusOK, clock.Since(start).Seconds()*1000)
	return resp.StatusCode, b, nil
}

func (c *client) record(kind, status string, failed bool, ms float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[kind+" "+status]++
	if failed {
		c.failed++
	}
	if kind == "recall" && ms > 0 {
		c.lat = append(c.lat, ms)
	}
}

func (c *client) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts, c.failed, c.lat = map[string]int{}, 0, nil
}

// retainTurn sends one Hermes append retain and its status poll.
func (c *client) retainTurn(ctx context.Context, bank, doc string, turns []utterance, ts string) error {
	op := ids.NewUUID().String()
	_, _, err := c.do(ctx, "retain-turn-append", map[string]string{"bank": bank, "content": messages(turns, ts),
		"document_id": doc, "operation_id": op, "session_id": doc, "timestamp": ts})
	if err != nil {
		return err
	}
	_, _, err = c.do(ctx, "operation-status", map[string]string{"bank": bank, "operation_id": op})
	return err
}

// --- workload ---

type target struct{ bank, query string }

type workload struct {
	c       *client
	targets []target
	next    int
	live    []session // sessions the live retains take turns from
	retainB string    // bank of live retains (family10 and restore)
	turn    int
	doc     string
	docN    int
}

func (s *stack) newWorkload(d *locomo, banks map[string]int) (*workload, error) {
	tpl, err := scenario.LoadTemplates(filepath.Join(s.root, "corpus", "sdk-bodies"))
	if err != nil {
		return nil, err
	}
	w := &workload{c: &client{templates: tpl, http: &http.Client{Timeout: 5 * time.Minute}, counts: map[string]int{}}}
	names := slices.Sorted(maps.Keys(banks))
	sort.SliceStable(names, func(i, j int) bool { return banks[names[i]] > banks[names[j]] })
	if len(names) == 0 {
		return nil, errors.New("no bank holds memory units")
	}
	if s.o.bank == "locomo10" && s.o.restore == "" {
		for _, u := range d.Units {
			for _, q := range d.Queries[u] {
				w.targets = append(w.targets, target{"locomo-" + u, q})
			}
		}
		interleave(w.targets)
	} else {
		w.retainB = names[0]
		qs := append([]string(nil), familyQueries...)
		for _, u := range d.Units {
			qs = append(qs, d.Queries[u][:min(20, len(d.Queries[u]))]...)
		}
		for i, q := range qs {
			w.targets = append(w.targets, target{names[i%len(names)], q})
		}
	}
	w.live = slices.Clone(d.Sessions)
	slices.Reverse(w.live)
	return w, nil
}

// interleave spreads the conversations' questions: a fixed stride, prime to the length, over the list.
func interleave(ts []target) {
	const stride = 97
	if len(ts)%stride == 0 {
		return
	}
	out := make([]target, len(ts))
	for i := range ts {
		out[i] = ts[(i*stride)%len(ts)]
	}
	copy(ts, out)
}

func (w *workload) nextTarget() target {
	t := w.targets[w.next%len(w.targets)]
	w.next++
	return t
}

// nextTurn is the next Hermes turn: two utterances of a live session, ten turns per session document.
func (w *workload) nextTurn() (bank, doc string, turns []utterance, ts string) {
	ss := w.live[(w.turn/10)%len(w.live)]
	if w.turn%10 == 0 {
		w.docN++
		w.doc = sessionID(ss.Timestamp, 1<<20+w.docN)
	}
	i := (w.turn % 10) * 2 % max(1, len(ss.Turns)-1)
	w.turn++
	bank = w.retainB
	if bank == "" {
		bank = "locomo-" + ss.Unit
	}
	return bank, w.doc, ss.Turns[i:min(i+2, len(ss.Turns))], ss.Timestamp
}

// seed fills the database through the hybrid: family10 appends whole LoCoMo sessions as Hermes
// documents into bank "family" until it holds --seed-units units; locomo10 retains every session into
// its conversation's bank.
func (s *stack) seed(ctx context.Context, d *locomo) error {
	if err := s.startServers(ctx); err != nil {
		return err
	}
	defer s.stopServers()
	tpl, err := scenario.LoadTemplates(filepath.Join(s.root, "corpus", "sdk-bodies"))
	if err != nil {
		return err
	}
	c := &client{base: s.frontURL, templates: tpl, http: &http.Client{Timeout: 5 * time.Minute}, counts: map[string]int{}}
	send := func(bank string, i int, ss session) error {
		_, _, err := c.do(ctx, "retain-turn-append", map[string]string{"bank": bank, "content": messages(ss.Turns, ss.Timestamp),
			"document_id": sessionID(ss.Timestamp, i), "operation_id": ids.NewUUID().String(), "session_id": sessionID(ss.Timestamp, i),
			"timestamp": ss.Timestamp})
		return err
	}
	if s.o.bank == "locomo10" {
		for i, ss := range d.Sessions {
			if err := send("locomo-"+ss.Unit, i, ss); err != nil {
				return err
			}
		}
		if err := s.drain(ctx, 6*time.Hour, "seed"); err != nil {
			return err
		}
	} else {
		const wave = 10
		for i := 0; ; i += wave {
			if i >= len(d.Sessions) {
				return fmt.Errorf("seed: LoCoMo sessions exhausted below %d units", s.o.seedUnits)
			}
			for j := i; j < min(i+wave, len(d.Sessions)); j++ {
				if err := send("family", j, d.Sessions[j]); err != nil {
					return err
				}
			}
			if err := s.drain(ctx, 2*time.Hour, "seed"); err != nil {
				return err
			}
			var n int
			if err := s.db.QueryRow(ctx, `SELECT count(*) FROM public.memory_units WHERE bank_id = 'family'`).Scan(&n); err != nil {
				return err
			}
			fmt.Printf("hsload: seed: %d sessions, %d units\n", min(i+wave, len(d.Sessions)), n)
			if n >= s.o.seedUnits {
				break
			}
		}
	}
	ops, err := s.operations(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("hsload: seed operations %v; requests %v\n", ops, c.counts)
	if c.failed > 0 {
		return fmt.Errorf("seed: %d requests failed: %v", c.failed, c.counts)
	}
	return nil
}

// runSuite starts the servers, samples the Go process while the suite's load runs, and writes
// <suite>.csv, <suite>.json and <suite>-heap-top.txt.
func (s *stack) runSuite(ctx context.Context, suite string, w *workload) error {
	if err := s.startServers(ctx); err != nil {
		return err
	}
	defer s.stopServers()
	var since time.Time
	if err := s.db.QueryRow(ctx, `SELECT now()`).Scan(&since); err != nil {
		return err
	}
	w.c.base = s.frontURL
	w.c.reset()
	f, err := os.Create(filepath.Join(s.o.out, suite+".csv"))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	cw := csv.NewWriter(f)
	_ = cw.Write(csvHeader)
	var phase atomic.Value
	phase.Store(suite)
	start := clock.MonoNow()
	sctx, stopSampler := context.WithCancel(ctx)
	sampled := make(chan struct{})
	write := func() {
		sm := s.probe(ctx)
		sm.T = clock.Since(start).Seconds()
		sm.Phase = phase.Load().(string)
		_ = cw.Write(sm.record())
		cw.Flush()
	}
	go func() {
		defer close(sampled)
		t := time.NewTicker(s.o.interval)
		defer t.Stop()
		write()
		for {
			select {
			case <-sctx.Done():
				return
			case <-t.C:
				write()
			}
		}
	}()
	fmt.Printf("hsload: %s: started (go %s, debug %s)\n", suite, s.goURL, s.dbgURL)
	meta := suiteMeta{Suite: suite}
	var loadErr error
	switch suite {
	case "idle":
		loadErr = sleepCtx(ctx, s.o.idle)
	case "recall":
		loadErr = w.mixed(ctx, s.o.rps, 0, s.o.recall)
	case "retain":
		phase.Store("submit")
		for range s.o.retains {
			b, doc, turns, ts := w.nextTurn()
			if loadErr = w.c.retainTurn(ctx, b, doc, turns, ts); loadErr != nil {
				break
			}
		}
		if loadErr == nil {
			phase.Store("drain")
			loadErr = s.drain(ctx, 2*time.Hour, suite)
		}
		phase.Store("after")
		if loadErr == nil {
			loadErr = sleepCtx(ctx, 30*time.Second)
		}
	case "soak":
		meta.SoakWindowS = s.o.soakWindow.Seconds()
		loadErr = w.mixed(ctx, s.o.soakRPS, s.o.soakRetainEvery, s.o.soak)
	}
	stopSampler()
	<-sampled
	write()
	if err := s.heapProfile(ctx, suite); err != nil {
		fmt.Printf("hsload: %s: heap profile: %v\n", suite, err)
	}
	if loadErr != nil {
		return loadErr
	}
	meta.Seconds = clock.Since(start).Seconds()
	w.c.mu.Lock()
	meta.Requests, meta.Failed = w.c.counts, w.c.failed
	meta.LatencyP50ms, meta.LatencyP99ms = quantile(w.c.lat, 0.5), quantile(w.c.lat, 0.99)
	w.c.mu.Unlock()
	if meta.Operations, err = s.queryInts(ctx, `SELECT operation_type || ' ' || status || ' ' ||
		CASE WHEN worker_id IS NULL THEN 'none' WHEN worker_id = $1 THEN 'go' ELSE 'python' END, count(*)::int
		FROM public.async_operations WHERE created_at >= $2 GROUP BY 1`, s.workerID, since); err != nil {
		return err
	}
	meta.ConsolidInGo = meta.Operations["consolidation completed go"] > 0
	if meta.Units, err = s.units(ctx); err != nil {
		return err
	}
	fmt.Printf("hsload: %s: %.0f s, requests %v, operations %v\n", suite, meta.Seconds, meta.Requests, meta.Operations)
	return writeJSON(filepath.Join(s.o.out, suite+".json"), meta)
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[min(len(s)-1, int(q*float64(len(s))))]
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

const maxInFlight = 32

// mixed sends Hermes recalls open-loop at rps for d, plus one append retain every retainEvery (0: none);
// a recall over maxInFlight counts as failed.
func (w *workload) mixed(ctx context.Context, rps float64, retainEvery, d time.Duration) error {
	end := clock.MonoNow().Add(d)
	tick := time.NewTicker(time.Duration(float64(time.Second) / rps))
	defer tick.Stop()
	var retainC <-chan time.Time
	if retainEvery > 0 {
		rt := time.NewTicker(retainEvery)
		defer rt.Stop()
		retainC = rt.C
	}
	var wg sync.WaitGroup
	var inFlight atomic.Int32
	defer wg.Wait()
	for clock.MonoNow().Before(end) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retainC:
			b, doc, turns, ts := w.nextTurn()
			_ = w.c.retainTurn(ctx, b, doc, turns, ts)
		case <-tick.C:
			t := w.nextTarget()
			if inFlight.Load() >= maxInFlight {
				w.c.record("recall", "skipped", true, 0)
				continue
			}
			inFlight.Add(1)
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer inFlight.Add(-1)
				_, _, _ = w.c.do(ctx, "recall", map[string]string{"bank": t.bank, "query": t.query})
			}()
		}
	}
	return nil
}
