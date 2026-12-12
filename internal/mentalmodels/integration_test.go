//go:build integration

package mentalmodels

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/db/dbtest"
	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/db/schema"
	"github.com/nkopylov/hindsight-go-port/internal/db/tx"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

func vectorOf(text string) []float64 {
	h := fnv.New64a()
	h.Write([]byte(text))
	s := h.Sum64()
	return []float64{float64(s%1000) / 1000, float64((s/1000)%1000) / 1000, 0.5}
}

type fixture struct {
	ctx  context.Context
	e    *engine.Engine
	s    *Service
	bank string
	rc   *engine.RequestContext
	hook func(text string)
	mu   sync.Mutex
	seen []string
}

func newFixture(t *testing.T) *fixture {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	url := dbtest.URL(t)
	if _, err := schema.Startup(ctx, url, schema.Options{Schemas: []string{"public"}, Configured: "public", Dim: 3, RunMigrations: true}); err != nil {
		t.Fatal(err)
	}
	pl, err := pool.Open(ctx, pool.Options{URL: url, MinSize: 1, MaxSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.New(cfg, pl, apikey.None{Schema: "public"}, clock.Real{})
	t.Cleanup(e.Close)
	f := &fixture{ctx: ctx, e: e, rc: &engine.RequestContext{}, bank: fmt.Sprintf("p517-%d", clock.Real{}.Now().UnixNano())}
	f.s = New(e, banks.New(e), func(_ context.Context, texts []string) ([][]float64, error) {
		f.mu.Lock()
		f.seen = append(f.seen, texts...)
		hook := f.hook
		f.mu.Unlock()
		if hook != nil {
			hook(texts[0])
		}
		out := make([][]float64, len(texts))
		for i, x := range texts {
			out[i] = vectorOf(x)
		}
		return out, nil
	})
	return f
}

func (f *fixture) create(t *testing.T, id, name, content string) {
	t.Helper()
	if _, err := f.s.Create(f.ctx, f.rc, f.bank, Create{ID: &id, Name: name, SourceQuery: "q"}); err != nil {
		t.Fatal(err)
	}
	if content != "" {
		if _, err := f.s.Update(f.ctx, f.rc, f.bank, id, Update{Content: &content}); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fixture) query(t *testing.T, sql string, args ...any) []string {
	t.Helper()
	c, err := f.e.Pool.Acquire(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(f.ctx, sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// TestHistoryTrim: rows written in one transaction share changed_at, so the trim keeps the
// higher id; each kind is trimmed on its own.
func TestHistoryTrim(t *testing.T) {
	f := newFixture(t)
	f.create(t, "mm-trim", "trim", "")
	err := f.e.Pool.RetryTx(f.ctx, func(ctx context.Context, c *tx.Conn) error {
		if err := f.s.InsertHistoryRow(ctx, c, f.bank, "mm-trim", `{"previous_content": "v1"}`, 1, false); err != nil {
			return err
		}
		if err := f.s.InsertHistoryRow(ctx, c, f.bank, "mm-trim", `{"kind": "refresh_failed", "outcome": "x"}`, 1, true); err != nil {
			return err
		}
		if err := f.s.InsertHistoryRow(ctx, c, f.bank, "mm-trim", `{"previous_content": "v2"}`, 1, false); err != nil {
			return err
		}
		return f.s.InsertHistoryRow(ctx, c, f.bank, "mm-trim", `{"kind": "refresh_failed", "outcome": "y"}`, 1, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := f.query(t, "SELECT content::text FROM mental_model_history WHERE bank_id = $1 AND mental_model_id = 'mm-trim' ORDER BY id", f.bank)
	want := []string{`{"previous_content": "v2"}`, `{"kind": "refresh_failed", "outcome": "y"}`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("history rows = %q, want %q", got, want)
	}

	entries, ok, err := f.s.History(f.ctx, f.rc, f.bank, "mm-trim")
	if err != nil || !ok || len(entries) != 2 {
		t.Fatalf("History = %v, %v, %v", entries, ok, err)
	}
	if k, _ := entries[0].Get("kind"); k != HistoryKindFailure {
		t.Fatalf("newest entry is not the failure row: %v", entries[0].Keys())
	}
}

// TestUpdateRace: a content edit whose pre-read embedding raced a rename re-embeds under the
// row lock from the renamed name and the new content.
func TestUpdateRace(t *testing.T) {
	f := newFixture(t)
	f.create(t, "mm-race", "old name", "old content")
	newName, newContent := "new name", "new content"
	var renamed atomic.Bool
	f.hook = func(string) {
		if renamed.CompareAndSwap(false, true) {
			if _, err := f.s.Update(f.ctx, f.rc, f.bank, "mm-race", Update{Name: &newName}); err != nil {
				t.Error(err)
			}
		}
	}
	f.mu.Lock()
	f.seen = nil
	f.mu.Unlock()
	if _, err := f.s.Update(f.ctx, f.rc, f.bank, "mm-race", Update{Content: &newContent}); err != nil {
		t.Fatal(err)
	}
	want := []string{"old name new content\n", "new name old content\n", "new name new content\n"}
	if strings.Join(f.seen, "|") != strings.Join(want, "|") {
		t.Fatalf("embedded %q, want %q", f.seen, want)
	}
	got := f.query(t, "SELECT name || '|' || content || '|' || embedding::text FROM mental_models WHERE bank_id = $1 AND id = 'mm-race'", f.bank)
	v := vectorOf("new name new content\n")
	wantRow := "new name|new content\n|" + strings.ReplaceAll(pyfmt.ReprFloatList(v), " ", "")
	if len(got) != 1 || got[0] != wantRow {
		t.Fatalf("row = %q, want %q", got, wantRow)
	}
}
