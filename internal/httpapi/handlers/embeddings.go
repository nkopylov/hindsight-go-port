package handlers

import (
	"context"
	"os"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
)

// llmTrace is the process's llm_requests recorder, shared by every route that calls a model.
func (s *Server) llmTrace() *llmtrace.Recorder {
	if s.trace == nil {
		e := s.d.Engine
		s.trace = llmtrace.NewRecorder(&e.Config.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
		s.drains = append(s.drains, s.trace.FlushOnShutdown)
	}
	return s.trace
}

// embeddings is the process's embeddings client, traced to llmTrace under the call's bank.
func (s *Server) embeddings() (*embeddings.Client, error) {
	if s.d.Embeddings == nil {
		emb, err := embeddings.Open(context.Background(), &s.d.Engine.Config.Static, os.Environ())
		if err != nil {
			return nil, err
		}
		s.d.Embeddings = emb
	}
	emb := s.d.Embeddings
	if emb.Recorder == nil {
		emb.Recorder = llmtrace.Embeddings{R: s.llmTrace()}
		emb.Clock = s.d.Engine.Clock
		emb.BankID = func(ctx context.Context) string {
			if tc := llm.TraceContextFrom(ctx); tc != nil && tc.BankID != nil {
				return *tc.BankID
			}
			return ""
		}
	}
	return emb, nil
}
