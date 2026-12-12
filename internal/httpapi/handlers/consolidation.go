package handlers

import (
	"errors"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation"
	consolidationruntime "github.com/nkopylov/hindsight-go-port/internal/consolidation/runtime"
)

// ConsolidationRunner is a consolidation runner on the server's embeddings client and
// llm_requests recorder.
func (s *Server) ConsolidationRunner() (*consolidation.Runner, error) {
	if s.banks == nil {
		return nil, errors.New("consolidation: no database")
	}
	emb, err := s.embeddings()
	if err != nil {
		return nil, err
	}
	return consolidationruntime.New(s.d.Engine, emb, s.llmTrace(), s.banks)
}
