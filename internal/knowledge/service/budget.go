package service

import (
	"context"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
)

// Sizes of the original's Python objects: the memory budget is a setting shared with it.
const (
	vectorBytesEstimate        = 25_000
	filePassageVectorsEstimate = 24
	vectorListBytes            = 56
	vectorBytesPerDimension    = 32
	childDocuments             = 100
	bytesPerMegabyte           = 1024 * 1024
	mediaBytesPerContentToken  = 5120
	commitGroupPassages        = 256
	embedRoundPassages         = 16
	earlyCommitPassages        = 2 * embedRoundPassages
	embedRoundsInFlight        = 4
	passageFileConcurrency     = 8
	fileSaveConcurrency        = 16
	documentErrorChars         = 2000
	deleteBatchDocuments       = 500
)

func passageEstimate(d *kb.Draft) int {
	vectors := 1
	if d.Data != nil {
		vectors = filePassageVectorsEstimate
	}
	return len(d.Data) + textChars(d.Text) + vectors*vectorBytesEstimate
}

func passageBytes(d *kb.Draft, vectors [][]float64) int {
	n := len(d.Data) + textChars(d.Text)
	for _, v := range vectors {
		n += vectorListBytes + vectorBytesPerDimension*len(v)
	}
	return n
}

// memoryBudget bounds the bytes of cut but uncommitted passages one batch holds; a limit of 0 turns it off.
// A reservation is admitted whatever its size when everything held is the document being cut.
type memoryBudget struct {
	limit int

	mu     sync.Mutex
	freed  *sync.Cond
	held   int
	peak   int
	failed error
}

func newMemoryBudget(limit int) *memoryBudget {
	b := &memoryBudget{limit: limit}
	b.freed = sync.NewCond(&b.mu)
	return b
}

func (b *memoryBudget) fits(n, own int) bool {
	return b.limit <= 0 || b.held+n <= b.limit || b.held <= own
}

// reserve takes n bytes for a document holding own; makeRoom starts what can free some before it waits.
func (b *memoryBudget) reserve(ctx context.Context, n, own int, makeRoom func() error) error {
	b.mu.Lock()
	fits := b.fits(n, own)
	b.mu.Unlock()
	if !fits {
		if err := makeRoom(); err != nil {
			return err
		}
		if err := b.wait(ctx, n, own); err != nil {
			return err
		}
	}
	b.adjust(n)
	return nil
}

func (b *memoryBudget) wait(ctx context.Context, n, own int) error {
	defer kb.Timed(ctx, "split.wait_memory")()
	stop := context.AfterFunc(ctx, func() { b.fail(ctx.Err()) })
	defer stop()
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.fits(n, own) {
		if b.failed != nil {
			return b.failed
		}
		b.freed.Wait()
	}
	return nil
}

// fail ends the wait for room: what a failed round held will not be committed.
func (b *memoryBudget) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.failed = err
	b.freed.Broadcast()
}

func (b *memoryBudget) adjust(delta int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.held += delta
	b.peak = max(b.peak, b.held)
	if delta < 0 {
		b.freed.Broadcast()
	}
}

// children packs an async ingest's documents, in order, into operations of about budget bytes and at most
// childDocuments documents.
func children(docs []work, budget int) [][]work {
	var out [][]work
	size := int64(0)
	for _, w := range docs {
		if len(out) == 0 || size+w.size > int64(budget) || len(out[len(out)-1]) >= childDocuments {
			out = append(out, nil)
			size = 0
		}
		out[len(out)-1] = append(out[len(out)-1], w)
		size += w.size
	}
	return out
}
