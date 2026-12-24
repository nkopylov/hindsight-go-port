//go:build integration

package recall_test

import (
	"context"
	"fmt"
	"maps"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/decision/decisiontest"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
	"github.com/nkopylov/hindsight-go-port/internal/recall/budget"
	"github.com/nkopylov/hindsight-go-port/internal/recall/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/internal/tags"
)

// whereStore answers every read of a recall and notes which database the read ran on.
type whereStore struct {
	mu    sync.Mutex
	where map[string]string
}

func (w *whereStore) note(ctx context.Context, c *tx.Conn, read string) error {
	var db string
	if err := c.QueryRow(ctx, "SELECT current_database()").Scan(&db); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.where[read] = db
	return nil
}

func (w *whereStore) RecallUnified(ctx context.Context, conns recall.Conns, _ *config.StaticConfig, _ recall.UnifiedQuery, _ recall.GraphRetriever) (map[string]*recall.Arms, error) {
	c, release, err := conns.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	chunk := "chunk"
	return map[string]*recall.Arms{
		"world":       {Semantic: []*recall.RetrievalResult{{ID: "raw", Text: "raw", FactType: "world", ChunkID: &chunk, Similarity: f64(0.9)}}},
		"observation": {Semantic: []*recall.RetrievalResult{{ID: "obs", Text: "obs", FactType: "observation", Similarity: f64(0.8)}}},
	}, w.note(ctx, c, "arms")
}

func (w *whereStore) RecallObservationSourceIDs(ctx context.Context, c *tx.Conn, _ string, _ []string) (map[string][]string, error) {
	return nil, w.note(ctx, c, "observation sources to drop")
}

func (w *whereStore) RecallObservationChunkIDs(ctx context.Context, c *tx.Conn, _ []string) ([]budget.ObservationChunks, error) {
	return nil, w.note(ctx, c, "observation chunks")
}

func (w *whereStore) RecallChunks(ctx context.Context, c *tx.Conn, _ []string) (map[string]pg.RecallChunk, error) {
	doc := "doc"
	return map[string]pg.RecallChunk{"chunk": {ChunkRow: budget.ChunkRow{Text: "text"}, DocumentID: &doc}}, w.note(ctx, c, "chunks")
}

func (w *whereStore) RecallDocumentsTags(ctx context.Context, c *tx.Conn, _ string, _ []string, _ pg.RecallFilter) (map[string][]string, error) {
	return nil, w.note(ctx, c, "document tags")
}

func (w *whereStore) RecallObservationSources(ctx context.Context, c *tx.Conn, _ []string) ([]budget.ObservationSources, error) {
	return []budget.ObservationSources{{ObservationID: "obs", SourceIDs: []string{"src"}}}, w.note(ctx, c, "observation sources")
}

func (w *whereStore) RecallSourceFacts(ctx context.Context, c *tx.Conn, _ string, _ []string) (map[string]*recall.RetrievalResult, error) {
	return map[string]*recall.RetrievalResult{"src": {ID: "src", Text: "src", FactType: "world"}}, w.note(ctx, c, "source facts")
}

func (w *whereStore) RecallEntityMap(ctx context.Context, c *tx.Conn, _ []string) (map[string][]pg.RecallEntity, error) {
	return nil, w.note(ctx, c, "entities")
}

func (w *whereStore) UnitEmbeddings(ctx context.Context, c *tx.Conn, _ string, _ []string) ([]pg.Record, error) {
	return nil, w.note(ctx, c, "embeddings for dedup")
}

// twoDatabases are URLs of an empty main database and an empty stand-in for its replica.
func twoDatabases(t *testing.T) (primary, replica string) {
	t.Helper()
	base := dbtest.URL(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	urls := map[string]string{}
	for _, kind := range []string{"primary", "replica"} {
		name := fmt.Sprintf("hs_%s_%d", kind, os.Getpid())
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") })
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		urls[kind] = u.String()
	}
	return urls["primary"], urls["replica"]
}

func TestRecallReadsFromTheReplica(t *testing.T) {
	primary, replica := twoDatabases(t)
	open := func(o pool.Options) *pool.Pool {
		p, err := pool.Open(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	cfg, err := config.Load([]string{"HINDSIGHT_API_READ_DATABASE_URL=" + replica, "HINDSIGHT_API_READ_DB_POOL_MIN_SIZE=1", "HINDSIGHT_API_READ_DB_POOL_MAX_SIZE=3"})
	if err != nil {
		t.Fatal(err)
	}
	read := open(pool.ReadOptionsFromConfig(&cfg.Static, *cfg.Static.ReadDatabaseURL, "m"))
	if read.MinSize() != 1 || read.Stat().MaxConns() != 3 {
		t.Errorf("replica pool %d to %d, want 1 to 3", read.MinSize(), read.Stat().MaxConns())
	}
	store := &whereStore{where: map[string]string{}}
	endpoint := &decisiontest.Endpoint{}
	endpoint.Start("m", decisiontest.Script{})
	srv := httptest.NewServer(endpoint)
	defer srv.Close()
	model, err := decision.New(&cfg.Static, &config.DecisionModel{Provider: "typesafe", Model: "m", APIKey: "k", BaseURL: srv.URL, Timeout: 10, MaxConcurrent: 4})
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(d *pipeline.Deps) {
		d.Reranker = &rerank.CrossEncoder{Decision: model}
		d.Pool, d.ReadPool = open(pool.Options{URL: primary, MinSize: 1, MaxSize: 3}), read
		d.Memories, d.Enrich = store, store
	})
	yes := true
	_, err = h.svc.Recall(context.Background(), pipeline.Request{BankID: "b", Query: "alpha", Budget: "mid", MaxTokens: 4096,
		FactTypes: []string{"world", "observation"}, PreferObservations: &yes, Dedup: &yes, Tags: []string{"x"}, TagsMatch: tags.Match("any"),
		IncludeChunks: true, MaxChunkTokens: 100, IncludeEntities: true, MaxEntityTokens: 100,
		IncludeSourceFacts: true, MaxSourceFactsTokens: 100, MaxSourceFactsTokensPerObservation: -1})
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(store.where)) {
		kind := strings.Split(store.where[name], "_")[1]
		byKind[kind] = append(byKind[kind], name)
	}
	want := map[string][]string{
		"primary": {"document tags", "embeddings for dedup", "observation sources to drop"},
		"replica": {"arms", "chunks", "entities", "observation chunks", "observation sources", "source facts"},
	}
	if !maps.EqualFunc(byKind, want, slices.Equal) {
		t.Errorf("reads by database:\n%v\nwant\n%v", byKind, want)
	}
}

// A replica that is down stops the start, unless its pool may be empty: then the first recall finds out.
func TestReplicaDownAtStart(t *testing.T) {
	o := pool.Options{URL: "postgresql://u:p@127.0.0.1:1/db", MinSize: 1, MaxSize: 2, AcquireTimeout: 2 * time.Second}
	if _, err := pool.Open(context.Background(), o); err == nil {
		t.Error("the pool opened without a server")
	}
	o.MinSize, o.Lazy = 0, true
	p, err := pool.Open(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.Acquire(context.Background()); err == nil {
		t.Error("a connection without a server")
	}
}
