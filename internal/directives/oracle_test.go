//go:build oracle && integration

package directives

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

var oracleN = flag.Int("oracle.n", 500, "filter combinations")

var vocab = []string{"a", "b", "c", "user:x", "user:y"}

func genTagList(r *rand.Rand) []string {
	var out []string
	for _, t := range vocab {
		if r.IntN(3) == 0 {
			out = append(out, t)
		}
	}
	return out
}

func genGroup(r *rand.Rand, depth int) any {
	if depth <= 1 || r.IntN(3) == 0 {
		t := genTagList(r)
		if t == nil {
			t = []string{}
		}
		leaf := map[string]any{"tags": t}
		if r.IntN(2) == 0 {
			leaf["match"] = string(tags.Matches[r.IntN(len(tags.Matches))])
		}
		return leaf
	}
	switch r.IntN(3) {
	case 0, 1:
		kids := make([]any, 1+r.IntN(3))
		for i := range kids {
			kids[i] = genGroup(r, depth-1)
		}
		return map[string]any{[]string{"and", "or"}[r.IntN(2)]: kids}
	default:
		return map[string]any{"not": genGroup(r, depth-1)}
	}
}

type oracleCase struct {
	BankID        string   `json:"bank_id"`
	Tags          []string `json:"tags"`
	TagsMatch     string   `json:"tags_match"`
	TagGroups     []any    `json:"tag_groups"`
	ActiveOnly    bool     `json:"active_only"`
	Limit         *int64   `json:"limit"`
	Offset        int64    `json:"offset"`
	IsolationMode bool     `json:"isolation_mode"`
}

type oracleAnswer struct {
	IDs   []string `json:"ids"`
	Total int64    `json:"total"`
	Error []string `json:"error"`
}

func seed(t *testing.T, ctx context.Context, e *engine.Engine, bankID string, r *rand.Rand) {
	t.Helper()
	c, err := e.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	if _, err := banks.New(e).EnsureBankExists(ctx, &engine.RequestContext{}, bankID, nil); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := range 60 {
		var tagArg any
		switch r.IntN(6) {
		case 0:
			tagArg = nil
		case 1:
			tagArg = []string{}
		default:
			tagArg = genTagList(r)
			if tagArg.([]string) == nil {
				tagArg = []string{}
			}
		}
		created := base.Add(time.Duration(r.IntN(4)) * time.Minute)
		if _, err := c.Exec(ctx, `INSERT INTO public.directives (bank_id, name, content, priority, is_active, tags, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`,
			bankID, fmt.Sprintf("d%02d", i), "rule", r.IntN(3)-1, r.IntN(4) != 0, tagArg, created); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		c, err := e.Pool.Acquire(context.Background())
		if err != nil {
			return
		}
		defer c.Release()
		_, _ = c.Exec(context.Background(), `DELETE FROM public.directives WHERE bank_id = $1`, bankID)
		_, _ = c.Exec(context.Background(), `DELETE FROM public.banks WHERE bank_id = $1`, bankID)
	})
}

// TestOracleList: on one seeded database (mixed and NULL tags, priorities, equal created_at,
// inactive rows), List and the reference's list_directives give the same ids in the same order
// and the same total for every generated filter.
func TestOracleList(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	pl, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)

	r := rand.New(rand.NewPCG(5, 16))
	bankID := fmt.Sprintf("p516-oracle-%d", clock.Real{}.Now().UnixNano())
	seed(t, ctx, e, bankID, r)

	cases := make([]oracleCase, *oracleN)
	for i := range cases {
		c := oracleCase{BankID: bankID, TagsMatch: string(tags.Matches[r.IntN(len(tags.Matches))]),
			ActiveOnly: r.IntN(2) == 0, IsolationMode: r.IntN(3) == 0}
		if r.IntN(25) == 0 {
			c.BankID = bankID + "-missing"
		}
		if r.IntN(2) == 0 {
			c.Tags = genTagList(r)
		}
		if r.IntN(3) == 0 {
			c.TagGroups = []any{}
			for range 1 + r.IntN(2) {
				c.TagGroups = append(c.TagGroups, genGroup(r, 1+r.IntN(3)))
			}
		}
		if r.IntN(4) != 0 {
			l := int64(1 + r.IntN(15))
			c.Limit = &l
		}
		if r.IntN(2) == 0 {
			c.Offset = int64(r.IntN(20))
		}
		cases[i] = c
	}

	root := dbtest.RepoRoot()
	prof, err := proc.LoadProfile(filepath.Join(root, "harness", "profiles"), "p1-ref")
	if err != nil {
		t.Fatal(err)
	}
	env, err := prof.Expand(map[string]string{"HSRUN_PORT": "0", "HSRUN_DATABASE_URL": url,
		"HSRUN_PROXY_URL": "http://127.0.0.1:1", "HSRUN_FLASHRANK_CACHE": t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	py, err := oracle.Start(oracle.Options{Script: filepath.Join(root, "tools", "pyoracle", "directives_server.py"),
		Timeout: 5 * time.Minute, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(py.Close)
	var want []oracleAnswer
	if err := py.CallInto(ctx, "directives.list", map[string]any{"database_url": url, "cases": cases}, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Fatalf("oracle answered %d of %d cases", len(want), len(cases))
	}

	s := New(e, banks.New(e))
	mismatches, errorsSeen, nonEmpty := 0, 0, 0
	for i, c := range cases {
		o := ListOptions{Tags: c.Tags, Match: tags.Match(c.TagsMatch), ActiveOnly: c.ActiveOnly, Limit: c.Limit,
			Offset: big.NewInt(c.Offset), IsolationMode: c.IsolationMode}
		if c.TagGroups != nil {
			raw, _ := json.Marshal(c.TagGroups)
			v, err := pyjson.Loads(raw)
			if err == nil {
				o.Groups, err = tags.ParseGroups(v)
			}
			if err != nil {
				t.Fatalf("case %d: groups: %v", i, err)
			}
		}
		page, err := s.List(ctx, &engine.RequestContext{}, c.BankID, o)
		w := want[i]
		var diff string
		switch {
		case w.Error != nil || err != nil:
			errorsSeen++
			var ve *engine.ErrValidation
			if w.Error == nil || err == nil || !errors.As(err, &ve) || !strings.Contains(w.Error[1], ve.Reason) {
				diff = fmt.Sprintf("python error %v, go error %v", w.Error, err)
			}
		default:
			got := make([]string, len(page.Items))
			for j, d := range page.Items {
				got[j] = d.ID
			}
			if len(got) > 0 {
				nonEmpty++
			}
			if !slices.Equal(got, w.IDs) || page.Total != w.Total {
				diff = fmt.Sprintf("python %v (total %d), go %v (total %d)", w.IDs, w.Total, got, page.Total)
			}
		}
		if diff != "" {
			mismatches++
			if mismatches <= 10 {
				b, _ := json.Marshal(c)
				t.Errorf("case %d %s: %s", i, b, diff)
			}
		}
	}
	t.Logf("%d cases, %d mismatches; %d errors, %d non-empty pages", len(cases), mismatches, errorsSeen, nonEmpty)
	if nonEmpty < len(cases)/4 {
		t.Errorf("only %d non-empty pages: the seed does not exercise the filters", nonEmpty)
	}
}
