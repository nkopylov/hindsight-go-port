//go:build integration

package pg

import (
	"context"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

func TestGraphExpansionDeadlineCancelsOnServer(t *testing.T) {
	ctx := context.Background()
	p, err := pool.Open(ctx, pool.Options{URL: dbtest.URL(t), MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c, release, err := recall.NewBudgetedPool(p, 1).Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	g := NewLinkExpansion(New(fq.Names{Configured: "public"}), &config.StaticConfig{LinkExpansionTimeout: 0.2})

	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, timedOut, err := g.fetchExpansion(bounded, c, Statement{SQL: "SELECT pg_sleep(5) AS score"})
	if err != nil || !timedOut {
		t.Fatalf("slow query: timedOut %v, err %v", timedOut, err)
	}
	recs, timedOut, err := g.fetchExpansion(ctx, c, Statement{SQL: "SELECT 1.5::float8 AS score"})
	if err != nil || timedOut || len(recs) != 1 || recs[0].Get("score") != 1.5 {
		t.Fatalf("same connection after the cancel: %v %v %v", recs, timedOut, err)
	}

	g.st.LinkExpansionTimeout = 0
	if _, timedOut, err := g.fetchExpansion(ctx, c, Statement{SQL: "SELECT 1"}); err != nil || !timedOut {
		t.Fatalf("zero timeout: timedOut %v, err %v", timedOut, err)
	}
}
