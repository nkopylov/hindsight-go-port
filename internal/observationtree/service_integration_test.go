//go:build integration

package observationtree_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/entities"
	"github.com/nkopylov/hindsight-go-port/internal/observationtree"
)

// Upstream test_observation_tree_is_the_same_when_entities_are_read_in_pages.
func TestObservationTreeIsTheSameWhenEntitiesAreReadInPages(t *testing.T) {
	ctx := context.Background()
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 1536,
		RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy", "HINDSIGHT_API_RERANKER_PROVIDER=rrf", "HINDSIGHT_API_LLM_API_KEY=dummy"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	e := engine.New(cfg, p, apikey.None{Schema: "public"}, clock.Real{})
	b := banks.New(e)
	rc := &engine.RequestContext{Internal: true}
	bank := "ot-paged"
	if _, err := b.EnsureBankExists(ctx, rc, bank, nil); err != nil {
		t.Fatal(err)
	}
	s := &seeder{ents: map[string]string{}}
	s.b.WriteString("BEGIN;\n")
	for _, sub := range [][2]any{{"redis", []string{"Redis", "TTL"}}, {"gpu", []string{"GPU", "vLLM"}},
		{"s3", []string{"S3", "bucket"}}, {"pg", []string{"Postgres", "locking"}}} {
		s.subject(bank, sub[0].(string), sub[1].([]string), 20, nil)
	}
	s.b.WriteString("COMMIT;\n")
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, s.b.String())
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ot := observationtree.New(e, b)
	body := func() string {
		tree, err := ot.Tree(ctx, rc, bank, entities.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		out, err := observationtree.Response(tree).AppendJSON(nil)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	whole := body()
	defer func(n int) { observationtree.EntityPage = n }(observationtree.EntityPage)
	observationtree.EntityPage = 7
	if paged := body(); paged != whole {
		t.Fatalf("paged tree differs\n%s\n%s", paged, whole)
	}
	about := 0
	for _, f := range observationtree.IterFiles(mustTree(t, ot, rc, bank)) {
		if f.Kind == "topic" && len(f.About) > 0 {
			about++
		}
	}
	if about == 0 {
		t.Fatal("no topic file has an about list")
	}
}

func mustTree(t *testing.T, ot *observationtree.Service, rc *engine.RequestContext, bank string) *observationtree.Folder {
	tree, err := ot.Tree(context.Background(), rc, bank, entities.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}
