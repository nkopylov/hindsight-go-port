package banks

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestIDProblem(t *testing.T) {
	for _, c := range []struct{ id, want string }{
		{"ok-id", ""},
		{"", "Bank id must not be empty"},
		{strings.Repeat("é", 96), ""},
		{strings.Repeat("é", 96) + "x", "Bank id is too long: at most 192 bytes of UTF-8 are allowed"},
		{"a\x7fb", "Bank id must not contain control characters"},
		{"a\u0085b", "Bank id must not contain control characters"},
		{"a" + string(rune(0x200b)) + "b", ""},
		{"a/b", "Bank id must not contain '/': it would split the URL path"},
	} {
		if got := IDProblem(c.id, "Bank id"); got != c.want {
			t.Errorf("IDProblem(%q) = %q, want %q", c.id, got, c.want)
		}
	}
	var ve *engine.ErrValidation
	if err := ValidateNewBankID("_x"); !errors.As(err, &ve) || ve.Status != 400 ||
		ve.Reason != "Bank id must not start with '_': that prefix is reserved" {
		t.Errorf("ValidateNewBankID(_x) = %v", err)
	}
}

func TestKeySegment(t *testing.T) {
	for in, want := range map[string]string{
		"public":  "public",
		"a.b c/d": "a%2Eb%20c%2Fd",
		"x_y-z~":  "x_y-z~",
		"é":       "%C3%A9",
		"100%":    "100%25",
	} {
		if got := KeySegment(in); got != want {
			t.Errorf("KeySegment(%q) = %q, want %q", in, got, want)
		}
	}
	if got := likePattern("t/a_b%c!d"); got != "t/a!_b!%c!!d" {
		t.Errorf("likePattern = %q", got)
	}
}

func TestOverlay(t *testing.T) {
	cfg := pyjson.NewOrderedMap()
	cfg.Set("reflect_mission", "")
	cfg.Set("disposition_skepticism", int64(5))
	cfg.Set("disposition_empathy", nil)
	d, m := overlay(DefaultDisposition, "stored", cfg)
	if m != "stored" || d != (Disposition{Skepticism: 5, Literalism: 3, Empathy: 3}) {
		t.Errorf("overlay = %+v %q", d, m)
	}
	cfg.Set("reflect_mission", "cfg")
	if _, m := overlay(DefaultDisposition, "stored", cfg); m != "cfg" {
		t.Errorf("mission = %q", m)
	}
}

func TestTTLCache(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(0, 0)
	c := NewTTLCache(30, 2)
	c.mono = func() time.Time { return now }
	loads := 0
	load := func(v string) func(context.Context) (any, error) {
		return func(context.Context) (any, error) { loads++; return v, nil }
	}
	if v, _ := c.GetOrLoad(ctx, "s", "a", load("1")); v != "1" {
		t.Fatal(v)
	}
	if v, _ := c.GetOrLoad(ctx, "s", "a", load("2")); v != "1" || loads != 1 {
		t.Fatalf("cached: %v after %d loads", v, loads)
	}
	if v, _ := c.GetOrLoad(ctx, "other", "a", load("3")); v != "3" {
		t.Fatalf("schemas share entries: %v", v)
	}
	_, _ = c.GetOrLoad(ctx, "s", "b", load("4"))
	if v, _ := c.GetOrLoad(ctx, "s", "a", load("5")); v != "5" {
		t.Fatalf("LRU kept the oldest entry: %v", v)
	}
	now = now.Add(31 * time.Second)
	if v, _ := c.GetOrLoad(ctx, "s", "a", load("6")); v != "6" {
		t.Fatalf("expired entry served: %v", v)
	}
	c.Invalidate("s", "a")
	if v, _ := c.GetOrLoad(ctx, "s", "a", load("7")); v != "7" {
		t.Fatalf("invalidated entry served: %v", v)
	}
	if _, err := c.GetOrLoad(ctx, "s", "e", func(context.Context) (any, error) { return nil, errors.New("x") }); err == nil {
		t.Fatal("error swallowed")
	}

	off := NewTTLCache(0, 10)
	n := 0
	for range 3 {
		_, _ = off.GetOrLoad(ctx, "s", "a", func(context.Context) (any, error) { n++; return n, nil })
	}
	if n != 3 {
		t.Fatalf("disabled cache loaded %d times, want 3", n)
	}
}

func TestTTLCacheCoalescesMisses(t *testing.T) {
	c := NewTTLCache(30, 0)
	var loads atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, _ = c.GetOrLoad(context.Background(), "s", "k", func(context.Context) (any, error) {
				loads.Add(1)
				<-release
				return 1, nil
			})
		})
	}
	for loads.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if n := loads.Load(); n != 1 {
		t.Fatalf("%d loads, want 1", n)
	}
}

func TestInfoCacheDropsEmpty(t *testing.T) {
	ic := &InfoCache{c: NewTTLCache(30, 0)}
	ctx := context.Background()
	n := 0
	load := func(context.Context) (any, error) { n++; return nil, nil }
	empty := func(v any) bool { return v == nil }
	_, _ = ic.GetOrLoad(ctx, "b", InfoProfile, load, empty)
	_, _ = ic.GetOrLoad(ctx, "b", InfoProfile, load, empty)
	if n != 2 {
		t.Fatalf("a missing bank was cached: %d loads", n)
	}
}
