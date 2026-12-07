package llmtrace

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Embeddings writes embedding calls through a Recorder: input {"texts": [...]}, no output.
type Embeddings struct{ R *Recorder }

func (e Embeddings) RecordEmbeddingCall(ctx context.Context, c embeddings.CallRecord) {
	texts := make([]any, len(c.Texts))
	for i, t := range c.Texts {
		texts[i] = t
	}
	input := pyjson.NewOrderedMap()
	input.Set("texts", texts)
	e.R.RecordModelCall(ctx, llm.ModelCallRecord{
		CallRecord: llm.CallRecord{Provider: c.Provider, Model: c.Model, Scope: c.Scope,
			Usage: llm.TokenUsage{InputTokens: int64(c.InputTokens)}, Duration: c.Duration, Err: c.Err},
		InputCount: c.InputCount, StructuredInput: input,
	})
}
