package pipeline

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

// ChunkDiff classifies chunk positions of a new body against the stored chunks.
type ChunkDiff struct {
	Unchanged, Changed, New, Removed []int
}

// ClassifyChunkDiff compares the new chunk hashes (by position, in position order) with the
// stored chunks: same position and hash is unchanged, same position another hash changed, a new
// position new, a stored position the body no longer reaches removed.
func ClassifyChunkDiff(stored []pg.ExistingChunk, newHashes []string) ChunkDiff {
	d := ChunkDiff{Unchanged: []int{}, Changed: []int{}, New: []int{}, Removed: []int{}}
	byIndex := map[int]pg.ExistingChunk{}
	for _, c := range stored {
		byIndex[c.ChunkIndex] = c
	}
	for i, h := range newHashes {
		c, ok := byIndex[i]
		switch {
		case ok && c.ContentHash != nil && *c.ContentHash == h:
			d.Unchanged = append(d.Unchanged, i)
		case ok:
			d.Changed = append(d.Changed, i)
		default:
			d.New = append(d.New, i)
		}
	}
	seen := map[int]bool{}
	for _, c := range stored {
		if c.ChunkIndex >= len(newHashes) && !seen[c.ChunkIndex] {
			seen[c.ChunkIndex] = true
			d.Removed = append(d.Removed, c.ChunkIndex)
		}
	}
	return d
}

// tryDelta is the delta gate: it reads the stored document and returns nil when the call goes on
// to the streaming write. A plan that would rewrite only some chunks, or only the document's
// metadata, is the delta path proper and returns ErrDeltaNotPorted.
func (p *Pipeline) tryDelta(ctx context.Context, req Request, prep *Prep) error {
	c, err := p.Store.Acquire(ctx)
	if err != nil {
		return err
	}
	state, err := p.Store.PG.LoadDocumentChunks(ctx, c.Conn, req.BankID, prep.DocumentID, req.FullDocumentBody != nil)
	c.Release()
	if err != nil {
		return err
	}
	if prep.AppendBaseHash != nil {
		expected := *prep.AppendBaseHash
		if expected == AppendBaseAbsent {
			expected = "__pending__"
		}
		if state.ContentHash != nil && *state.ContentHash != expected {
			return &ConcurrentAppendConflictError{Msg: "Document " + prep.DocumentID +
				" was updated by a concurrent retain between this append's read and its delta plan"}
		}
	}
	if len(state.Chunks) == 0 {
		return nil
	}
	for _, ch := range state.Chunks {
		if ch.ContentHash == nil {
			return nil
		}
	}
	texts := []string{}
	if prep.DeltaFullBody != nil {
		texts = append(texts, *prep.DeltaFullBody)
	} else {
		for _, ct := range prep.Contents {
			texts = append(texts, ct.Content)
		}
	}
	x := req.Settings.Extractor
	var hashes []string
	for _, t := range texts {
		for _, ch := range chunking.ChunkText(t, x.Settings.ChunkSize, chunkOptions(x)) {
			hashes = append(hashes, chunking.ComputeChunkHash(ch))
		}
	}
	d := ClassifyChunkDiff(state.Chunks, hashes)
	if len(d.Unchanged) == 0 {
		if IsStrictAppendOfStoredDocument(state.OriginalText, prep.DeltaFullBody) {
			return ErrDeltaNotPorted
		}
		return nil
	}
	toProcess := len(d.Changed) + len(d.New)
	if toProcess > 0 && req.DocumentBodyHash != nil && state.ContentHash != nil && *state.ContentHash == *req.DocumentBodyHash {
		return nil
	}
	return ErrDeltaNotPorted
}
