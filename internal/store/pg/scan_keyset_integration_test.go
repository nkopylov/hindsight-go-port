//go:build integration

package pg_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// TestScanMemoriesKeyset ports test_scan_memories_keyset.py (368d402da): a walk returns every row
// once in (created_at, id) order, and a row deleted behind the cursor does not make it skip one.
func TestScanMemoriesKeyset(t *testing.T) {
	ctx := context.Background()
	const sch = "store_scan_keyset_it"
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{sch}, Configured: sch, Dim: 1536, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	db, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	c, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	store := pg.New(fq.Names{Configured: sch})
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var want []string
	for i := range 7 {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		want = append(want, id)
		if _, err := c.Exec(ctx, `INSERT INTO `+sch+`.memory_units (id, bank_id, text, fact_type, created_at)
			VALUES ($1, 'keyset', 'fact', 'world', $2)`, id, base.Add(time.Duration(i/3)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	walk := func(between func()) []string {
		var got []string
		token := ""
		for {
			recs, next, err := store.ScanMemories(ctx, c.Conn, pg.ScanQuery{BankID: "keyset", Limit: 2, PageToken: token})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range recs {
				got = append(got, fmt.Sprint(r.Get("id")))
			}
			if next == "" {
				return got
			}
			token = next
			if between != nil {
				between()
			}
		}
	}
	if got := walk(nil); !slices.Equal(got, want) {
		t.Fatalf("walk %v, want %v", got, want)
	}
	deleted := false
	got := walk(func() {
		if !deleted {
			deleted = true
			if _, err := c.Exec(ctx, `DELETE FROM `+sch+`.memory_units WHERE id = $1`, want[0]); err != nil {
				t.Fatal(err)
			}
		}
	})
	if !slices.Equal(got, want) {
		t.Fatalf("walk with a delete %v, want %v", got, want)
	}
}
