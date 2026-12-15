package schema

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema/ddl"
)

// NoTransactionMarker on a line of its own runs a migration outside a transaction, one statement
// at a time (CREATE INDEX CONCURRENTLY); such a file must be safe to run again.
const NoTransactionMarker = "-- hs:no-transaction"

//go:embed migrations
var migrationFiles embed.FS

var migrationNameRe = regexp.MustCompile(`^(\d{4})_([0-9A-Za-z_]+)\.sql$`)

// Migration is one hand-written revision: a text/template of ddl.Params.
type Migration struct {
	File          string
	Seq           int
	Revision      string
	Text          string
	NoTransaction bool
}

// Overlay is the chain of migrations above Base, applied in Seq order.
type Overlay struct {
	Base       string
	Migrations []Migration
}

// LoadOverlay reads <NNNN>_<revision>.sql files of dir in fsys; numbers run 0001..n without gaps.
func LoadOverlay(fsys fs.FS, dir, base string) (*Overlay, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	o := &Overlay{Base: base}
	seen := map[string]string{base: "base"}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		m := migrationNameRe.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration %s: want <NNNN>_<revision>.sql", e.Name())
		}
		if prev, ok := seen[m[2]]; ok {
			return nil, fmt.Errorf("migration %s: revision %s already in %s", e.Name(), m[2], prev)
		}
		seen[m[2]] = e.Name()
		b, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		seq, _ := strconv.Atoi(m[1])
		text := string(b)
		o.Migrations = append(o.Migrations, Migration{File: e.Name(), Seq: seq, Revision: m[2], Text: text,
			NoTransaction: slices.Contains(strings.Split(text, "\n"), NoTransactionMarker)})
	}
	slices.SortFunc(o.Migrations, func(a, b Migration) int { return a.Seq - b.Seq })
	for i, m := range o.Migrations {
		if m.Seq != i+1 {
			return nil, fmt.Errorf("migration %s: number %04d, want %04d", m.File, m.Seq, i+1)
		}
	}
	return o, nil
}

// Head is the revision a schema has after the whole chain.
func (o *Overlay) Head() string {
	if len(o.Migrations) == 0 {
		return o.Base
	}
	return o.Migrations[len(o.Migrations)-1].Revision
}

// Pending is the migrations after version; ok is false for a version outside the chain.
func (o *Overlay) Pending(version string) (ms []Migration, ok bool) {
	if version == o.Base {
		return o.Migrations, true
	}
	for i, m := range o.Migrations {
		if m.Revision == version {
			return o.Migrations[i+1:], true
		}
	}
	return nil, false
}

var (
	defaultOverlayOnce sync.Once
	defaultOverlay     *Overlay
	defaultOverlayErr  error
)

// DefaultOverlay is the embedded chain above the 1.3.0 head.
func DefaultOverlay() (*Overlay, error) {
	defaultOverlayOnce.Do(func() { defaultOverlay, defaultOverlayErr = LoadOverlay(migrationFiles, "migrations", ddl.Head) })
	return defaultOverlay, defaultOverlayErr
}

// apply runs ms on a schema at from under the caller's migration lock. Consecutive transactional
// files share one transaction, each followed by its alembic_version update; a no-transaction file
// first commits it and then runs in autocommit. onApply sees a file once its work is committed.
func (o *Overlay) apply(ctx context.Context, conn *pgx.Conn, schema, from string, ms []Migration, p ddl.Params, onApply func(schema, file string)) (err error) {
	if len(ms) == 0 {
		return nil
	}
	if _, err := conn.Exec(ctx, "SET search_path TO "+fq.Quote(schema)+", public"); err != nil {
		return err
	}
	var tx pgx.Tx
	var uncommitted []string
	commit := func() error {
		if tx != nil {
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			tx = nil
		}
		for _, f := range uncommitted {
			if onApply != nil {
				onApply(schema, f)
			}
		}
		uncommitted = nil
		return nil
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
		if _, rerr := conn.Exec(context.WithoutCancel(ctx), "RESET search_path"); err == nil {
			err = rerr
		}
	}()
	prev := from
	for _, m := range ms {
		sql, err := ddl.Render(m.Text, p)
		if err != nil {
			return fmt.Errorf("migration %s: %w", m.File, err)
		}
		slog.Info(fmt.Sprintf("Running upgrade %s -> %s (schema %s, %s)", prev, m.Revision, schema, m.File))
		bump := fmt.Sprintf("UPDATE alembic_version SET version_num='%s' WHERE alembic_version.version_num = '%s'", m.Revision, prev)
		stmts := []string{sql, bump}
		var exec interface {
			Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
		} = conn
		if m.NoTransaction {
			if err := commit(); err != nil {
				return err
			}
			stmts = append(SplitStatements(sql), bump)
		} else {
			if tx == nil {
				if tx, err = conn.Begin(ctx); err != nil {
					return err
				}
			}
			exec = tx
		}
		for _, stmt := range stmts {
			if _, err := exec.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("migration %s: %w", m.File, err)
			}
		}
		uncommitted = append(uncommitted, m.File)
		prev = m.Revision
	}
	return commit()
}

// SplitStatements splits SQL on top-level semicolons, keeping quoted text, dollar-quoted bodies
// and comments intact; empty and comment-only statements are dropped.
func SplitStatements(sql string) []string {
	var out []string
	start, code := 0, false
	flush := func(end int) {
		if code {
			out = append(out, strings.TrimSpace(sql[start:end]))
		}
		start, code = end+1, false
	}
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			if j := strings.IndexByte(sql[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(sql)
			}
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			if j := strings.Index(sql[i+2:], "*/"); j >= 0 {
				i += j + 3
			} else {
				i = len(sql)
			}
		case c == '\'' || c == '"':
			code = true
			for i++; i < len(sql); i++ {
				if sql[i] == c {
					if i+1 < len(sql) && sql[i+1] == c {
						i++
						continue
					}
					break
				}
			}
		case c == '$':
			code = true
			if tag := dollarTag(sql[i:]); tag != "" {
				if j := strings.Index(sql[i+len(tag):], tag); j >= 0 {
					i += len(tag) + j + len(tag) - 1
				} else {
					i = len(sql)
				}
			}
		case c == ';':
			flush(i)
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			code = true
		}
	}
	if start < len(sql) {
		flush(len(sql))
	}
	return out
}

var dollarTagRe = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z_0-9]*)?\$`)

func dollarTag(s string) string { return dollarTagRe.FindString(s) }
