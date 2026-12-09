//go:build integration

package handlers

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

// TestRouteTableMatchesRegistration: a route is stub-501 in tools/routesgen/scope.tsv (and so in
// docs/routes.tsv) exactly when the production server registers no handler for it.
func TestRouteTableMatchesRegistration(t *testing.T) {
	url := dbtest.URL(t)
	env := []string{"HINDSIGHT_API_DATABASE_URL=" + url, "HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=dummy", "HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL=http://127.0.0.1:1/v1",
		"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS=1536", "HINDSIGHT_API_RERANKER_PROVIDER=rrf",
		"HINDSIGHT_API_LLM_API_KEY=dummy", "HINDSIGHT_API_LLM_BASE_URL=http://127.0.0.1:1/v1"}
	cfg, err := config.Load(env)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := apikey.FromEnv(env, cfg.Static.DatabaseSchema)
	if err != nil {
		t.Fatal(err)
	}
	emb, err := embeddings.FromConfig(&cfg.Static, env)
	if err != nil {
		t.Fatal(err)
	}
	p, err := pool.Open(context.Background(), pool.OptionsFromConfig(&cfg.Static, url, "route-table"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	s, err := New(Deps{
		Engine:     engine.New(cfg, p, auth, clock.Real{}),
		Config:     cfg,
		Metrics:    metrics.New(),
		Started:    clock.MonoNow(),
		Embeddings: emb,
	})
	if err != nil {
		t.Fatal(err)
	}
	var drift []string
	for i, r := range httpapi.Routes {
		registered := s.rt.Registered(i)
		if registered == (r.Status == "stub-501") {
			want := "stub-501"
			if registered {
				want = "implemented or partial"
			}
			drift = append(drift, fmt.Sprintf("%s\t%s\t%s\t%s (want %s)", r.Allow, r.Path, r.Phase, r.Status, want))
		}
	}
	if len(drift) > 0 {
		t.Fatalf("tools/routesgen/scope.tsv disagrees with the registered handlers; fix these rows, then go run ./tools/routesgen:\n%s",
			strings.Join(drift, "\n"))
	}
}
