//go:build integration

package stats_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// pairEnv is the two servers hsrun pair started: Python on side A, Go on B, each with its own
// database under one clock file.
type pairEnv struct {
	cfg       httpdiff.Config
	dbA, dbB  string
	clockFile string
	t0        time.Time
	root      string
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0", "HSRUN_CLOCK_FILE"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	if os.Getenv("HSRUN_A_KIND") != "python" {
		t.Skip("side A must be the Python reference")
	}
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	root := dbtest.RepoRoot()
	rules, err := httpdiff.LoadRules(filepath.Join(root, "docs", "unstable-orders.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	p := &pairEnv{
		cfg: httpdiff.Config{
			A:      &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
			B:      &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
			T0:     t0,
			Rules:  rules,
			Client: httpdiff.NewClient(),
		},
		dbA: os.Getenv("HSRUN_A_DATABASE_URL"), dbB: os.Getenv("HSRUN_B_DATABASE_URL"),
		clockFile: os.Getenv("HSRUN_CLOCK_FILE"), t0: t0, root: root,
	}
	t.Cleanup(func() { _ = clock.WriteFile(p.clockFile, p.t0) })
	return p
}

func (p *pairEnv) setClock(t *testing.T, at time.Time) {
	t.Helper()
	if err := clock.WriteFile(p.clockFile, at); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
}

func (p *pairEnv) replay(t *testing.T, step string, entries []*httpdiff.Entry) {
	t.Helper()
	cfg := p.cfg
	cfg.Entries = entries
	rep, err := httpdiff.Run(context.Background(), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d requests, %d differing", step, rep.Requests, rep.Differing)
	if rep.Differing > 0 {
		t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
	}
}

func get(id, path string) *httpdiff.Entry {
	return &httpdiff.Entry{ID: id, Method: "GET", Path: path, Source: "scenario:" + id}
}

func (p *pairEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	for _, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql, args...)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

// cacheRows is the bank_stats_cache table of one side as text.
func cacheRows(t *testing.T, url string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `SELECT bank_id, payload::text, computed_at::text FROM "public".bank_stats_cache ORDER BY bank_id`)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for rows.Next() {
		var id, payload, at string
		if err := rows.Scan(&id, &payload, &at); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\n", id, payload, at)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func (p *pairEnv) sameCache(t *testing.T, step string) string {
	t.Helper()
	a, b := cacheRows(t, p.dbA), cacheRows(t, p.dbB)
	if a != b {
		t.Fatalf("%s: bank_stats_cache differs\nA:\n%sB:\n%s", step, a, b)
	}
	return a
}

// TestScenarioVsPython replays testdata/http/stats.jsonl with the fixture loaded on both sides,
// then the timeseries and stats at clock instants on and around bucket boundaries.
func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	entries, err := httpdiff.LoadCorpus(filepath.Join(p.root, "testdata", "http", "stats.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var setup, main, teardown []*httpdiff.Entry
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.ID, "setup-"):
			setup = append(setup, e)
		case strings.HasPrefix(e.ID, "teardown-"):
			teardown = append(teardown, e)
		default:
			main = append(main, e)
		}
	}
	p.replay(t, "setup", setup)
	fixture, err := os.ReadFile(filepath.Join("testdata", "fixture.sql"))
	if err != nil {
		t.Fatal(err)
	}
	p.exec(t, string(fixture))
	p.replay(t, "corpus", main)
	p.sameDump(t, "corpus")

	instants := []string{
		"2026-03-01 09:00:30", "2026-03-01 09:00:59.999999", "2026-03-01 09:01:00", "2026-03-01 09:59:59.500000",
		"2026-03-01 23:59:59.999999", "2026-03-02 00:00:00", "2026-03-08 09:00:00", "2026-05-30 12:00:00",
		"2025-12-31 23:30:00",
	}
	for _, s := range instants {
		at, err := clock.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		p.setClock(t, at)
		var es []*httpdiff.Entry
		for _, b := range []string{"st-fx", "st-ent"} {
			for _, period := range []string{"1h", "12h", "1d", "7d", "30d", "90d"} {
				for _, f := range []string{"created_at", "mentioned_at", "occurred_start"} {
					es = append(es, get(fmt.Sprintf("%s-%s-%s-%s", s, b, period, f),
						fmt.Sprintf("/v1/default/banks/%s/stats/memories-timeseries?period=%s&time_field=%s", b, period, f)))
				}
			}
			es = append(es, get(s+"-"+b+"-stats", "/v1/default/banks/"+b+"/stats"))
		}
		p.replay(t, "clock "+s, es)
	}
	p.setClock(t, p.t0)
	p.replay(t, "teardown", teardown)
	p.sameDump(t, "teardown")
}

// sameDump compares both databases through hsdump.
func (p *pairEnv) sameDump(t *testing.T, step string) {
	t.Helper()
	ctx := context.Background()
	cfg, err := dump.LoadConfig(filepath.Join(p.root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var res [2]*dump.Result
	for i, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		res[i], err = dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: p.t0, Config: cfg})
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	rep, err := dump.Diff(res[0], res[1], cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Empty() {
		t.Fatalf("%s: dumps differ\n%s", step, rep.String())
	}
}

// TestStatsCacheVsPython drives the table-backed stats cache: miss, hit, forced refresh, a row an
// older build wrote, expiry and invalidation on bank deletion. The servers must run with
// HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS set to HS_STATS_CACHE_TTL (hsrun pair -set).
func TestStatsCacheVsPython(t *testing.T) {
	ttl := os.Getenv("HS_STATS_CACHE_TTL")
	if ttl == "" {
		t.Skip("HS_STATS_CACHE_TTL unset: start the pair with -set HINDSIGHT_API_BANK_STATS_CACHE_TTL_SECONDS=<n>")
	}
	seconds, err := time.ParseDuration(ttl + "s")
	if err != nil {
		t.Fatal(err)
	}
	p := newPairEnv(t)
	const stats = "/v1/default/banks/st-cache/stats"
	unit := func(n int, fact string) {
		p.exec(t, `INSERT INTO "public".memory_units (id, bank_id, text, fact_type, created_at, updated_at)
			VALUES ($1, 'st-cache', 'x', $2, '2026-02-28 12:00:00+00', '2026-02-28 12:00:00+00')`,
			fmt.Sprintf("00000000-0000-4000-8000-0000000c%04d", n), fact)
	}
	put := &httpdiff.Entry{ID: "put", Method: "PUT", Path: "/v1/default/banks/st-cache", JSON: json.RawMessage(`{}`)}
	p.replay(t, "create", []*httpdiff.Entry{put})
	if rows := p.sameCache(t, "create"); rows != "" {
		t.Fatalf("cache not empty before the first read:\n%s", rows)
	}
	unit(1, "world")
	unit(2, "experience")
	p.replay(t, "miss", []*httpdiff.Entry{get("miss", stats)})
	if rows := p.sameCache(t, "miss"); !strings.Contains(rows, `"world": 1`) {
		t.Fatalf("miss did not store the payload:\n%s", rows)
	}
	unit(3, "observation")
	p.replay(t, "hit", []*httpdiff.Entry{get("hit", stats), get("hit-alias-free", stats+"?refresh=false")})
	p.replay(t, "refresh", []*httpdiff.Entry{get("refresh", stats+"?refresh=true"), get("after-refresh", stats)})
	if rows := p.sameCache(t, "refresh"); !strings.Contains(rows, `"observation": 1`) {
		t.Fatalf("refresh did not rewrite the payload:\n%s", rows)
	}
	p.exec(t, `UPDATE "public".bank_stats_cache SET payload = payload - 'last_memory_write_at' - 'failed_consolidation' - 'paused_mental_models'
		WHERE bank_id = 'st-cache'`)
	p.replay(t, "old-row", []*httpdiff.Entry{get("old-row", stats)})
	unit(4, "world")
	p.setClock(t, p.t0.Add(seconds/2))
	p.replay(t, "within-ttl", []*httpdiff.Entry{get("within-ttl", stats)})
	p.setClock(t, p.t0.Add(seconds+time.Second))
	p.replay(t, "expired", []*httpdiff.Entry{get("expired", stats)})
	p.sameCache(t, "expired")
	p.replay(t, "delete", []*httpdiff.Entry{{ID: "delete", Method: "DELETE", Path: "/v1/default/banks/st-cache"}})
	if rows := p.sameCache(t, "delete"); rows != "" {
		t.Fatalf("bank deletion left cache rows:\n%s", rows)
	}
}
