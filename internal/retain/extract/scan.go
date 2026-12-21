package extract

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/retain/scan"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

const scanAskAttempts = 5

// scanAsker is the split call with a typed reply and the tokens it spent.
type scanAsker struct {
	llm       Caller
	maxTokens int
	mu        sync.Mutex
	usage     llm.TokenUsage
}

func (a *scanAsker) call(ctx context.Context, prompt string) ([]int, error) {
	maxTokens := a.maxTokens
	r, err := a.llm.Call(ctx, llm.Request{Messages: []llm.Message{{Role: "user", Content: prompt}},
		ResponseFormat: scan.SplitFormat(), Scope: scan.Scope, MaxCompletionTokens: &maxTokens})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.usage = a.usage.Add(r.Usage)
	a.mu.Unlock()
	if starts, ok := r.Content.([]int); ok {
		return starts, nil
	}
	v, err := scan.SplitFormat().Validate(r.Content)
	if err != nil {
		return nil, err
	}
	return v.([]int), nil
}

// ask asks again when a reply misses the schema; the last attempt's error fails the retain.
func (a *scanAsker) ask(ctx context.Context, prompt string) ([]int, error) {
	for attempt := 1; attempt < scanAskAttempts; attempt++ {
		starts, err := a.call(ctx, prompt)
		var ve *pyerrors.ValidationError
		if !errors.As(err, &ve) {
			return starts, err
		}
		slog.WarnContext(ctx, fmt.Sprintf("[SCAN] %s attempt %d: reply did not match Split: %s", scan.Scope, attempt, err.Error()))
	}
	return a.call(ctx, prompt)
}

// fromContentsScan cuts each conversation into whole pieces and extracts each piece as one chunk;
// other text is extracted as fixed chunking would. Facts and chunks map back to their content,
// which the pipeline stored as one chunk.
func (x *Extractor) fromContentsScan(ctx context.Context, contents []Content) (Result, error) {
	a := &scanAsker{llm: x.LLM, maxTokens: x.Settings.MaxCompletionTokens}
	split := make([][]string, len(contents))
	errs := make([]error, len(contents))
	var wg sync.WaitGroup
	for i, c := range contents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			split[i], errs[i] = scan.PieceTexts(ctx, c.Content, a.ask)
		}()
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
			p.Content, p.ContextBefore, p.ContextAfter = text, "", ""
			p.DocumentChunkIndex, p.DocumentChunkCount = nil, nil
			pieces, origin = append(pieces, p), append(origin, i)
		}
	}
	whole := *x
	pieceCap := scan.PieceCharCap
	whole.Settings.Chunking, whole.Settings.ChunkSize, whole.Settings.StructuredChunkSize = "fixed", pieceCap, &pieceCap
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
