// Package pool opens the server's connection pool: every statement runs unprepared
// (QueryExecModeExec, so per-bank partial indexes are planned with the bound values), and every
// connection carries the session GUCs, re-sent on each acquire unless disabled.
package pool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbconn"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings/dimension"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Setting is one session GUC.
type Setting struct{ Name, Value string }

// Options configures Open.
type Options struct {
	URL            string // libpq URL or DSN; SQLAlchemy forms are normalized
	MinSize        int
	MaxSize        int
	CommandTimeout time.Duration // per statement; 0: none
	AcquireTimeout time.Duration // wait for a free connection, and connect timeout; 0: none
	SetupOnAcquire bool          // re-send the settings on every acquire, not only on connect
	Settings       []Setting
	Tracer         pgx.QueryTracer
	Lazy           bool // Open does not wait for a first connection
}

// SessionSettings are the GUCs every server connection carries, in the order they are sent;
// modelID is the embedding model id determined at startup.
func SessionSettings(s *config.StaticConfig, modelID string) []Setting {
	settings := []Setting{{"hnsw.ef_search", "200"}}
	if s.AnnIterativeScan {
		settings = append(settings,
			Setting{"hnsw.iterative_scan", "strict_order"},
			Setting{"hnsw.max_scan_tuples", fmt.Sprint(s.AnnMaxScanTuples)})
	}
	if s.DBStatementTimeout > 0 {
		settings = append(settings, Setting{"statement_timeout", fmt.Sprintf("%ds", s.DBStatementTimeout)})
	}
	settings = append(settings,
		Setting{"pg_trgm.similarity_threshold", pyfmt.FloatRepr(max(s.EntityTrgmSimilarityThreshold, s.EntityMergeMinSimilarity))},
		Setting{"jit", "off"})
	if s.DBMaxParallelWorkersPerGather != nil {
		settings = append(settings, Setting{"max_parallel_workers_per_gather", fmt.Sprint(*s.DBMaxParallelWorkersPerGather)})
	}
	return append(settings, Setting{dimension.Setting, modelID})
}

// OptionsFromConfig builds the server pool's options for the resolved database URL.
func OptionsFromConfig(s *config.StaticConfig, url, modelID string) Options {
	return Options{
		URL:            url,
		MinSize:        s.DBPoolMinSize,
		MaxSize:        s.DBPoolMaxSize,
		CommandTimeout: time.Duration(s.DBCommandTimeout) * time.Second,
		AcquireTimeout: time.Duration(s.DBAcquireTimeout) * time.Second,
		SetupOnAcquire: s.DBSessionSetupOnAcquire,
		Settings:       SessionSettings(s, modelID),
	}
}

// ReadOptionsFromConfig is OptionsFromConfig for the read replica.
func ReadOptionsFromConfig(s *config.StaticConfig, url, modelID string) Options {
	o := OptionsFromConfig(s, url, modelID)
	o.MinSize, o.MaxSize = s.ReadDBPoolMinSize, s.ReadDBPoolMaxSize
	o.Lazy = o.MinSize == 0
	return o
}

// ErrAcquireTimeout is returned when no connection became free within AcquireTimeout.
var ErrAcquireTimeout = errors.New("pool: timed out waiting for a connection")

// Pool is the server's connection pool.
type Pool struct {
	pg             *pgxpool.Pool
	opts           Options
	appName        string
	mu             sync.Mutex
	rejected       map[string]bool
	commandTimeout time.Duration
}

const (
	descriptionCacheCapacity = 128
	statementCacheCapacity   = 64

	retryKey = "hindsight.retry_settings"
)

// Open creates the pool and, unless it is lazy, checks that a connection can be made.
func Open(ctx context.Context, opts Options) (*Pool, error) {
	url, err := dburl.ToLibpqURL(opts.URL)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	cfg.MinConns = int32(opts.MinSize)
	cfg.MaxConns = int32(opts.MaxSize)
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.ConnConfig.StatementCacheCapacity = statementCacheCapacity
	cfg.ConnConfig.DescriptionCacheCapacity = descriptionCacheCapacity
	if opts.AcquireTimeout > 0 {
		cfg.ConnConfig.ConnectTimeout = opts.AcquireTimeout
	}
	if opts.Tracer != nil {
		cfg.ConnConfig.Tracer = opts.Tracer
	}
	p := &Pool{opts: opts, appName: dburl.ApplicationName(url), rejected: map[string]bool{}, commandTimeout: opts.CommandTimeout}
	cfg.BeforeConnect = dbconn.Credentials
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		if err := p.setup(ctx, c, true); err != nil {
			return err
		}
		return p.markDirect(ctx, c)
	}
	if opts.SetupOnAcquire || p.appName != "" {
		cfg.PrepareConn = func(ctx context.Context, c *pgx.Conn) (bool, error) {
			if c.PgConn().CustomData()[tx.DirectKey] != nil {
				return true, nil
			}
			if err := p.setup(ctx, c, opts.SetupOnAcquire); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	if p.pg, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		return nil, err
	}
	if !opts.Lazy {
		if err := p.pg.Ping(ctx); err != nil {
			p.pg.Close()
			return nil, err
		}
	}
	slog.Info(fmt.Sprintf("PostgreSQL pool created (min=%d, max=%d, cmd_timeout=%gs, acquire_timeout=%gs, session_setup_on_acquire=%s)",
		opts.MinSize, opts.MaxSize, opts.CommandTimeout.Seconds(), opts.AcquireTimeout.Seconds(), pyBool(opts.SetupOnAcquire)))
	return p, nil
}

// Raw is the driver's own pool, for plugins.
func (p *Pool) Raw() *pgxpool.Pool { return p.pg }

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

func (p *Pool) setup(ctx context.Context, c *pgx.Conn, settings bool) error {
	ctx, cancel := p.bound(ctx)
	defer cancel()
	if p.appName != "" {
		if _, err := c.Exec(ctx, "SELECT set_config('application_name', $1, false)", p.appName); err != nil {
			return err
		}
	}
	if !settings {
		return nil
	}
	return p.applySettings(ctx, c)
}

// markDirect notes that c talks to its own server process: there the settings outlive a release and
// need no second sending. A pooler in between answers with a process id of its own making.
func (p *Pool) markDirect(ctx context.Context, c *pgx.Conn) error {
	ctx, cancel := p.bound(ctx)
	defer cancel()
	var pid uint32
	if err := c.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		return err
	}
	if pid == c.PgConn().PID() && c.PgConn().CustomData()[retryKey] == nil {
		c.PgConn().CustomData()[tx.DirectKey] = true
	}
	return nil
}

func (p *Pool) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if p.commandTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, p.commandTimeout)
}

// applySettings sends the settings in one SELECT set_config(…), …; if the server refuses it,
// they go one by one, and a name the server does not know (42704, 42602) is never sent again.
func (p *Pool) applySettings(ctx context.Context, c *pgx.Conn) error {
	p.mu.Lock()
	var settings []Setting
	for _, s := range p.opts.Settings {
		if !p.rejected[s.Name] {
			settings = append(settings, s)
		}
	}
	p.mu.Unlock()
	if len(settings) == 0 {
		return nil
	}
	proj := make([]string, len(settings))
	args := make([]any, 0, 2*len(settings))
	for i, s := range settings {
		proj[i] = fmt.Sprintf("set_config($%d, $%d, false)", 2*i+1, 2*i+2)
		args = append(args, s.Name, s.Value)
	}
	_, err := c.Exec(ctx, "SELECT "+strings.Join(proj, ", "), args...)
	var pgErr *pgconn.PgError
	if err == nil || !errors.As(err, &pgErr) {
		return err
	}
	slog.Debug("Batched session setup failed — applying settings individually")
	for _, s := range settings {
		_, err := c.Exec(ctx, "SELECT set_config($1, $2, false)", s.Name, s.Value)
		if err == nil {
			continue
		}
		if !errors.As(err, &pgErr) {
			return err
		}
		if pgErr.Code == "42704" || pgErr.Code == "42602" {
			slog.Info(fmt.Sprintf("Server does not know %s — not sending it again on this process", s.Name))
			p.mu.Lock()
			p.rejected[s.Name] = true
			p.mu.Unlock()
			continue
		}
		slog.Debug(fmt.Sprintf("Could not set %s — retrying it on the next acquire", s.Name))
		c.PgConn().CustomData()[retryKey] = true
	}
	return nil
}

// SettingRejected reports whether the server has refused name as an unknown GUC; callers that
// SET LOCAL a GUC inside their own transaction must skip such a name.
func (p *Pool) SettingRejected(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rejected[name]
}

// Conn is an acquired connection; Release returns it to the pool.
type Conn struct {
	*tx.Conn
	pc *pgxpool.Conn
}

// Release returns the connection to the pool.
func (c *Conn) Release() { c.pc.Release() }

// Acquire waits up to AcquireTimeout for a connection.
func (p *Pool) Acquire(ctx context.Context) (*Conn, error) {
	actx := ctx
	if p.opts.AcquireTimeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, p.opts.AcquireTimeout)
		defer cancel()
	}
	m := metrics.Default()
	m.BeginAcquire()
	start := clock.MonoNow()
	pc, err := p.pg.Acquire(actx)
	if dbconn.Renew(err) {
		pc, err = p.pg.Acquire(actx)
	}
	waited := clock.Since(start)
	m.EndAcquire(ctx, waited, err == nil)
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %w", ErrAcquireTimeout, err)
		}
		return nil, err
	}
	kb.Record(ctx, "pg.acquire", waited.Seconds())
	return &Conn{Conn: tx.New(pc.Conn(), p.commandTimeout), pc: pc}, nil
}

// Transaction acquires a connection and runs fn in a transaction on it.
func (p *Pool) Transaction(ctx context.Context, fn func(ctx context.Context, c *tx.Conn) error) error {
	c, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer c.Release()
	return c.Transaction(ctx, func(ctx context.Context) error { return fn(ctx, c.Conn) })
}

// Stat is the pgxpool statistics snapshot.
func (p *Pool) Stat() *pgxpool.Stat { return p.pg.Stat() }

// MinSize is the configured minimum number of connections.
func (p *Pool) MinSize() int { return p.opts.MinSize }

// Close closes all connections.
func (p *Pool) Close() { p.pg.Close() }
