package handlers

import (
	"context"
	"os"

	"github.com/nkopylov/hindsight-go-port/internal/db/pool"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llmtrace"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
)

// llmTrace is the process's llm_requests recorder, shared by every route that calls a model.
func (s *Server) llmTrace() *llmtrace.Recorder {
	if s.trace == nil {
		e := s.d.Engine
		s.trace = llmtrace.NewRecorder(&e.Config.Static, func() *pool.Pool { return e.Pool }, e.Names, e.Clock)
		e.Decision.SetRecorder(s.trace)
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

// crossEncoder is the process's reranker, traced to llmTrace; its cooldowns and request caps are
// shared by every route that recalls.
func (s *Server) crossEncoder() (*rerank.CrossEncoder, error) {
	if s.reranker == nil {
		ce := s.d.Reranker
		if ce == nil {
			c := s.d.Engine.Config
			var err error
			if ce, err = rerank.ForRecall(&c.Static, c.Bank.EnableReranking, s.d.Engine.Decision.Recall); err != nil {
				return nil, err
			}
		}
		ce.SetRecorder(s.llmTrace())
		s.reranker = ce
	}
	return s.reranker, nil
}
