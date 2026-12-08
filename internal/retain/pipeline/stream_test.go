package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

type writeLog struct {
	mu      sync.Mutex
	batches [][]int
	last    []bool
}

func (w *writeLog) write(_ context.Context, items []extracted, isLast bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var idx []int
	for _, it := range items {
		idx = append(idx, it.globalIdx)
	}
	w.batches = append(w.batches, idx)
	w.last = append(w.last, isLast)
	return nil
}

func oneFact(text string) embed.Extraction {
	return embed.Extraction{FactBatch: embed.FactBatch{
		Facts:      []extract.ExtractedFact{{FactText: text}},
		Embeddings: [][]float32{make([]float32, 4)},
	}}
}

// Chunks that finish in reverse order are still written in chunk order.
func TestStreamRunWritesInChunkOrder(t *testing.T) {
	for _, tc := range []struct {
		n, size int
		batches [][]int
		last    []bool
	}{
		{5, 2, [][]int{{0, 1}, {2, 3}, {4}}, []bool{false, false, true}},
		{4, 2, [][]int{{0, 1}, {2, 3}}, []bool{false, false}},
		{3, 0, [][]int{{0}, {1}, {2}}, []bool{false, false, false}},
		{3, 100, [][]int{{0, 1, 2}}, []bool{true}},
	} {
		t.Run(fmt.Sprintf("n%d-size%d", tc.n, tc.size), func(t *testing.T) {
			w := &writeLog{}
			r := &streamRun{batchSize: tc.size, budget: newMemoryBudget(0), aborted: func() bool { return false }, write: w.write,
				extract: func(ctx context.Context, i int) (extracted, error) {
					time.Sleep(time.Duration(tc.n-i) * 3 * time.Millisecond)
					return extracted{globalIdx: i, ext: oneFact("f")}, nil
				}}
			if err := r.run(context.Background(), tc.n); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(w.batches, tc.batches) || !reflect.DeepEqual(w.last, tc.last) {
				t.Fatalf("batches %v last %v, want %v %v", w.batches, w.last, tc.batches, tc.last)
			}
		})
	}
}

// After a chunk fails nothing more is written, the batches written before it stay, and the
// chunk's error is returned.
func TestStreamRunStopsWritingAfterAFailedChunk(t *testing.T) {
	boom := errors.New("boom")
	w := &writeLog{}
	firstWritten := make(chan struct{})
	r := &streamRun{batchSize: 2, fanOut: 1, budget: newMemoryBudget(0), aborted: func() bool { return false },
		write: func(ctx context.Context, items []extracted, isLast bool) error {
			err := w.write(ctx, items, isLast)
			close(firstWritten)
			return err
		},
		extract: func(ctx context.Context, i int) (extracted, error) {
			switch i {
			case 2:
				<-firstWritten
			case 3:
				return extracted{}, boom
			}
			return extracted{globalIdx: i, ext: oneFact("f")}, nil
		}}
	if err := r.run(context.Background(), 6); !errors.Is(err, boom) {
		t.Fatalf("err %v, want boom", err)
	}
	if want := [][]int{{0, 1}}; !reflect.DeepEqual(w.batches, want) {
		t.Fatalf("batches %v, want %v", w.batches, want)
	}
}

// With fanOut 1 the extractions run one at a time in chunk order.
func TestStreamRunFanOutOneIsSequential(t *testing.T) {
	var mu sync.Mutex
	var order []int
	running := 0
	r := &streamRun{batchSize: 2, fanOut: 1, budget: newMemoryBudget(0), aborted: func() bool { return false },
		write: (&writeLog{}).write,
		extract: func(ctx context.Context, i int) (extracted, error) {
			mu.Lock()
			running++
			if running > 1 {
				mu.Unlock()
				return extracted{}, errors.New("two extractions at once")
			}
			order = append(order, i)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			running--
			mu.Unlock()
			return extracted{globalIdx: i, ext: oneFact("f")}, nil
		}}
	if err := r.run(context.Background(), 6); err != nil {
		t.Fatal(err)
	}
	if want := []int{0, 1, 2, 3, 4, 5}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
}

// With fanOut 1 no extraction starts after a failed one.
func TestStreamRunFanOutOneStopsAtTheFailure(t *testing.T) {
	for range 50 {
		var mu sync.Mutex
		var calls []int
		r := &streamRun{batchSize: 2, fanOut: 1, budget: newMemoryBudget(0), aborted: func() bool { return false },
			write: (&writeLog{}).write,
			extract: func(ctx context.Context, i int) (extracted, error) {
				mu.Lock()
				calls = append(calls, i)
				mu.Unlock()
				if i == 1 {
					return extracted{}, errors.New("boom")
				}
				return extracted{globalIdx: i, ext: oneFact("f")}, nil
			}}
		if err := r.run(context.Background(), 5); err == nil {
			t.Fatal("no error")
		}
		if want := []int{0, 1}; !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls %v, want %v", calls, want)
		}
	}
}

// A pipeline abort set by a write discards every later batch without error.
func TestStreamRunAbortDiscards(t *testing.T) {
	aborted := false
	w := &writeLog{}
	r := &streamRun{batchSize: 1, budget: newMemoryBudget(0), aborted: func() bool { return aborted },
		write: func(ctx context.Context, items []extracted, isLast bool) error {
			aborted = true
			return w.write(ctx, items, isLast)
		},
		extract: func(ctx context.Context, i int) (extracted, error) {
			return extracted{globalIdx: i, ext: oneFact("f")}, nil
		}}
	if err := r.run(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	if want := [][]int{{0}}; !reflect.DeepEqual(w.batches, want) {
		t.Fatalf("batches %v, want %v", w.batches, want)
	}
}

// A write error stops the producer and is returned.
func TestStreamRunWriteError(t *testing.T) {
	boom := errors.New("write failed")
	r := &streamRun{batchSize: 1, budget: newMemoryBudget(0), aborted: func() bool { return false },
		write: func(context.Context, []extracted, bool) error { return boom },
		extract: func(ctx context.Context, i int) (extracted, error) {
			return extracted{globalIdx: i, ext: oneFact("f")}, nil
		}}
	if err := r.run(context.Background(), 50); !errors.Is(err, boom) {
		t.Fatalf("err %v, want write failed", err)
	}
}

// A small budget flushes early (half the budget) and when the producer waits for room, and never
// deadlocks however the chunk sizes fall.
func TestStreamRunMemoryBudget(t *testing.T) {
	one := estimateChunkBytes(oneFact("f"))
	for _, tc := range []struct {
		name    string
		limit   int64
		batches [][]int
	}{
		{"half-budget", 2 * one, [][]int{{0}, {1}, {2}, {3}}},
		{"two-per-half", 4 * one, [][]int{{0, 1}, {2, 3}}},
		{"oversized-chunks", one / 2, [][]int{{0}, {1}, {2}, {3}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeLog{}
			r := &streamRun{batchSize: 3, budget: newMemoryBudget(tc.limit), aborted: func() bool { return false }, write: w.write,
				extract: func(ctx context.Context, i int) (extracted, error) {
					return extracted{globalIdx: i, ext: oneFact("f")}, nil
				}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := r.run(ctx, 4); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(w.batches, tc.batches) {
				t.Fatalf("batches %v, want %v", w.batches, tc.batches)
			}
		})
	}
}

func TestMemoryBudgetReserve(t *testing.T) {
	b := newMemoryBudget(100)
	ctx := context.Background()
	if err := b.reserve(ctx, 250); err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() { got <- b.reserve(ctx, 10) }()
	select {
	case <-b.producerWaiting():
	case <-time.After(5 * time.Second):
		t.Fatal("waiting reservation not signalled")
	}
	b.release(250)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.producerWaiting():
		t.Fatal("producer still signalled as waiting")
	default:
	}
	cctx, cancel := context.WithCancel(ctx)
	go func() { got <- b.reserve(cctx, 95) }()
	<-b.producerWaiting()
	cancel()
	if err := <-got; !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	if b.shouldFlush(49) || !b.shouldFlush(50) || newMemoryBudget(0).shouldFlush(1<<40) {
		t.Fatal("shouldFlush")
	}
}

func TestEstimateChunkBytes(t *testing.T) {
	ext := embed.Extraction{
		FactBatch: embed.FactBatch{
			Facts:      []extract.ExtractedFact{{FactText: "Ёлка", Context: "ctx"}, {FactText: "b"}},
			Embeddings: [][]float32{make([]float32, 3), make([]float32, 2)},
		},
		Chunks: []extract.ChunkMetadata{{ChunkText: "chunk"}},
	}
	facts := (512 + 49 + 4 + 49 + 3) + (512 + 49 + 1 + 49)
	want := int64(2*facts + 4*5 + 49 + 5)
	if got := estimateChunkBytes(ext); got != want {
		t.Fatalf("got %d, want %d", got, want)
	}
}
