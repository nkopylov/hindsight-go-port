//go:build integration

package pool

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

type statement struct {
	SQL  string   `json:"sql"`
	Args []string `json:"args"`
}

type recorder struct {
	mu    sync.Mutex
	stmts []statement
}

func (r *recorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(d.SQL, "SELECT set_config(") {
		return ctx
	}
	args := make([]string, len(d.Args))
	for i, a := range d.Args {
		args[i] = fmt.Sprint(a)
	}
	r.mu.Lock()
	r.stmts = append(r.stmts, statement{SQL: d.SQL, Args: args})
	r.mu.Unlock()
	return ctx
}

func (r *recorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *recorder) take() []statement {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.stmts
	r.stmts = nil
	return s
}

// embedStub answers /v1/embeddings with one zero vector of dim floats, in the requested format.
func embedStub(t *testing.T, dim int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			EncodingFormat string `json:"encoding_format"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var emb any = make([]float64, dim)
		if req.EncodingFormat == "base64" {
			emb = base64.StdEncoding.EncodeToString(make([]byte, 4*dim))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "model": "m", "usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1},
			"data": []any{map[string]any{"object": "embedding", "index": 0, "embedding": emb}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func profileEnv(t *testing.T, stub, dsn string, overrides map[string]string) []string {
	t.Helper()
	p, err := proc.LoadProfile(filepath.Join(dbtest.RepoRoot(), "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Expand(map[string]string{
		"HSRUN_PORT": "18888", "HSRUN_DATABASE_URL": dsn, "HSRUN_PROXY_URL": stub, "HSRUN_FLASHRANK_CACHE": t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, k+"=") })
		if overrides[k] != "" {
			env = append(env, k+"="+overrides[k])
		}
	}
	return env
}

type pyPool struct {
	MinSize        int               `json:"min_size"`
	MaxSize        int               `json:"max_size"`
	CommandTimeout float64           `json:"command_timeout"`
	Timeout        float64           `json:"timeout"`
	StatementCache int               `json:"statement_cache_size"`
	Init           []statement       `json:"init"`
	Setup          []statement       `json:"setup"`
	Show           map[string]string `json:"show"`
}

func runPython(t *testing.T, env []string, dsn string) pyPool {
	t.Helper()
	py := os.Getenv("REF_PY")
	if py == "" {
		py = filepath.Join(dbtest.RepoRoot(), ".venv-ref", "bin", "python")
	}
	script, err := filepath.Abs(filepath.Join("testdata", "session_settings.py"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(py, "-I", script, dsn)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	cmd.Dir = t.TempDir()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("reference: %v\n%s", err, stderr.String())
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	var r pyPool
	if err := json.Unmarshal(lines[len(lines)-1], &r); err != nil {
		t.Fatalf("reference output %q: %v", out, err)
	}
	return r
}

func withAppName(t *testing.T, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("application_name", name)
	u.RawQuery = q.Encode()
	return u.String()
}

// The pool sends, on a new connection and on each acquire, the same set_config statements as
// the reference's asyncpg init/setup hooks built from the same env (p1-ref and overrides), and
// current_setting() of every GUC on a Go pool connection equals the reference's.
func TestSessionSettingsVsPython(t *testing.T) {
	base := dbtest.URL(t)
	for _, c := range []struct {
		name      string
		dim       int
		appName   string
		overrides map[string]string
	}{
		{name: "p1-ref", dim: 1536},
		{name: "prod-defaults", dim: 1536, appName: "hs-p111", overrides: map[string]string{
			"HINDSIGHT_API_DB_STATEMENT_TIMEOUT": "", "HINDSIGHT_API_DB_MAX_PARALLEL_WORKERS_PER_GATHER": "",
			"HINDSIGHT_API_ENTITY_TRGM_SIMILARITY_THRESHOLD": "0.45", "HINDSIGHT_API_ANN_MAX_SCAN_TUPLES": "1234",
			"HINDSIGHT_API_DB_POOL_MIN_SIZE": "2", "HINDSIGHT_API_DB_ACQUIRE_TIMEOUT": "7"}},
		{name: "no-iterative-scan", dim: 384, appName: "hs-p111b", overrides: map[string]string{
			"HINDSIGHT_API_ANN_ITERATIVE_SCAN": "false", "HINDSIGHT_API_ENTITY_MERGE_MIN_SIMILARITY": "0.35",
			"HINDSIGHT_API_DB_STATEMENT_TIMEOUT": "17", "HINDSIGHT_API_DB_MAX_PARALLEL_WORKERS_PER_GATHER": "2",
			"HINDSIGHT_API_DB_SESSION_SETUP_ON_ACQUIRE": "false", "HINDSIGHT_API_DB_COMMAND_TIMEOUT": "45"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dsn := base
			if c.appName != "" {
				dsn = withAppName(t, base, c.appName)
			}
			env := profileEnv(t, embedStub(t, c.dim), dsn, c.overrides)
			want := runPython(t, env, dsn)

			ctx := context.Background()
			cfg, err := config.Load(env)
			if err != nil {
				t.Fatal(err)
			}
			res, err := dimension.Resolve(ctx, &cfg.Static, env)
			if err != nil {
				t.Fatal(err)
			}
			opts := OptionsFromConfig(&cfg.Static, behindPooler(t, cfg.Static.DatabaseURL), res.ModelID)
			if opts.MinSize != want.MinSize || opts.MaxSize != want.MaxSize ||
				opts.CommandTimeout != time.Duration(want.CommandTimeout*float64(time.Second)) ||
				opts.AcquireTimeout != time.Duration(want.Timeout*float64(time.Second)) || want.StatementCache != 0 {
				t.Errorf("options %+v, reference %+v", opts, want)
			}
			rec := &recorder{}
			opts.Tracer, opts.MinSize, opts.MaxSize = rec, 0, 2
			p, err := Open(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			rec.take()
			reused, err := p.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer reused.Release()
			if got := rec.take(); !equalStatements(got, want.Setup) {
				t.Errorf("acquire sent %+v, reference setup %+v", got, want.Setup)
			}
			fresh, err := p.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Release()
			if got, w := rec.take(), append(slices.Clone(want.Init), want.Setup...); !equalStatements(got, w) {
				t.Errorf("new connection sent %+v, reference init+setup %+v", got, w)
			}
			if len(want.Show) < 5 {
				t.Fatalf("reference shows only %v", want.Show)
			}
			for name, w := range want.Show {
				var got string
				if err := fresh.QueryRow(ctx, "SELECT current_setting($1)", name).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != w {
					t.Errorf("current_setting(%s) = %q, reference %q", name, got, w)
				}
			}
			t.Logf("%d GUCs equal: %v", len(want.Show), want.Show)
		})
	}
}

func equalStatements(a, b []statement) bool {
	return slices.EqualFunc(a, b, func(x, y statement) bool { return x.SQL == y.SQL && slices.Equal(x.Args, y.Args) })
}

func openPool(t *testing.T, opts Options) *Pool {
	t.Helper()
	if opts.URL == "" {
		opts.URL = dbtest.URL(t)
	}
	if opts.MaxSize == 0 {
		opts.MaxSize = 1
	}
	p, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func setting(t *testing.T, c *Conn, name string) string {
	t.Helper()
	var v string
	if err := c.QueryRow(context.Background(), "SELECT current_setting($1, true)", name).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// GUCs the server refuses as unknown (42704) or invalid names (42602) are skipped from then on;
// a refused value (22023) is retried on the next acquire; the rest still apply.
func TestRejectedSetting(t *testing.T) {
	rec := &recorder{}
	p := openPool(t, Options{SetupOnAcquire: true, Tracer: rec, Settings: []Setting{
		{"hnsw.ef_search", "200"}, {"bogus_guc_p111", "1"}, {"bad name!", "1"}, {"lock_timeout", "abc"}, {"jit", "off"},
	}})
	if !p.SettingRejected("bogus_guc_p111") || !p.SettingRejected("bad name!") || p.SettingRejected("lock_timeout") {
		t.Errorf("rejected: bogus %v, bad name %v, lock_timeout %v", p.SettingRejected("bogus_guc_p111"), p.SettingRejected("bad name!"), p.SettingRejected("lock_timeout"))
	}
	rec.take()
	c, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	got := rec.take()
	want := statement{SQL: "SELECT set_config($1, $2, false), set_config($3, $4, false), set_config($5, $6, false)",
		Args: []string{"hnsw.ef_search", "200", "lock_timeout", "abc", "jit", "off"}}
	if len(got) == 0 || !equalStatements(got[:1], []statement{want}) {
		t.Errorf("acquire sent %+v, want first %+v", got, want)
	}
	if v := setting(t, c, "hnsw.ef_search"); v != "200" {
		t.Errorf("hnsw.ef_search = %q", v)
	}
	if v := setting(t, c, "jit"); v != "off" {
		t.Errorf("jit = %q", v)
	}
}

func TestSetupOnAcquire(t *testing.T) {
	ctx := context.Background()
	direct := dbtest.URL(t)
	for _, c := range []struct {
		name, url string
		on        bool
		sent      int
		jit       string
	}{
		{"pooler", behindPooler(t, direct), true, 1, "off"},
		{"pooler, setup off", behindPooler(t, direct), false, 0, "on"},
		{"direct", direct, true, 0, "on"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := &recorder{}
			p := openPool(t, Options{URL: c.url, SetupOnAcquire: c.on, Tracer: rec, Settings: []Setting{{"jit", "off"}}})
			conn, err := p.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v := setting(t, conn, "jit"); v != "off" {
				t.Errorf("first acquire: jit = %q", v)
			}
			if _, err := conn.Exec(ctx, "SET jit = on"); err != nil {
				t.Fatal(err)
			}
			conn.Release()
			rec.take()
			if conn, err = p.Acquire(ctx); err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			if got := rec.take(); len(got) != c.sent {
				t.Errorf("second acquire sent %+v, want %d statements", got, c.sent)
			}
			if v := setting(t, conn, "jit"); v != c.jit {
				t.Errorf("second acquire: jit = %q, want %q", v, c.jit)
			}
		})
	}
}

func TestAcquireTimeout(t *testing.T) {
	p := openPool(t, Options{AcquireTimeout: 200 * time.Millisecond})
	held, err := p.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	_, err = p.Acquire(context.Background())
	if !errors.Is(err, ErrAcquireTimeout) || !IsRetryable(err) {
		t.Fatalf("err %v, want a retryable acquire timeout", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Acquire(ctx); errors.Is(err, ErrAcquireTimeout) || IsRetryable(err) {
		t.Errorf("cancelled caller: %v", err)
	}
}

// A query cancelled mid-flight leaves no session behind holding a transaction: its connection
// is closed and the pool hands out a clean one.
func TestCancelledQueryLeavesNoTransaction(t *testing.T) {
	p := openPool(t, Options{MaxSize: 2})
	bg := context.Background()
	c, err := p.Acquire(bg)
	if err != nil {
		t.Fatal(err)
	}
	pid := c.Raw().PgConn().PID()
	ctx, cancel := context.WithTimeout(bg, 100*time.Millisecond)
	_, err = c.Exec(ctx, "SELECT pg_sleep(1) FROM pg_class LIMIT 1")
	cancel()
	if err == nil {
		t.Fatal("query was not cancelled")
	}
	c.Release()
	c, err = p.Acquire(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if c.Raw().PgConn().TxStatus() != 'I' {
		t.Error("acquired connection is in a transaction")
	}
	for i := 0; ; i++ {
		var n int
		if err := c.QueryRow(bg, "SELECT count(*) FROM pg_stat_activity WHERE pid = $1", pid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if i == 100 {
			t.Fatalf("backend %d of the cancelled query still exists", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Statements run unprepared with server-inferred parameter types, as with asyncpg and
// statement_cache_size=0: a string binds to a uuid comparison, and no named statement exists.
func TestUnpreparedStatements(t *testing.T) {
	p := openPool(t, Options{})
	ctx := context.Background()
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	var eq bool
	for range 3 {
		if err := c.QueryRow(ctx, "SELECT $1 = '00000000-0000-0000-0000-000000000001'::uuid", "00000000-0000-0000-0000-000000000001").Scan(&eq); err != nil || !eq {
			t.Fatalf("uuid compare %v, %v", eq, err)
		}
	}
	var n int
	if err := c.QueryRow(ctx, "SELECT count(*) FROM pg_prepared_statements").Scan(&n); err != nil || n != 0 {
		t.Errorf("prepared statements %d, %v", n, err)
	}
}

func TestPreparedOnlyOnADirectConnection(t *testing.T) {
	ctx := context.Background()
	p := openPool(t, Options{MinSize: 1, MaxSize: 1})
	c, err := p.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	kept := func(sql string) (n int) {
		t.Helper()
		var v string
		if err := c.Prepared(pgx.QueryExecModeExec).QueryRow(ctx, sql, "x").Scan(&v); err != nil || v != "x" {
			t.Fatal(v, err)
		}
		if err := c.QueryRow(ctx, "SELECT count(*) FROM pg_prepared_statements WHERE statement = $1", sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := kept("SELECT $1::text AS direct"); n != 1 {
		t.Errorf("direct: %d statements stay prepared", n)
	}
	delete(c.Raw().PgConn().CustomData(), tx.DirectKey)
	if n := kept("SELECT $1::text AS pooled"); n != 0 {
		t.Errorf("behind a pooler: %d statements stay prepared", n)
	}
}

func TestRetryTx(t *testing.T) {
	p := openPool(t, Options{MaxSize: 2})
	calls := 0
	defer func(s func(context.Context, time.Duration) error) { sleep = s }(sleep)
	sleep = func(context.Context, time.Duration) error { return nil }
	err := p.RetryTx(context.Background(), func(ctx context.Context, c *tx.Conn) error {
		calls++
		if calls < 3 {
			_, err := c.Exec(ctx, "DO $$ BEGIN RAISE EXCEPTION USING ERRCODE = '40P01'; END $$")
			return err
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Errorf("RetryTx: %v after %d calls", err, calls)
	}
}
