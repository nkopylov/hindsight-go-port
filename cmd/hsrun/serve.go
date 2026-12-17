package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/harness/replay"
)

// serve: the reference under a real-clock profile (prod.env) with hsreplay in-process, for an
// outside client such as the eval suites (plan P0.25, P0.23-P0.26). Postgres starts with
// harness/pg/postgresql.prod.conf and no preload; requests before the session (the server's startup
// probes) go to the corpus' _startup fixture. The command after "--" runs with HSRUN_API_URL and
// HSRUN_DATABASE_URL set and without the upstream key in its env; the server is stopped when it exits.
// With --go-bin a Go server without a worker also runs on the same database (HSRUN_GO_API_URL), for a
// client that seeds through Python and reads through both (plan P6.15, DV6-06). With --server go the Go
// binary is the only server, worker on (plan P6.15 AMB).

// serveGoWorker is the worker id of serve's Go server; its worker is off, the id only keeps it apart.
const serveGoWorker = "hsrun-serve-go"

type serveRun struct {
	Profile   string            `json:"profile"`
	Corpus    string            `json:"corpus"`
	Session   string            `json:"session"`
	Mode      string            `json:"mode"`
	Chat      string            `json:"chat"`
	Overrides map[string]string `json:"overrides,omitempty"`
	Restore   string            `json:"restore,omitempty"`
	GoBin     string            `json:"go_bin,omitempty"`
	Server    string            `json:"server,omitempty"`
	Command   []string          `json:"command"`
	ExitCode  int               `json:"exit_code"`
	Seconds   float64           `json:"seconds"`
	// chat requests the server sent, by proxy session ("" = startup, before the session began)
	ChatRequests map[string]int `json:"chat_requests"`
	Misses       map[string]int `json:"misses_by_session"`
	Proxy        replay.Stats   `json:"proxy"`
	Error        string         `json:"error,omitempty"`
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

func serveCmd(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	profile := fs.String("profile", "prod", "real-clock env profile in harness/profiles")
	corpus := fs.String("corpus", "", "fixture corpus under the root (required)")
	sessionName := fs.String("session", "", "hsreplay scenario of the command's requests (required)")
	mode := fs.String("mode", "replay", "proxy mode: record | replay | replay-or-record")
	chat := fs.String("chat", "allow", "allow | deny (every chat request is a 403 chat_denied miss)")
	out := fs.String("out", "", "output directory, recreated (required)")
	recordings := fs.String("recordings", "", "fixture root (default <repo>/recordings)")
	upstream := fs.String("upstream", "https://openrouter.ai/api/v1", "upstream for record modes")
	keyEnv := fs.String("upstream-key-env", "OPENROUTER_API_KEY", "env var with the upstream API key")
	budget, _ := strconv.ParseFloat(os.Getenv("HSRUN_BUDGET_USD"), 64)
	budgetUSD := fs.Float64("budget-usd", budget, "record modes against a paid upstream: spend cap in USD, required (default $HSRUN_BUDGET_USD)")
	ledger := fs.String("budget-ledger", replay.DefaultLedgerPath(), "spend ledger shared by all paid runs")
	locale := fs.String("pg-locale", "en_US.UTF-8", "initdb locale")
	restore := fs.String("restore", "", "pg_dump -Fc archive restored into the fresh database before the server starts (hsrun pg-dump)")
	goBin := fs.String("go-bin", "", "also run this Go server binary on the same database, its worker off (HSRUN_GO_API_URL)")
	server := fs.String("server", kindPython, "python | go: the server at HSRUN_API_URL (go: --go-bin alone, worker on)")
	sets := setFlag{}
	fs.Var(sets, "set", "server env override KEY=VALUE (repeatable; empty value removes the key)")
	_ = fs.Parse(args)
	command := fs.Args()
	if *corpus == "" || *sessionName == "" || *out == "" || len(command) == 0 {
		return errors.New("usage: hsrun serve --corpus C --session S --out DIR [flags] -- command [args...]")
	}
	if *chat != "allow" && *chat != "deny" {
		return fmt.Errorf("--chat must be allow or deny, got %q", *chat)
	}
	if err := checkKind(*server); err != nil {
		return err
	}
	if *server == kindGo && *goBin == "" {
		return errors.New("--server go needs --go-bin")
	}
	m, err := replay.ParseMode(*mode)
	if err != nil {
		return err
	}
	tl, errs := findTools()
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	prof, err := proc.LoadProfile(filepath.Join(tl.Root, "harness", "profiles"), *profile)
	if err != nil {
		return err
	}
	if prof.Meta("CLOCK") != "real" {
		return fmt.Errorf("profile %s runs on the harness clock: use hsrun run", *profile)
	}
	outDir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(outDir); err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	root := *recordings
	if root == "" {
		root = filepath.Join(tl.Root, "recordings")
	}

	opts := replay.Options{Store: replay.Store{Root: root, Corpus: *corpus}, Mode: m, RunDir: outDir, DenyChat: *chat == "deny"}
	if m != replay.ModeReplay {
		opts.Upstream = &replay.HTTPUpstream{BaseURL: *upstream, APIKey: os.Getenv(*keyEnv),
			Client: &http.Client{Timeout: 20 * time.Minute}, MaxAttempts: 5, Backoff: 2 * time.Second}
		if !replay.IsLoopbackURL(*upstream) {
			if *budgetUSD <= 0 {
				return fmt.Errorf("mode %s against %s needs a spend cap: --budget-usd or HSRUN_BUDGET_USD", m, *upstream)
			}
			run := "hsrun/serve/" + *corpus + "/" + *sessionName
			opts.Upstream = &replay.BudgetUpstream{Inner: opts.Upstream, CapUSD: *budgetUSD,
				Ledger: &replay.Ledger{Path: *ledger}, Run: run}
			fmt.Printf("spend cap $%.2f, ledger %s, run %s\n", *budgetUSD, *ledger, run)
		}
	}
	proxy, err := replay.New(opts)
	if err != nil {
		return err
	}
	if *goBin != "" {
		if *goBin, err = filepath.Abs(*goBin); err != nil {
			return err
		}
	}
	rec := &serveRun{Profile: *profile, Corpus: *corpus, Session: *sessionName, Mode: string(m), Chat: *chat,
		Overrides: sets, Restore: *restore, GoBin: *goBin, Server: *server, Command: command, ExitCode: -1}
	start := clock.MonoNow()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runErr := serveInner(ctx, tl, prof, proxy, rec, outDir, *sessionName, m, *locale, *keyEnv, sets, *restore)
	rec.Seconds = clock.Since(start).Seconds()
	rec.Proxy = proxy.Stats()
	rec.ChatRequests, rec.Misses = map[string]int{}, map[string]int{}
	for _, e := range proxy.Log() {
		if e.Endpoint == "chat" {
			rec.ChatRequests[e.Session]++
		}
	}
	for _, mi := range proxy.Misses() {
		rec.Misses[mi.Session]++
	}
	runErr = errors.Join(runErr, proxy.Close())
	if runErr != nil {
		rec.Error = runErr.Error()
	}
	if err := writeFile(filepath.Join(outDir, "run.json"), rec); err != nil {
		runErr = errors.Join(runErr, err)
	}
	fmt.Printf("serve: exit %d, chat requests %v, misses %v, %.0f s (%s)\n", rec.ExitCode, rec.ChatRequests,
		rec.Misses, rec.Seconds, filepath.Join(outDir, "run.json"))
	return runErr
}

func serveInner(ctx context.Context, tl *tools, prof *proc.Profile, proxy *replay.Proxy, rec *serveRun, outDir,
	sessionName string, m replay.Mode, locale, keyEnv string, sets map[string]string, restore string) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: proxy.Handler()}
	go func() { _ = hs.Serve(ln) }()
	defer func() { _ = hs.Close() }()
	proxyURL := "http://" + ln.Addr().String()

	pgPort, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	pgCfg := pgctl.Config{BinDir: tl.PGBin, DataDir: filepath.Join(outDir, "pgdata"),
		ConfFile: filepath.Join(tl.Root, "harness", "pg", "postgresql.prod.conf"),
		Port:     pgPort, Locale: locale, LogPath: filepath.Join(outDir, "postgres.log")}
	if err := pgctl.Initdb(ctx, pgCfg); err != nil {
		return err
	}
	pg, err := pgctl.Start(ctx, pgCfg)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Stop() }()
	if restore != "" {
		if err := pgRestore(ctx, tl.PGBin, pg.DatabaseURL(), restore, filepath.Join(outDir, "pg_restore.log")); err != nil {
			return err
		}
	}

	port, err := pgctl.FreePort()
	if err != nil {
		return err
	}
	cache, err := tl.flashrankCache()
	if err != nil {
		return err
	}
	env, err := prof.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": pg.DatabaseURL(), "HSRUN_PROXY_URL": proxyURL,
		"HSRUN_FLASHRANK_CACHE": cache,
	})
	if err != nil {
		return err
	}
	env = applyOverrides(env, sets)
	proxy.ServerStart()
	spec := proc.ServerSpec{
		Name: "python", Path: tl.RefPy, Args: []string{"-m", "hindsight_api.main"},
		Env: append(baseEnv(), env...), WorkDir: filepath.Join(outDir, "python-cwd"), Port: port,
		LogPath: filepath.Join(outDir, "python.log"),
	}
	if rec.Server == kindGo {
		spec = proc.ServerSpec{Name: "go", Path: rec.GoBin, Env: append(baseEnv(), env...),
			WorkDir: filepath.Join(outDir, "go-cwd"), Port: port, LogPath: filepath.Join(outDir, "go.log")}
	}
	srv, err := proc.StartServer(ctx, spec)
	if err != nil {
		return err
	}
	defer func() { _ = srv.Stop() }()
	extra := []string{}
	if rec.GoBin != "" && rec.Server != kindGo {
		goPort, err := pgctl.FreePort()
		if err != nil {
			return err
		}
		goSrv, err := proc.StartServer(ctx, proc.ServerSpec{
			Name: "go", Path: rec.GoBin, Env: append(baseEnv(), serveGoEnv(env, goPort)...),
			WorkDir: filepath.Join(outDir, "go-cwd"), Port: goPort, LogPath: filepath.Join(outDir, "go.log"),
		})
		if err != nil {
			return err
		}
		defer func() { _ = goSrv.Stop() }()
		extra = append(extra, "HSRUN_GO_API_URL="+goSrv.BaseURL)
		fmt.Printf("serve: go %s\n", goSrv.BaseURL)
	}
	if err := proxy.StartSession(sessionName, m); err != nil {
		return err
	}
	fmt.Printf("serve: %s (proxy %s, session %s, %s)\n", srv.BaseURL, proxyURL, sessionName, m)

	cmd := exec.CommandContext(ctx, rec.Command[0], rec.Command[1:]...)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(e string) bool {
		return strings.HasPrefix(e, keyEnv+"=") || strings.HasPrefix(e, "HSRUN_API_URL=") ||
			strings.HasPrefix(e, "HSRUN_DATABASE_URL=") || strings.HasPrefix(e, "HSRUN_GO_API_URL=")
	}), append(extra, "HSRUN_API_URL="+srv.BaseURL, "HSRUN_DATABASE_URL="+pg.DatabaseURL())...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmdErr := cmd.Run()
	if cmd.ProcessState != nil {
		rec.ExitCode = cmd.ProcessState.ExitCode()
	}
	if cmdErr != nil {
		cmdErr = fmt.Errorf("%s: %w", strings.Join(rec.Command, " "), cmdErr)
	}
	// let answers the server still owes the proxy land before the server stops
	waited := clock.MonoNow()
	for proxy.Idle().InFlight > 0 && clock.Since(waited) < 30*time.Second {
		time.Sleep(100 * time.Millisecond)
	}
	return cmdErr
}

// serveGoEnv is the Go server's env: the Python side's with its own port and no worker, so every task
// the client queues runs in Python.
func serveGoEnv(env []string, goPort int) []string {
	return applyOverrides(append([]string(nil), env...), map[string]string{
		"HINDSIGHT_API_PORT": strconv.Itoa(goPort), "HINDSIGHT_API_WORKER_ENABLED": "false",
		"HINDSIGHT_API_WORKER_ID": serveGoWorker,
	})
}
