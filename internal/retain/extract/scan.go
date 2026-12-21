package extract

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const scanAskAttempts = 5

// scanAsker is a split or relate call with a typed reply and the tokens it spent.
type scanAsker struct {
	llm       Caller
	maxTokens int
	mu        sync.Mutex
	usage     llm.TokenUsage
}

func (a *scanAsker) call(ctx context.Context, prompt string, format scan.Format) ([]int, error) {
	maxTokens := a.maxTokens
	r, err := a.llm.Call(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: prompt}},
		ResponseFormat: format, Scope: format.Scope, MaxCompletionTokens: &maxTokens})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.usage = a.usage.Add(r.Usage)
	a.mu.Unlock()
	if turns, ok := r.Content.([]int); ok {
		return turns, nil
	}
	v, err := format.Validate(r.Content)
	if err != nil {
		return nil, err
	}
	return v.([]int), nil
}

// ask asks again when a reply misses the schema; the last attempt's error fails the retain.
func (a *scanAsker) ask(ctx context.Context, prompt string, format scan.Format) ([]int, error) {
	for attempt := 1; attempt < scanAskAttempts; attempt++ {
		turns, err := a.call(ctx, prompt, format)
		var ve *pyerrors.ValidationError
		if !errors.As(err, &ve) {
			return turns, err
		}
		slog.WarnContext(ctx, fmt.Sprintf("[SCAN] %s attempt %d: reply did not match %s: %s", format.Scope, attempt,
			format.FormatName(), err.Error()))
	}
	return a.call(ctx, prompt, format)
}

// fromContentsScan cuts each conversation into whole pieces and extracts each piece as one chunk;
// other text is extracted as fixed chunking would. A piece's only context is the earlier turns an
// append goes back to (EarlierText). Facts and chunks map back to their content, which the
// pipeline stored as one chunk.
func (x *Extractor) fromContentsScan(ctx context.Context, contents []Content) (Result, error) {
	a := &scanAsker{llm: x.LLM, maxTokens: x.Settings.MaxCompletionTokens}
	split := make([][]string, len(contents))
	related := make([]string, len(contents))
	errs := make([]error, 2*len(contents))
	var wg sync.WaitGroup
	for i, c := range contents {
		wg.Go(func() { split[i], errs[i] = scan.PieceTexts(ctx, c.Content, a.ask) })
		if c.EarlierText != "" {
			wg.Go(func() {
				related[i], errs[len(contents)+i] = scan.RelatedContext(ctx, c.EarlierText, c.Content, a.ask)
			})
		}
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return Result{}, err
		}
	}
	var pieces []Content
	var origin []int
	for i, c := range contents {
		if !scan.IsConversation(c.Content) {
			pieces, origin = append(pieces, c), append(origin, i)
			continue
		}
		for _, text := range split[i] {
			p := c
			p.Content, p.ContextBefore, p.ContextAfter = text, related[i], ""
			p.DocumentChunkIndex, p.DocumentChunkCount = nil, nil
			pieces, origin = append(pieces, p), append(origin, i)
		}
	}
	whole := *x
	pieceCap := scan.PieceCharCap
	whole.Settings.Chunking, whole.Settings.ChunkSize, whole.Settings.StructuredChunkSize = "fixed", pieceCap, &pieceCap
	if slices.ContainsFunc(related, func(s string) bool { return s != "" }) {
		whole.Settings.ChunkContextTokens = max(whole.Settings.ChunkContextTokens, scan.RelatedContextChars)
	}
	res, err := whole.FromContents(ctx, pieces)
	if err != nil {
		return Result{}, err
	}
	counts := make([]int, len(contents))
	for i := range res.Facts {
		f := &res.Facts[i]
		f.ContentIndex = origin[f.ContentIndex]
		f.ChunkIndex = f.ContentIndex
		counts[f.ContentIndex]++
	}
	chunks := make([]ChunkMetadata, len(contents))
	for i, c := range contents {
		chunks[i] = ChunkMetadata{ChunkText: c.Content, FactCount: counts[i], ContentIndex: i, ChunkIndex: i}
	}
	return Result{Facts: res.Facts, Chunks: chunks, Usage: res.Usage.Add(a.usage)}, nil
}
