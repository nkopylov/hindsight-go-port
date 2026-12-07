//go:build integration

package memories_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/harness/httpdiff"
)

// TestMemoriesVsPython replays testdata/http/memories-read.jsonl against the two servers hsrun pair
// started: the setup-* entries create the banks, the fixture is loaded into both databases, then
// the rest of the corpus runs. HS_HTTPDIFF_OUT, when set, receives each step's report.
func TestMemoriesVsPython(t *testing.T) {
	for _, k := range []string{"HSRUN_A_URL", "HSRUN_B_URL", "HSRUN_A_DATABASE_URL", "HSRUN_B_DATABASE_URL", "HSRUN_T0"} {
		if os.Getenv(k) == "" {
			t.Skipf("%s unset: run under hsrun pair", k)
		}
	}
	root := dbtest.RepoRoot()
	t0, err := clock.Parse(os.Getenv("HSRUN_T0"))
	if err != nil {
		t.Fatal(err)
	}
	rules, err := httpdiff.LoadRules(filepath.Join(root, "docs", "unstable-orders.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := httpdiff.LoadCorpus(filepath.Join(root, "testdata", "http", "memories-read.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var setup, main []*httpdiff.Entry
	for _, e := range entries {
		if strings.HasPrefix(e.ID, "setup-") {
			setup = append(setup, e)
		} else {
			main = append(main, e)
		}
	}
	replay := func(step string, es []*httpdiff.Entry) {
		cfg := httpdiff.Config{
			A:       &httpdiff.Side{Name: "A", Kind: os.Getenv("HSRUN_A_KIND"), BaseURL: os.Getenv("HSRUN_A_URL")},
			B:       &httpdiff.Side{Name: "B", Kind: os.Getenv("HSRUN_B_KIND"), BaseURL: os.Getenv("HSRUN_B_URL")},
			T0:      t0,
			Rules:   rules,
			Client:  httpdiff.NewClient(),
			Entries: es,
		}
		rep, err := httpdiff.Run(context.Background(), &cfg)
		if err != nil {
			t.Fatal(err)
		}
		statuses := map[int]int{}
		for _, o := range rep.Observations {
			if o.Side == "A" {
				statuses[o.Status]++
			}
		}
		t.Logf("%s: %d requests, %d differing; side A statuses %v", step, rep.Requests, rep.Differing, statuses)
		if dir := os.Getenv("HS_HTTPDIFF_OUT"); dir != "" {
			if err := rep.Write(filepath.Join(dir, step)); err != nil {
				t.Fatal(err)
			}
		}
		if rep.Differing > 0 {
			t.Fatalf("%s: %d of %d responses differ\n%s", step, rep.Differing, rep.Requests, rep.Text())
		}
	}
	replay("setup", setup)
	fixture, err := os.ReadFile(filepath.Join("testdata", "fixture.sql"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, u := range []string{os.Getenv("HSRUN_A_DATABASE_URL"), os.Getenv("HSRUN_B_DATABASE_URL")} {
		conn, err := pgx.Connect(ctx, u)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(ctx, string(fixture))
		_ = conn.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	replay("corpus", main)
}
