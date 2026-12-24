package rerank

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/recall"
)

var tinyReranker = filepath.Join("..", "..", "testdata", "localmodels", "tiny-modernbert")

func localReranker(t *testing.T, enabled bool, env ...string) *CrossEncoder {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_API_KEY=k"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	ce, err := FromConfig(&cfg.Static, enabled)
	if err != nil {
		t.Fatal(err)
	}
	return ce
}

func tinyPairs(t *testing.T) (pairs [][2]string, scores []float64) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(tinyReranker), "tiny.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Pairs  [][2]string `json:"pairs"`
		Scores []float64   `json:"scores"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g.Pairs, g.Scores
}

type callRows struct{ rows []llm.ModelCallRecord }

func (r *callRows) RecordModelCall(_ context.Context, c llm.ModelCallRecord) {
	r.rows = append(r.rows, c)
}

func TestLocalIsTheDefault(t *testing.T) {
	ce := localReranker(t, true)
	l, ok := ce.Model.(*Member).Model.(*local)
	if !ok || l.modelName != "hindsight-ai/hs-rerank-1" || l.timeout.Seconds() != 300 || cap(l.slots) != 4 {
		t.Errorf("model %+v", ce.Model.(*Member).Model)
	}
	ce = localReranker(t, false)
	if err := ce.Initialize(t.Context()); err != nil {
		t.Errorf("reranking off: %v", err)
	}
	if _, err := ce.Model.Predict(t.Context(), [][2]string{{"q", "d"}}); err == nil || !strings.Contains(err.Error(), "was not loaded") {
		t.Errorf("reranking off, scored: %v", err)
	}
}

func TestLocalScoresAndTraces(t *testing.T) {
	ce := localReranker(t, true, "HINDSIGHT_API_RERANKER_LOCAL_MODEL="+tinyReranker)
	rows := &callRows{}
	ce.SetRecorder(rows)
	if err := ce.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	pairs, want := tinyPairs(t)
	got, err := ce.Model.Predict(t.Context(), pairs)
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		if math.Abs(got[i]-want[i]) > 5e-5 {
			t.Errorf("score %d is %v, want %v", i, got[i], want[i])
		}
	}
	if len(rows.rows) != 1 || rows.rows[0].Provider != "local" || rows.rows[0].Model != tinyReranker || rows.rows[0].Scope != "rerank" {
		t.Errorf("trace rows %+v", rows.rows)
	}
}

func TestLocalTimeoutKeepsWhatIsScored(t *testing.T) {
	ce := localReranker(t, true, "HINDSIGHT_API_RERANKER_LOCAL_MODEL="+tinyReranker, "HINDSIGHT_API_RERANKER_LOCAL_TIMEOUT=1e-9")
	pairs, _ := tinyPairs(t)
	_, err := ce.Model.Predict(t.Context(), pairs)
	var te *TimeoutError
	if !errors.As(err, &te) || len(te.Scores) != len(pairs) || !strings.Contains(err.Error(), "exhausted its 1e-09s budget after scoring") {
		t.Fatalf("error %v", err)
	}
	res, err := ce.Rerank(t.Context(), "q", []*recall.MergedCandidate{{Retrieval: &recall.RetrievalResult{Text: "a"}}, {Retrieval: &recall.RetrievalResult{Text: "b"}}}, Options{})
	if err != nil || len(res.Results) != 2 || res.Results[0].Candidate.Retrieval.Text != "a" {
		t.Errorf("rerank without scores: %+v, %v", res, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ce.Model.Predict(ctx, pairs); !errors.Is(err, context.Canceled) {
		t.Errorf("a recall that was given up: %v", err)
	}
}

func TestLocalFailoverMember(t *testing.T) {
	ce := localReranker(t, true, "HINDSIGHT_API_RERANKER_LOCAL_MODEL="+t.TempDir(),
		"HINDSIGHT_API_RERANKER_1_PROVIDER=local", "HINDSIGHT_API_RERANKER_1_LOCAL_MODEL="+tinyReranker,
		"HINDSIGHT_API_RERANKER_1_LOCAL_MAX_CONCURRENT=2", "HINDSIGHT_API_RERANKER_1_LOCAL_TIMEOUT=9")
	if err := ce.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	l := ce.Model.(*Failover).Members[1].(*Member).Model.(*local)
	if cap(l.slots) != 2 || l.timeout.Seconds() != 9 {
		t.Errorf("member settings %+v", l)
	}
	if _, err := ce.Model.Predict(t.Context(), [][2]string{{"q", "d"}}); err != nil {
		t.Error(err)
	}
}

func TestLocalRefusesOtherArchitectures(t *testing.T) {
	ce := localReranker(t, true, "HINDSIGHT_API_RERANKER_LOCAL_MODEL="+filepath.Join(filepath.Dir(tinyReranker), "tiny-bert"))
	err := ce.Initialize(t.Context())
	if !errors.As(err, new(*config.UnsupportedError)) || !strings.Contains(err.Error(), "set HINDSIGHT_API_RERANKER_PROVIDER=tei") {
		t.Errorf("error %v", err)
	}
}
