package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func item(kv ...any) Item {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func TestIsStaleOnFrozenClock(t *testing.T) {
	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clk := clock.NewFixed(start)
	at := func(d time.Duration) *time.Time { u := start.Add(d); return &u }
	cases := []struct {
		name    string
		updated *time.Time
		start   time.Duration
		want    bool
	}{
		{"no document", nil, 0, false},
		{"updated at the start", at(0), 0, false},
		{"updated before the start", at(-time.Microsecond), 0, false},
		{"updated a microsecond after", at(time.Microsecond), 0, true},
		{"updated an hour after", at(time.Hour), 0, true},
		{"start 900ns in, update at 1us: equal as floats", at(time.Microsecond), 900 * time.Nanosecond, false},
		{"start 1us in, update at 2us", at(2 * time.Microsecond), time.Microsecond, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			clk.Set(start.Add(c.start))
			if got := IsStale(c.updated, clk.Now()); got != c.want {
				t.Fatalf("IsStale = %v, want %v", got, c.want)
			}
		})
	}
}

func TestNowInFold(t *testing.T) {
	berlin, err := pyiso.LoadZone("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		utc  time.Time
		tz   pyiso.TZ
		iso  string
		fold int
	}{
		{time.Date(2025, 10, 26, 0, 30, 0, 0, time.UTC), berlin, "2025-10-26T02:30:00+02:00", 0},
		{time.Date(2025, 10, 26, 1, 30, 0, 0, time.UTC), berlin, "2025-10-26T02:30:00+01:00", 1},
		{time.Date(2025, 3, 30, 1, 30, 0, 999, time.UTC), berlin, "2025-03-30T03:30:00+02:00", 0},
		{time.Date(2026, 1, 1, 0, 0, 0, 1500, time.UTC), pyiso.TZ{OffsetUS: -3 * 3600 * 1_000_000}, "2025-12-31T21:00:00.000001-03:00", 0},
	}
	for _, c := range cases {
		z := NowIn(c.utc, c.tz)
		if z.Isoformat() != c.iso || z.Fold != c.fold {
			t.Errorf("NowIn(%v) = %s fold %d, want %s fold %d", c.utc, z.Isoformat(), z.Fold, c.iso, c.fold)
		}
	}
}

func TestSplitGroups(t *testing.T) {
	p := &Pipeline{IDs: ids.New(ids.NewSequence())}
	if g := p.SplitGroups([]Item{item("document_id", "a"), item("document_id", "b")}, "batch"); g != nil {
		t.Fatalf("batch document id must not fan out: %v", g)
	}
	if g := p.SplitGroups([]Item{item("document_id", "a"), item("document_id", "a")}, ""); g != nil {
		t.Fatalf("one document must not fan out: %v", g)
	}
	if g := p.SplitGroups([]Item{item("content", "x"), item("content", "y")}, ""); g != nil {
		t.Fatalf("no ids must not fan out: %v", g)
	}
	seq := ids.New(ids.NewSequence())
	first, second := seq.NewUUID().String(), seq.NewUUID().String()
	g := p.SplitGroups([]Item{item("document_id", "b"), item("content", "x"), item("document_id", "a"),
		item("document_id", "b"), item("document_id", "")}, "")
	got := [][]any{}
	for _, x := range g {
		got = append(got, []any{x.DocumentID, x.Origins})
	}
	want := [][]any{{"b", []int{0, 3}}, {first, []int{1}}, {"a", []int{2}}, {second, []int{4}}}
	if len(got) != len(want) {
		t.Fatalf("groups %v, want %v", got, want)
	}
	for i := range want {
		if got[i][0] != want[i][0] || !slices.Equal(got[i][1].([]int), want[i][1].([]int)) {
			t.Fatalf("group %d = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestMergeGroups(t *testing.T) {
	one, two := 1, 2
	groups := []Group{{DocumentID: "b", Origins: []int{0, 2}}, {DocumentID: "a", Origins: []int{1}}}
	r := MergeGroups(3, groups, []Result{
		{MemoryIDs: [][]string{{"u1", "u2"}}, Usage: llm.TokenUsage{InputTokens: 3}, ProcessedContentTokens: &one},
		{MemoryIDs: [][]string{{"u3"}}, Usage: llm.TokenUsage{InputTokens: 4}, ProcessedContentTokens: &two},
	})
	if !slices.EqualFunc(r.MemoryIDs, [][]string{{"u1", "u2"}, {"u3"}, {}}, slices.Equal) || r.Usage.InputTokens != 7 ||
		r.ProcessedContentTokens == nil || *r.ProcessedContentTokens != 3 {
		t.Fatalf("merged %+v", r)
	}
	r = MergeGroups(1, groups[:1], []Result{{MemoryIDs: [][]string{{"u1"}}}})
	if r.ProcessedContentTokens != nil {
		t.Fatalf("a nil token count must make the total nil: %v", *r.ProcessedContentTokens)
	}
}

func TestRunGroupsRunsEveryGroupAfterAFailure(t *testing.T) {
	boom, later := errors.New("boom"), errors.New("later")
	var ran []int
	results, err := runGroups(context.Background(), 4, 1, func(i int) (Result, error) {
		ran = append(ran, i)
		switch i {
		case 1:
			return Result{}, boom
		case 3:
			return Result{}, later
		}
		return Result{MemoryIDs: [][]string{{fmt.Sprint("u", i)}}}, nil
	})
	if !errors.Is(err, boom) || !slices.Equal(ran, []int{0, 1, 2, 3}) || len(results) != 4 ||
		results[2].MemoryIDs[0][0] != "u2" {
		t.Fatalf("ran %v, err %v, results %+v", ran, err, results)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ran = nil
	_, err = runGroups(ctx, 3, 1, func(i int) (Result, error) {
		ran = append(ran, i)
		cancel()
		return Result{}, boom
	})
	if !errors.Is(err, boom) || !slices.Equal(ran, []int{0}) {
		t.Fatalf("a cancelled context must stop the fan-out: ran %v, err %v", ran, err)
	}
}

func TestRunGroupsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		boom := errors.New("boom")
		var running, most atomic.Int32
		results, err := runGroups(context.Background(), 20, 8, func(i int) (Result, error) {
			now := running.Add(1)
			defer running.Add(-1)
			for m := most.Load(); now > m && !most.CompareAndSwap(m, now); m = most.Load() {
			}
			time.Sleep(time.Duration(20-i) * time.Second)
			if i == 1 {
				return Result{}, boom
			}
			return Result{MemoryIDs: [][]string{{fmt.Sprint("u", i)}}}, nil
		})
		if !errors.Is(err, boom) || most.Load() != 8 {
			t.Errorf("err %v, %d at once", err, most.Load())
		}
		for i, r := range results {
			if i != 1 && r.MemoryIDs[0][0] != fmt.Sprint("u", i) {
				t.Errorf("group %d has the result %v", i, r.MemoryIDs)
			}
		}
	})
}

func TestPyEqual(t *testing.T) {
	berlin, _ := pyiso.LoadZone("Europe/Berlin")
	utcNoon := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 10, Aware: true}}
	berlinNoon := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 12}}.Replace(berlin)
	naive := pyiso.Zoned{DateTime: pyiso.DateTime{Year: 2024, Month: 6, Day: 5, Hour: 10}}
	eq := [][2]any{{int64(1), 1.0}, {true, int64(1)}, {false, 0.0}, {item("a", int64(1), "b", "x"), item("b", "x", "a", 1.0)},
		{[]any{nil, "s"}, []any{nil, "s"}}, {utcNoon, berlinNoon}}
	ne := [][2]any{{int64(1), "1"}, {nil, false}, {[]any{int64(1)}, []any{int64(1), int64(2)}}, {item("a", nil), item("b", nil)},
		{utcNoon, naive}, {"2024-06-05T10:00:00+00:00", utcNoon}}
	for _, c := range eq {
		if !pyEqual(c[0], c[1]) {
			t.Errorf("%v != %v, want ==", c[0], c[1])
		}
	}
	for _, c := range ne {
		if pyEqual(c[0], c[1]) {
			t.Errorf("%v == %v, want !=", c[0], c[1])
		}
	}
}
