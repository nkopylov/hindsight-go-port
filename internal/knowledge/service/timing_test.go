package service

import (
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
)

func TestEmitTiming(t *testing.T) {
	r := metrics.New()
	metrics.SetDefault(r)
	defer metrics.SetDefault(nil)
	ctx, timing := kb.WithTiming(t.Context())
	emitTiming(ctx, opIngest, "kb1", 1, timing)
	kb.RecordCalls(ctx, "file.delete", 0.01, 3)
	kb.Record(ctx, "file.delete", 0.01)
	emitTiming(ctx, opIngest, "kb1", 1, timing)
	emitTiming(ctx, opSearch, "kb1", 0, timing)
	text, err := r.Render()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`hindsight_knowledge_ingest_phase_calls_total{%,phase="file.delete",store="PostgresKnowledgeStore"} 4`,
		`hindsight_knowledge_ingest_phase_duration_seconds_count{%,phase="file.delete",store="PostgresKnowledgeStore"} 1`,
		`hindsight_knowledge_search_phase_duration_seconds_count{%,phase="file.delete",store="PostgresKnowledgeStore"} 1`,
	} {
		name, labels, _ := strings.Cut(want, "%")
		found := false
		for line := range strings.Lines(string(text)) {
			found = found || strings.HasPrefix(line, name) && strings.HasSuffix(strings.TrimSpace(line), labels)
		}
		if !found {
			t.Errorf("no %s", want)
		}
	}
}
