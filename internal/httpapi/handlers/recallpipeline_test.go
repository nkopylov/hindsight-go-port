package handlers

import "testing"

// One HINDSIGHT_API_RECALL_MAX_CONCURRENT limit: HTTP recall, reflect and the MCP tools run on one service.
func TestOneRecallPipeline(t *testing.T) {
	s := newServer(t, "HINDSIGHT_API_LLM_PROVIDER=mock", "HINDSIGHT_API_ENABLE_RERANKING=false",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY=k", "HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=text-embedding-3-small")
	svc, err := s.recallPipeline()
	if err != nil {
		t.Fatal(err)
	}
	rf, err := s.reflectService()
	if err != nil {
		t.Fatal(err)
	}
	if rf.Tools.Recaller != svc {
		t.Error("reflect and MCP recall through a service of their own")
	}
}
