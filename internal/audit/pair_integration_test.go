//go:build integration

package audit_test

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

// pairEnv is the two servers hsrun pair started (Python on A, Go on B) on the phase-1 seed.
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
			t.Skipf("%s unset: run under hsrun pair --seed testdata/seed/p1.dump", k)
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
	p.requireSeed(t)
	return p
}

func (p *pairEnv) requireSeed(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, p.dbA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM "public".banks WHERE bank_id = 'p1-docs'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Skip("bank p1-docs missing: start the pair with --seed testdata/seed/p1.dump")
	}
}

func (p *pairEnv) setClock(t *testing.T, at time.Time) {
	t.Helper()
	if err := clock.WriteFile(p.clockFile, at); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
}

func (p *pairEnv) replay(t *testing.T, step string, entries ...*httpdiff.Entry) {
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

func req(id, method, path, body string) *httpdiff.Entry {
	e := &httpdiff.Entry{ID: id, Method: method, Path: path, Source: "scenario:" + id}
	if body != "" {
		e.JSON = json.RawMessage(body)
	}
	return e
}

// auditRows is one side's audit_log as text, for the failure message.
func auditRows(t *testing.T, url string) (string, int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `SELECT action, transport, bank_id, started_at::text, ended_at::text, request::text, response::text, metadata::text
		FROM "public".audit_log ORDER BY started_at, action, request::text, response::text`)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	n := 0
	for rows.Next() {
		var action, transport, started, metadata string
		var bank, ended, request, response *string
		if err := rows.Scan(&action, &transport, &bank, &started, &ended, &request, &response, &metadata); err != nil {
			t.Fatal(err)
		}
		str := func(s *string) string {
			if s == nil {
				return "NULL"
			}
			return *s
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", action, transport, str(bank), started, str(ended), str(request), str(response), metadata)
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String(), n
}

// sameAuditLog waits for the background writes to reach wantRows on both sides, then compares
// both databases through hsdump with audit_log compared as a multiset of every column but id.
func (p *pairEnv) sameAuditLog(t *testing.T, step string, wantRows int) {
	t.Helper()
	for range 100 {
		_, na := auditRows(t, p.dbA)
		_, nb := auditRows(t, p.dbB)
		if na >= wantRows && nb >= wantRows {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	a, na := auditRows(t, p.dbA)
	b, nb := auditRows(t, p.dbB)
	if na != wantRows || nb != wantRows {
		t.Fatalf("%s: audit_log rows A %d, B %d, want %d\nA:\n%s\nB:\n%s", step, na, nb, wantRows, a, b)
	}
	ctx := context.Background()
	cfg, err := dump.LoadConfig(filepath.Join(p.root, "harness", "dump", "tables.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tables["audit_log"] = &dump.Table{
		Policy:  dump.Multiset,
		Reason:  "P1.30 scenario: rows the audited routes write; ids are uuid4",
		Columns: []string{"action", "transport", "bank_id", "started_at", "ended_at", "request", "response", "metadata"},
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
		t.Fatalf("%s: dumps differ\n%s\nA audit_log:\n%s\nB audit_log:\n%s", step, rep.String(), a, b)
	}
	t.Logf("%s: %d audit_log rows, dumps equal", step, wantRows)
}

const seedAuditRows = 26

// TestScenarioVsPython drives the audited routes on banks with and without audit_log_enabled and
// compares the audit_log rows both servers write, then reads them back through the audit and
// LLM-trace routes at clock instants inside the 1d windows.
func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	const bank = "/v1/default/banks/au-on"
	p.replay(t, "create",
		req("create", "PUT", bank, `{"name": "Audited"}`),
		req("enable", "PATCH", bank+"/config", `{"updates": {"audit_log_enabled": true}}`),
		req("plain-create", "PUT", "/v1/default/banks/au-off", `{}`),
		req("plain-update", "PATCH", "/v1/default/banks/au-off", `{"name": "Not audited"}`),
	)
	p.sameAuditLog(t, "create", seedAuditRows)

	p.replay(t, "audited",
		req("update-bank", "PATCH", bank, `{"name": "Audited bank", "mission": "Keep a log", "disposition_empathy": 4}`),
		req("put-bank", "PUT", bank, `{"retain_mission": "Only facts", "observations_mission": null}`),
		req("alias-create", "POST", bank+"/aliases", `{"alias": "au-alias"}`),
		req("alias-primary", "PATCH", bank+"/aliases/au-alias", `{"primary": true}`),
		req("via-alias", "PATCH", "/v1/default/banks/au-alias", `{"name": "Through the alias"}`),
		req("alias-missing", "DELETE", bank+"/aliases/au-nope", ""),
		req("alias-delete", "DELETE", bank+"/aliases/au-alias", ""),
		req("config-update", "PATCH", bank+"/config", `{"updates": {"retain_chunk_size": 2000, "default_timezone": "Europe/Berlin"}}`),
		req("config-bad", "PATCH", bank+"/config", `{"updates": {"no_such_field": 1}}`),
		req("cancel-missing", "DELETE", bank+"/operations/00000000-0000-4000-8000-0000000000aa", ""),
		req("retry-bad-id", "POST", bank+"/operations/not-a-uuid/retry", ""),
		req("clone-flag-off", "POST", bank+"/clone?target_bank_id=au-clone", ""),
		req("clear", "DELETE", bank+"/memories", ""),
		req("stats", "GET", bank+"/stats", ""),
		req("plain-delete-config", "DELETE", "/v1/default/banks/au-off/config", ""),
		req("plain-clear", "DELETE", "/v1/default/banks/au-off/memories", ""),
	)
	p.sameAuditLog(t, "audited", seedAuditRows+13)

	p.replay(t, "seed-bank",
		req("p1-update", "PATCH", "/v1/default/banks/p1-docs", `{"name": "Phase one documents, renamed"}`),
		req("p1-retry", "POST", "/v1/default/banks/p1-docs/operations/00000000-0000-4000-8000-000000000101/retry", ""),
		req("p1-cancel", "DELETE", "/v1/default/banks/p1-docs/operations/00000000-0000-4000-8000-000000000103", ""),
		req("p1-delete-op", "DELETE", "/v1/default/banks/p1-docs/operations/00000000-0000-4000-8000-000000000102/delete", ""),
		req("p1-under-update", "PATCH", "/v1/default/banks/p1_under", `{"name": "Not audited"}`),
	)
	p.sameAuditLog(t, "seed-bank", seedAuditRows+17)

	p.replay(t, "reset",
		req("reset", "DELETE", bank+"/config", ""),
		req("after-reset", "PATCH", bank, `{"name": "Audit off again"}`),
		req("re-enable", "PATCH", bank+"/config", `{"updates": {"audit_log_enabled": true}}`),
		req("delete", "DELETE", bank, ""),
		req("delete-again", "DELETE", bank, ""),
	)
	p.sameAuditLog(t, "reset", seedAuditRows+19)

	reads := func(prefix string) []*httpdiff.Entry {
		var es []*httpdiff.Entry
		for _, b := range []string{"p1-docs", "au-on", "p1-other"} {
			base := "/v1/default/banks/" + b
			es = append(es,
				req(prefix+b+"-audit", "GET", base+"/audit-logs?limit=500", ""),
				req(prefix+b+"-audit-http", "GET", base+"/audit-logs?transport=http&limit=500", ""),
				req(prefix+b+"-audit-stats-1d", "GET", base+"/audit-logs/stats?period=1d", ""),
				req(prefix+b+"-audit-stats-7d", "GET", base+"/audit-logs/stats", ""),
				req(prefix+b+"-llm-stats-1d", "GET", base+"/llm-requests/stats?period=1d", ""),
				req(prefix+b+"-llm-stats-1d-model", "GET", base+"/llm-requests/stats?period=1d&split_by=model", ""),
				req(prefix+b+"-llm-stats-1d-op-embedding", "GET", base+"/llm-requests/stats?period=1d&split_by=operation&call_type=embedding", ""),
				req(prefix+b+"-llm-stats-7d", "GET", base+"/llm-requests/stats?period=7d&split_by=operation", ""),
			)
		}
		return es
	}
	p.replay(t, "read T0", reads("t0-")...)
	for _, s := range []string{"2026-02-20 12:30:00", "2026-02-20 23:59:59.999999", "2026-02-21 00:00:00", "2026-02-21 10:00:00.000001",
		"2026-02-21 12:00:00", "2026-02-27 12:00:00"} {
		at, err := clock.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		p.setClock(t, at)
		p.replay(t, "read "+s, reads(s+"-")...)
	}
}
