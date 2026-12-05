//go:build integration

package banks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
	"github.com/nkopylov/hindsight-go-port/internal/harness/invariants"
)

type pairEnv struct {
	a, b       *httpdiff.Side
	dbA, dbB   string
	clockFile  string
	t0         time.Time
	dumpCfg    *dump.Config
	suite      *invariants.Suite
	indexed    *bool
	httpClient *http.Client
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	need := []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"}
	for _, k := range need {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	root := dbtest.RepoRoot()
	cfg, err := dump.LoadConfig(filepath.Join(root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	suite, err := invariants.LoadSuite(filepath.Join(root, "harness", "sql"))
	if err != nil {
		t.Fatal(err)
	}
	return &pairEnv{
		a:         &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
		b:         &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
		dbA:       os.Getenv("HSRUN_A_DATABASE_URL"),
		dbB:       os.Getenv("HSRUN_B_DATABASE_URL"),
		clockFile: os.Getenv("HSRUN_CLOCK_FILE"),
		t0:        t0, dumpCfg: cfg, suite: suite,
		httpClient: httpdiff.NewClient(),
	}
}

func (p *pairEnv) advance(t *testing.T, step int) {
	t.Helper()
	if p.clockFile == "" {
		return
	}
	if err := clock.WriteFile(p.clockFile, p.t0.Add(time.Duration(step)*time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func entry(id, method, path, body string) *httpdiff.Entry {
	e := &httpdiff.Entry{ID: id, Method: method, Path: path, Source: "scenario:" + id}
	if body != "" {
		e.JSON = json.RawMessage(body)
	}
	return e
}

func (p *pairEnv) replay(t *testing.T, ctx context.Context, entries ...*httpdiff.Entry) {
	t.Helper()
	rep, err := httpdiff.Run(ctx, &httpdiff.Config{A: p.a, B: p.b, Entries: entries, T0: p.t0, Client: p.httpClient})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Differing > 0 {
		t.Fatalf("httpdiff: %d of %d responses differ\n%s", rep.Differing, rep.Requests, rep.Text())
	}
}

func (p *pairEnv) exec(t *testing.T, ctx context.Context, sql string) {
	t.Helper()
	for _, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
}

type dbState struct {
	dump    *dump.Result
	indexes int
	banks   int
}

func (p *pairEnv) state(t *testing.T, ctx context.Context, url string) dbState {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	d, err := dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: p.t0, Config: p.dumpCfg})
	if err != nil {
		t.Fatal(err)
	}
	var s dbState
	s.dump = d
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND indexname LIKE 'idx\_mu\_emb\_%'`).Scan(&s.indexes); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM public.banks`).Scan(&s.banks); err != nil {
		t.Fatal(err)
	}
	return s
}

func (p *pairEnv) invariants(t *testing.T, ctx context.Context, side, url string, indexed bool) {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rep, err := invariants.Run(ctx, conn, p.suite, invariants.Options{VectorIndexes: indexed, Schemas: []string{"public"}})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		var b bytes.Buffer
		_ = rep.WriteText(&b)
		t.Fatalf("invariants on %s:\n%s", side, b.String())
	}
}

// check compares both databases after a step: equal dumps, equal per-bank index counts that match
// the profile (3 per bank with eager indexes, none otherwise), and the invariants on each side.
func (p *pairEnv) check(t *testing.T, ctx context.Context, step string) {
	t.Helper()
	sa, sb := p.state(t, ctx, p.dbA), p.state(t, ctx, p.dbB)
	rep, err := dump.Diff(sa.dump, sb.dump, p.dumpCfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Empty() {
		t.Fatalf("%s: dumps differ\n%s", step, rep.String())
	}
	if sa.indexes != sb.indexes || sa.banks != sb.banks {
		t.Fatalf("%s: A has %d banks and %d idx_mu_emb_* indexes, B %d and %d", step, sa.banks, sa.indexes, sb.banks, sb.indexes)
	}
	if p.indexed == nil && sa.banks > 0 {
		indexed := sa.indexes > 0
		p.indexed = &indexed
		t.Logf("profile has eager per-bank vector indexes: %v", indexed)
	}
	if p.indexed != nil {
		want := 0
		if *p.indexed {
			want = 3 * sa.banks
		}
		if sa.indexes != want {
			t.Fatalf("%s: %d banks with %d idx_mu_emb_* indexes, want %d", step, sa.banks, sa.indexes, want)
		}
	}
	indexed := p.indexed != nil && *p.indexed
	p.invariants(t, ctx, "A", p.dbA, indexed)
	p.invariants(t, ctx, "B", p.dbB, indexed)
}

type answer struct {
	status int
	body   string
}

func canonicalJSON(b []byte) string {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return string(b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

func (p *pairEnv) send(t *testing.T, ctx context.Context, base, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// parallelPut sends n identical PUTs to one side at once and returns the answers, sorted.
func (p *pairEnv) parallelPut(t *testing.T, ctx context.Context, base, path, body string, n int) []answer {
	t.Helper()
	out := make([]answer, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+path, strings.NewReader(body))
			if err != nil {
				out[i] = answer{-1, err.Error()}
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := p.httpClient.Do(req)
			if err != nil {
				out[i] = answer{-1, err.Error()}
				return
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			out[i] = answer{resp.StatusCode, canonicalJSON(b)}
		})
	}
	close(start)
	wg.Wait()
	slices.SortFunc(out, func(x, y answer) int {
		if x.status != y.status {
			return x.status - y.status
		}
		return strings.Compare(x.body, y.body)
	})
	return out
}

func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	ctx := context.Background()
	list := func(id, query string) *httpdiff.Entry { return entry(id, "GET", "/v1/default/banks"+query, "") }

	t.Run("create", func(t *testing.T) {
		p.advance(t, 1)
		p.replay(t, ctx,
			entry("put-alpha", "PUT", "/v1/default/banks/alpha", `{}`),
			entry("put-alpha-again", "PUT", "/v1/default/banks/alpha", `{}`),
			entry("put-reserved", "PUT", "/v1/default/banks/_reserved", `{}`),
			entry("put-dot", "PUT", "/v1/default/banks/a.b%20c", `{}`),
			entry("put-control", "PUT", "/v1/default/banks/x%01y", `{}`),
			entry("put-too-long", "PUT", "/v1/default/banks/"+strings.Repeat("z", 193), `{}`),
		)
		p.advance(t, 2)
		p.replay(t, ctx,
			entry("put-beta-named", "PUT", "/v1/default/banks/beta", `{"name":"Beta Bank"}`),
			entry("put-max-length", "PUT", "/v1/default/banks/"+strings.Repeat("m", 192), `{}`),
			list("list-after-create", ""),
		)
		p.check(t, ctx, "create")
	})

	t.Run("create-parallel-x50", func(t *testing.T) {
		p.advance(t, 3)
		a := p.parallelPut(t, ctx, p.a.BaseURL, "/v1/default/banks/gamma", `{}`, 50)
		b := p.parallelPut(t, ctx, p.b.BaseURL, "/v1/default/banks/gamma", `{}`, 50)
		if !slices.Equal(a, b) {
			t.Fatalf("parallel creates differ:\nA %v\nB %v", a, b)
		}
		for _, x := range a {
			if x.status != http.StatusOK {
				t.Fatalf("parallel create answered %d: %s", x.status, x.body)
			}
		}
		p.replay(t, ctx, list("list-after-parallel", ""))
		p.check(t, ctx, "create-parallel-x50")
	})

	t.Run("put-with-mission", func(t *testing.T) {
		p.advance(t, 4)
		p.replay(t, ctx,
			entry("put-alpha-mission", "PUT", "/v1/default/banks/alpha", `{"mission":"Be helpful","disposition_skepticism":5}`),
			entry("put-alpha-reflect-wins", "PUT", "/v1/default/banks/alpha", `{"reflect_mission":"Reflect","mission":"ignored","background":"ignored"}`),
			entry("put-alpha-empty-falls-through", "PUT", "/v1/default/banks/alpha", `{"reflect_mission":"","mission":"","background":""}`),
			entry("put-alpha-legacy-disposition", "PUT", "/v1/default/banks/alpha", `{"disposition":{"skepticism":1,"literalism":2,"empathy":4},"disposition_empathy":5}`),
			entry("put-alpha-bad-trait", "PUT", "/v1/default/banks/alpha", `{"disposition_skepticism":9}`),
			entry("put-delta-mission-creates", "PUT", "/v1/default/banks/delta", `{"background":"Background text","name":"Delta"}`),
			entry("patch-beta-mission", "PATCH", "/v1/default/banks/beta", `{"reflect_mission":"Beta mission","retain_chunk_size":1000}`),
			entry("patch-beta-name", "PATCH", "/v1/default/banks/beta", `{"name":"Beta Renamed"}`),
			entry("patch-missing", "PATCH", "/v1/default/banks/nope", `{"name":"x"}`),
			entry("patch-missing-config", "PATCH", "/v1/default/banks/nope", `{"reflect_mission":"x"}`),
			list("list-after-mission", ""),
		)
		p.check(t, ctx, "put-with-mission")
	})

	t.Run("list-with-q", func(t *testing.T) {
		p.advance(t, 5)
		p.exec(t, ctx, `INSERT INTO public.bank_aliases (alias, bank_id, is_primary) VALUES ('gamma-primary', 'gamma', TRUE), ('zeta-alias', 'delta', FALSE)`)
		p.exec(t, ctx, `INSERT INTO public.documents (id, bank_id, original_text) VALUES ('doc-1', 'beta', 'hello')`)
		p.replay(t, ctx,
			list("list-q-bet", "?q=bet"),
			list("list-q-upper", "?q=ALP"),
			list("list-q-name", "?q=renamed"),
			list("list-q-alias", "?q=zeta"),
			list("list-q-alias-and-id", "?q=gamma"),
			list("list-q-none", "?q=nothing-matches"),
			list("list-q-like-chars", "?q=%25"),
			list("list-page", "?limit=2&offset=1"),
			list("list-limit-0", "?limit=0"),
			list("list-limit-0-q", "?limit=0&q=a"),
			list("list-offset-past", "?offset=50"),
			list("list-limit-trimmed", "?limit=5000"),
			list("list-limit-negative", "?limit=-1"),
		)
		p.check(t, ctx, "list-with-q")
	})

	t.Run("clear-whole-bank", func(t *testing.T) {
		p.advance(t, 6)
		p.exec(t, ctx, `INSERT INTO public.memory_units (id, bank_id, text, fact_type) VALUES
			('00000000-0000-4000-8000-000000000001', 'alpha', 'fact one', 'world'),
			('00000000-0000-4000-8000-000000000002', 'alpha', 'fact two', 'experience');
			INSERT INTO public.entities (id, canonical_name, bank_id) VALUES ('00000000-0000-4000-8000-0000000000e1', 'Alice', 'alpha');
			INSERT INTO public.documents (id, bank_id, original_text) VALUES ('doc-a', 'alpha', 'text')`)
		p.advance(t, 7)
		p.replay(t, ctx,
			list("list-before-clear", ""),
			entry("clear-alpha", "DELETE", "/v1/default/banks/alpha/memories", ""),
			entry("clear-alpha-again", "DELETE", "/v1/default/banks/alpha/memories", ""),
			entry("clear-missing", "DELETE", "/v1/default/banks/nope/memories", ""),
			list("list-after-clear", ""),
		)
		p.check(t, ctx, "clear-whole-bank")
	})

	t.Run("delete", func(t *testing.T) {
		p.advance(t, 8)
		p.exec(t, ctx, `INSERT INTO public.memory_units (id, bank_id, text, fact_type) VALUES
			('00000000-0000-4000-8000-000000000003', 'gamma', 'gamma fact', 'world');
			INSERT INTO public.entities (id, canonical_name, bank_id) VALUES ('00000000-0000-4000-8000-0000000000e2', 'Bob', 'gamma')`)
		p.replay(t, ctx,
			entry("delete-gamma", "DELETE", "/v1/default/banks/gamma", ""),
			entry("delete-beta", "DELETE", "/v1/default/banks/beta", ""),
			list("list-after-delete", ""),
			list("list-q-freed-alias", "?q=gamma"),
			entry("put-gamma-recreate", "PUT", "/v1/default/banks/gamma", `{}`),
		)
		p.check(t, ctx, "delete")
	})

	t.Run("delete-nonexistent", func(t *testing.T) {
		p.advance(t, 9)
		p.replay(t, ctx,
			entry("delete-missing", "DELETE", "/v1/default/banks/never-existed", ""),
			entry("delete-reserved", "DELETE", "/v1/default/banks/_never", ""),
			list("list-final", ""),
		)
		p.check(t, ctx, "delete-nonexistent")
	})

	// Side A refuses knowledge banks in a route hook before the handler runs (not ported yet), so
	// the engine's own refusal is checked on side B alone.
	t.Run("knowledge-bank-go", func(t *testing.T) {
		p.advance(t, 10)
		p.exec(t, ctx, `INSERT INTO public.banks (bank_id, name, kind) VALUES ('kb', 'kb', 'knowledge')`)
		for _, c := range []struct{ method, path, body, want string }{
			{"PUT", "/v1/default/banks/kb", `{}`, `{"detail":"'kb' is a knowledge bank; write to it through /v1/default/knowledge-banks"}`},
			{"DELETE", "/v1/default/banks/kb", "", `{"detail":"'kb' is a knowledge bank; delete it through /v1/default/knowledge-banks"}`},
			{"DELETE", "/v1/default/banks/kb/memories", "", `{"detail":"'kb' is a knowledge bank; delete it through /v1/default/knowledge-banks"}`},
		} {
			status, body := p.send(t, ctx, p.b.BaseURL, c.method, c.path, c.body)
			if status != http.StatusBadRequest || body != c.want {
				t.Errorf("%s %s: %d %s, want 400 %s", c.method, c.path, status, body, c.want)
			}
		}
		p.replay(t, ctx, list("kb-list-excludes", ""), list("kb-list-limit-0", "?limit=0"))
		p.exec(t, ctx, `DELETE FROM public.banks WHERE bank_id = 'kb'`)
		p.check(t, ctx, "knowledge-bank-go")
	})

	t.Run("delete-all", func(t *testing.T) {
		p.advance(t, 11)
		p.replay(t, ctx,
			entry("delete-alpha", "DELETE", "/v1/default/banks/alpha", ""),
			entry("delete-gamma-2", "DELETE", "/v1/default/banks/gamma", ""),
			entry("delete-delta", "DELETE", "/v1/default/banks/delta", ""),
			entry("delete-max", "DELETE", "/v1/default/banks/"+strings.Repeat("m", 192), ""),
			entry("delete-dot", "DELETE", "/v1/default/banks/a.b%20c", ""),
			list("list-empty", ""),
		)
		p.check(t, ctx, "delete-all")
		sa := p.state(t, ctx, p.dbA)
		if sa.banks != 0 || sa.indexes != 0 {
			t.Fatalf("after deleting every bank: %d banks, %d idx_mu_emb_* indexes", sa.banks, sa.indexes)
		}
	})
}
