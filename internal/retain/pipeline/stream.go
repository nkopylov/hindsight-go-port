package pipeline

import (
	"context"
	"sync"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/retain/embed"
)

const (
	perFactOverheadBytes   = 512
	perStringOverheadBytes = 49
	embeddingItemBytes     = 4
)

func textBytes(s string) int64 { return perStringOverheadBytes + int64(utf8.RuneCountInString(s)) }

// estimateChunkBytes is what one extracted chunk is taken to hold while it waits to be written:
// its facts twice (processed and as extracted, text, context and the processed embedding) and the
// chunk texts.
func estimateChunkBytes(ext embed.Extraction) int64 {
	var total int64
	for i, f := range ext.Facts {
		total += perFactOverheadBytes + textBytes(f.FactText) + textBytes(f.Context)
		if i < len(ext.Embeddings) {
			total += int64(len(ext.Embeddings[i])) * embeddingItemBytes
		}
	}
	for _, f := range ext.Facts {
		total += perFactOverheadBytes + textBytes(f.FactText) + textBytes(f.Context)
	}
	for _, c := range ext.Chunks {
		total += textBytes(c.ChunkText)
	}
	return total
}

// memoryBudget bounds the bytes of extracted but unwritten chunks one retain holds; a limit <= 0
// disables it. A reservation is admitted whatever its size when nothing is held.
type memoryBudget struct {
	limit int64

	mu      sync.Mutex
	held    int64
	waiters int
	room    chan struct{}
	waiting chan struct{}
}

func newMemoryBudget(limit int64) *memoryBudget {
	return &memoryBudget{limit: limit, room: make(chan struct{}), waiting: make(chan struct{})}
}

func (b *memoryBudget) enabled() bool { return b.limit > 0 }

func (b *memoryBudget) reserve(ctx context.Context, n int64) error {
	if !b.enabled() {
		return nil
	}
	b.mu.Lock()
	if b.held > 0 && b.held+n > b.limit {
		b.waiters++
		if b.waiters == 1 {
			close(b.waiting)
		}
		for b.held > 0 && b.held+n > b.limit {
			room := b.room
			b.mu.Unlock()
			select {
			case <-room:
			case <-ctx.Done():
				b.mu.Lock()
				b.leave()
				b.mu.Unlock()
				return ctx.Err()
			}
			b.mu.Lock()
		}
		b.leave()
	}
	b.held += n
	b.mu.Unlock()
	return nil
}

func (b *memoryBudget) leave() {
	b.waiters--
	if b.waiters == 0 {
		b.waiting = make(chan struct{})
	}
}

func (b *memoryBudget) release(n int64) {
	if !b.enabled() {
		return
	}
	b.mu.Lock()
	b.held = max(0, b.held-n)
	close(b.room)
	b.room = make(chan struct{})
	b.mu.Unlock()
}

// shouldFlush: an open batch past half the budget is written rather than grown.
func (b *memoryBudget) shouldFlush(batchBytes int64) bool {
	return b.enabled() && batchBytes*2 >= b.limit
}

// producerWaiting is closed while a reservation waits for room.
func (b *memoryBudget) producerWaiting() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}

type queued struct {
	item  extracted
	bytes int64
}

// streamRun is the producer/consumer of a streaming retain. The producer extracts the chunks,
// at most fanOut at a time (0: no bound), started in chunk order, and hands them over in chunk
// order after reserving their estimated bytes; the consumer writes batches of batchSize chunks,
// earlier when the open batch outgrows half the budget or the producer waits for room. Once a
// chunk fails, nothing more is written (aborted, likewise, set by a write).
type streamRun struct {
	batchSize int
	fanOut    int
	budget    *memoryBudget
	extract   func(ctx context.Context, i int) (extracted, error)
	aborted   func() bool
	write     func(ctx context.Context, items []extracted, isLast bool) error
}

func (r *streamRun) run(ctx context.Context, n int) error {
	capacity := 2 * r.batchSize
	if capacity <= 0 {
		capacity = max(n, 1)
	}
	queue := make(chan queued, capacity)
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var errMu sync.Mutex
	var prodErr error
	failed := func() error {
		errMu.Lock()
		defer errMu.Unlock()
		return prodErr
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(queue)
		g, ectx := errgroup.WithContext(pctx)
		gctx, stop := context.WithCancel(ectx)
		defer stop()
		var slots chan struct{}
		if r.fanOut > 0 {
			slots = make(chan struct{}, r.fanOut)
		}
		prev := make(chan struct{})
		close(prev)
	launch:
		for i := range n {
			if slots != nil {
				select {
				case slots <- struct{}{}:
				case <-gctx.Done():
					break launch
				}
				if gctx.Err() != nil {
					break
				}
			}
			wait, turn := prev, make(chan struct{})
			prev = turn
			g.Go(func() error {
				it, err := r.extract(gctx, i)
				if err != nil {
					errMu.Lock()
					if prodErr == nil {
						prodErr = err
					}
					errMu.Unlock()
					stop()
				}
				if slots != nil {
					<-slots
				}
				if err != nil {
					return err
				}
				select {
				case <-wait:
				case <-gctx.Done():
					return gctx.Err()
				}
				nb := estimateChunkBytes(it.ext)
				if err := r.budget.reserve(gctx, nb); err != nil {
					return err
				}
				select {
				case queue <- queued{item: it, bytes: nb}:
				case <-gctx.Done():
					r.budget.release(nb)
					return gctx.Err()
				}
				close(turn)
				return nil
			})
		}
		_ = g.Wait()
	}()

	var batch []queued
	var batchBytes int64
	releaseBatch := func() {
		for _, q := range batch {
			r.budget.release(q.bytes)
		}
		batch, batchBytes = nil, 0
	}
	items := func() []extracted {
		out := make([]extracted, len(batch))
		for i, q := range batch {
			out[i] = q.item
		}
		return out
	}
	var werr error
	for werr == nil {
		q, ok, waiting := r.next(queue, len(batch) > 0)
		if !ok {
			if len(batch) > 0 && !r.aborted() && failed() == nil {
				werr = r.write(ctx, items(), true)
			}
			releaseBatch()
			break
		}
		if !waiting {
			batch = append(batch, q)
			batchBytes += q.bytes
		}
		if waiting || len(batch) >= r.batchSize || r.budget.shouldFlush(batchBytes) {
			if r.aborted() || failed() != nil {
				releaseBatch()
				continue
			}
			werr = r.write(ctx, items(), false)
			releaseBatch()
		}
	}
	if werr != nil {
		cancel()
		for range queue {
		}
		<-done
		return werr
	}
	<-done
	return failed()
}

// next is the next handed-over chunk; with an open batch and an empty queue it also returns
// (waiting) as soon as the producer blocks on the budget. ok is false once the producer is done.
func (r *streamRun) next(queue <-chan queued, open bool) (q queued, ok, waiting bool) {
	if open && r.budget.enabled() {
		select {
		case q, ok = <-queue:
			return q, ok, false
		default:
		}
		select {
		case q, ok = <-queue:
			return q, ok, false
		case <-r.budget.producerWaiting():
			select {
			case q, ok = <-queue:
				return q, ok, false
			default:
				return queued{}, true, true
			}
		}
	}
	q, ok = <-queue
	return q, ok, false
}
