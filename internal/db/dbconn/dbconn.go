// Package dbconn opens database connections, with the password a command prints when one is configured
// (HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND): for passwords that change while the server runs.
package dbconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/singleflight"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
)

const keepFor = time.Minute

var (
	commandTimeout = 30 * time.Second
	// A refused password is not asked for again sooner, so that a wrong command does not run on every request.
	renewAfter = 5 * time.Second
)

var urlRe = regexp.MustCompile(`^postgres(ql)?(\+asyncpg)?://`)

var current atomic.Pointer[source]

type source struct {
	argv   []string
	flight singleflight.Group
	mu     sync.Mutex
	kept   map[string]output
	// renewed is when a refused password last made kept empty.
	renewed time.Time
}

type output struct {
	text string
	at   time.Time
}

// UseCommand makes every connection of the process take its password from argv; nil keeps those of the URLs.
func UseCommand(argv []string) {
	if len(argv) == 0 {
		current.Store(nil)
		return
	}
	current.Store(&source{argv: argv, kept: map[string]output{}})
}

// Connect opens one connection to url, in any form the settings accept.
func Connect(ctx context.Context, url string) (*pgx.Conn, error) {
	conn, err := connect(ctx, url)
	if Renew(err) {
		return connect(ctx, url)
	}
	return conn, err
}

func connect(ctx context.Context, url string) (*pgx.Conn, error) {
	cfg, err := parse(url)
	if err != nil {
		return nil, err
	}
	if err := Credentials(ctx, cfg); err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func parse(url string) (*pgx.ConnConfig, error) {
	libpq, err := dburl.ToLibpqURL(url)
	if err != nil {
		return nil, err
	}
	return pgx.ParseConfig(libpq)
}

// Credentials puts what the command prints into cfg: a password, or a URL with the server, user and database too.
func Credentials(ctx context.Context, cfg *pgx.ConnConfig) error {
	s := current.Load()
	if s == nil {
		return nil
	}
	text, err := s.output(ctx, cfg)
	if err != nil {
		return err
	}
	if !urlRe.MatchString(text) {
		cfg.Password = text
		return nil
	}
	u, err := parse(text)
	if err != nil {
		return errors.New(config.EnvDatabasePasswordCommand + " printed a database URL that cannot be read")
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = u.Host, u.Port, u.Database, u.User, u.Password
	cfg.TLSConfig, cfg.Fallbacks = u.TLSConfig, u.Fallbacks
	return nil
}

// Renew reports that err is a refused password another try may fix, since the command is asked again.
func Renew(err error) bool {
	s := current.Load()
	var pg *pgconn.PgError
	if s == nil || !errors.As(err, &pg) || pg.Code != "28P01" && pg.Code != "28000" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renewed.IsZero() || clock.Since(s.renewed) >= renewAfter {
		clear(s.kept)
		s.renewed = clock.MonoNow()
	}
	return true
}

func (s *source) output(ctx context.Context, cfg *pgx.ConnConfig) (string, error) {
	r := strings.NewReplacer("{host}", cfg.Host, "{port}", strconv.Itoa(int(cfg.Port)), "{user}", cfg.User, "{database}", cfg.Database)
	argv := make([]string, len(s.argv))
	for i, a := range s.argv {
		argv[i] = r.Replace(a)
	}
	key := strings.Join(argv, "\x00")
	s.mu.Lock()
	o, ok := s.kept[key]
	s.mu.Unlock()
	if ok && clock.Since(o.at) < keepFor {
		return o.text, nil
	}
	done := s.flight.DoChan(key, func() (any, error) {
		text, err := run(argv)
		if err == nil {
			s.mu.Lock()
			s.kept[key] = output{text, clock.MonoNow()}
			s.mu.Unlock()
		}
		return text, err
	})
	select {
	case r := <-done:
		return r.Val.(string), r.Err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func run(argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	var out, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &stderr, time.Second
	err := cmd.Run()
	text := strings.TrimRight(out.String(), "\r\n")
	switch {
	case ctx.Err() != nil:
		err = fmt.Errorf("no answer within %v", commandTimeout)
	case err != nil:
	case text == "":
		err = errors.New("it printed nothing")
	case strings.ContainsAny(text, "\r\n"):
		err = errors.New("it printed more than one line")
	default:
		return text, nil
	}
	err = fmt.Errorf("%s failed: %w", config.EnvDatabasePasswordCommand, err)
	slog.Error(err.Error(), "stderr", stderr.String()[:min(stderr.Len(), 2000)])
	return "", err
}
