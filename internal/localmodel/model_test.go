package localmodel

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const testdata = "../../testdata/localmodels"

// golden is what tools/localmodels/golden.py wrote.
type golden struct {
	Texts       []string    `json:"texts"`
	EmbedderIDs [][]int32   `json:"embedder_ids"`
	RerankerIDs [][]int32   `json:"reranker_ids"`
	Vectors     []string    `json:"vectors"`
	Pairs       [][2]string `json:"pairs"`
	Scores      []float64   `json:"scores"`
}

func readGolden(t *testing.T, name string) (g golden) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(testdata, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestTinyModels(t *testing.T) {
	checkGolden(t, "tiny.json", filepath.Join(testdata, "tiny-bert"), filepath.Join(testdata, "tiny-modernbert"))
}

// The default models themselves: HS_LOCAL_MODELS=1 downloads them unless the cache has them.
func TestDefaultModels(t *testing.T) {
	if os.Getenv("HS_LOCAL_MODELS") != "1" {
		t.Skip("HS_LOCAL_MODELS=1 is not set")
	}
	checkGolden(t, "models.json", DefaultEmbedder, DefaultCrossEncoder)
}

func checkGolden(t *testing.T, file, embedder, reranker string) {
	g := readGolden(t, file)
	ctx := t.Context()
	e, err := LoadEmbedder(ctx, embedder)
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadCrossEncoder(ctx, reranker)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range g.Texts {
		if got := e.tok.ids(s); !slices.Equal(got, g.EmbedderIDs[i]) {
			t.Errorf("embedder tokens of %.60q:\n got %v\nwant %v", s, got, g.EmbedderIDs[i])
		}
		if got := c.tok.ids(s); !slices.Equal(got, g.RerankerIDs[i]) {
			t.Errorf("reranker tokens of %.60q:\n got %v\nwant %v", s, got, g.RerankerIDs[i])
		}
	}
	vecs, err := e.Embed(ctx, g.Texts)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range vecs {
		want, err := base64.StdEncoding.DecodeString(g.Vectors[i])
		if err != nil || len(want) != 4*len(v) || len(v) != e.Dim {
			t.Fatalf("vector %d: %d numbers, want %d, %v", i, len(v), len(want)/4, err)
		}
		for j, f := range v {
			w := math.Float32frombits(binary.LittleEndian.Uint32(want[4*j:]))
			if math.Abs(float64(f-w)) > 2e-6 {
				t.Errorf("vector of %.60q: number %d is %v, want %v", g.Texts[i], j, f, w)
				break
			}
		}
	}
	scores, err := c.Predict(ctx, g.Pairs)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range scores {
		if math.Abs(*s-g.Scores[i]) > 5e-5 {
			t.Errorf("score of (%.40q, %.60q) is %v, want %v", g.Pairs[i][0], g.Pairs[i][1], *s, g.Scores[i])
		}
	}
}

func TestPredictStopsWithContext(t *testing.T) {
	c, err := LoadCrossEncoder(t.Context(), filepath.Join(testdata, "tiny-modernbert"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	scores, err := c.Predict(ctx, [][2]string{{"a", "b"}, {"a", "c"}})
	if !errors.Is(err, context.Canceled) || len(scores) != 2 || scores[0] != nil || scores[1] != nil {
		t.Errorf("scores %v, error %v", scores, err)
	}
}

func TestLoadIsShared(t *testing.T) {
	dir := filepath.Join(testdata, "tiny-bert")
	a, err := LoadEmbedder(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := LoadEmbedder(t.Context(), dir); err != nil || a != b {
		t.Errorf("a second model was loaded, %v", err)
	}
}

func TestUnsupportedModels(t *testing.T) {
	for name, change := range map[string]struct{ file, content string }{
		"architecture": {"config.json", `{"model_type":"xlm-roberta"}`},
		"activation":   {"config.json", `{"model_type":"bert","hidden_act":"relu","hidden_size":24,"num_attention_heads":2,"num_hidden_layers":2}`},
		"mean pooling": {"1_Pooling/config.json", `{"pooling_mode_cls_token":false,"pooling_mode_mean_tokens":true}`},
		"tokenizer":    {"tokenizer.json", `{"added_tokens":[],"model":{"type":"Unigram"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.CopyFS(dir, os.DirFS(filepath.Join(testdata, "tiny-bert"))); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, change.file), []byte(change.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadEmbedder(t.Context(), dir)
			if !errors.As(err, new(*UnsupportedError)) {
				t.Errorf("error %v", err)
			}
		})
	}
	if _, err := LoadCrossEncoder(t.Context(), filepath.Join(testdata, "tiny-bert")); !errors.As(err, new(*UnsupportedError)) {
		t.Errorf("BERT as a reranker: %v", err)
	}
}

func TestDamagedWeights(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(testdata, "tiny-bert"))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, weightsFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)-100], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEmbedder(t.Context(), dir); err == nil {
		t.Error("a cut file was accepted")
	}
	nan := binary.LittleEndian.AppendUint32(nil, math.Float32bits(float32(math.NaN())))
	copy(raw[len(raw)-4:], nan)
	other := t.TempDir()
	if err := os.CopyFS(other, os.DirFS(filepath.Join(testdata, "tiny-bert"))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, weightsFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEmbedder(t.Context(), other); !errors.Is(err, errNotFinite) {
		t.Errorf("not a number in the weights: %v", err)
	}
}
