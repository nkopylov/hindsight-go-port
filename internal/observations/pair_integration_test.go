//go:build integration

package observations_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/dump"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

type pairEnv struct {
	cfg      httpdiff.Config
	dbA, dbB string
	root     string
}

func newPairEnv(t *testing.T) *pairEnv {
	t.Helper()
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"} {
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
	return &pairEnv{
		cfg: httpdiff.Config{
			A:      &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
			B:      &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
			T0:     t0,
			Rules:  rules,
			Client: httpdiff.NewClient(),
		},
		dbA: os.Getenv("HSRUN_A_DATABASE_URL"), dbB: os.Getenv("HSRUN_B_DATABASE_URL"), root: root,
	}
}

// replay sends entries to both servers; with HS_OBSERVATIONS_OUT set, the report and the
// observations (for specdiff) go to <dir>/<step>.
func (p *pairEnv) replay(t *testing.T, step string, entries []*httpdiff.Entry) {
	t.Helper()
	cfg := p.cfg
	cfg.Entries = entries
	rep, err := httpdiff.Run(context.Background(), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("HS_OBSERVATIONS_OUT"); dir != "" {
		if err := rep.Write(filepath.Join(dir, step)); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s: %d requests, %d differing", step, rep.Requests, rep.Differing)
	if rep.Differing > 0 {
		t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
	}
}

func (p *pairEnv) exec(t *testing.T, sql string) {
	t.Helper()
	ctx := context.Background()
	for _, u := range []string{p.dbA, p.dbB} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, sql)
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
}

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
		res[i], err = dump.Dump(ctx, conn, dump.Options{Schema: "public", T0: p.cfg.T0, Config: cfg})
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

// TestScenarioVsPython replays testdata/http/observations.jsonl with the fixture loaded on both
// sides and compares the databases after the corpus and after the teardown.
func TestScenarioVsPython(t *testing.T) {
	p := newPairEnv(t)
	entries, err := httpdiff.LoadCorpus(filepath.Join(p.root, "testdata", "http", "observations.jsonl"))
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
	p.sameDump(t, "fixture")
	p.replay(t, "corpus", main)
	p.sameDump(t, "corpus")
	p.replay(t, "teardown", teardown)
	p.sameDump(t, "teardown")
}
