package embeddings

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/localmodel"
)

func localClient(t *testing.T, env ...string) *Client {
	t.Helper()
	cfg, err := config.Load(append([]string{"HINDSIGHT_API_LLM_API_KEY=k"}, env...))
	if err != nil {
		t.Fatal(err)
	}
	c, err := FromConfig(&cfg.Static, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLocalIsTheDefault(t *testing.T) {
	for _, env := range [][]string{nil, {"HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL="}} {
		c := localClient(t, env...)
		c.dim = 384
		if id := c.ModelID(); id != "local:BAAI/bge-small-en-v1.5:384" {
			t.Errorf("%v: model id %s", env, id)
		}
		if c.MaxConcurrent != 4 {
			t.Errorf("%d passes at once", c.MaxConcurrent)
		}
	}
}

func TestLocalEmbeds(t *testing.T) {
	dir := filepath.Join(repoRoot, "testdata", "localmodels", "tiny-bert")
	c := localClient(t, "HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL="+dir, "HINDSIGHT_API_EMBEDDINGS_QUERY_PREFIX=query: ")
	if _, err := c.Embed(t.Context(), []string{"x"}, Query); err == nil {
		t.Error("embedded before Initialize")
	}
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if id := c.ModelID(); id != "local:"+dir+":24" {
		t.Errorf("model id %s", id)
	}
	rows := &teiTraces{}
	c.Recorder = rows
	texts := []string{"Anna moved to Munich.", "", "Marcus drinks coffee."}
	docs, err := c.Embed(t.Context(), texts, Document)
	if err != nil {
		t.Fatal(err)
	}
	queries, err := c.Embed(t.Context(), texts, Query)
	if err != nil {
		t.Fatal(err)
	}
	for i := range texts {
		if !slices.Equal(docs[i], queries[i]) {
			t.Errorf("text %d: the query prefix was used", i)
		}
	}
	row := rows.rows[0].(map[string]any)
	if len(rows.rows) != 2 || row["provider"] != "local" || row["model"] != dir || row["scope"] != "embedding_document" || row["input_tokens"] != 0 {
		t.Errorf("trace rows %v", rows.rows)
	}
}

func TestLocalRefusesOtherArchitectures(t *testing.T) {
	c := localClient(t, "HINDSIGHT_API_EMBEDDINGS_LOCAL_MODEL="+filepath.Join(repoRoot, "testdata", "localmodels", "tiny-modernbert"))
	err := c.Initialize(t.Context())
	if !errors.As(err, new(*config.UnsupportedError)) || !strings.Contains(err.Error(), "HINDSIGHT_API_EMBEDDINGS_PROVIDER=tei") ||
		!strings.Contains(err.Error(), localmodel.DefaultEmbedder) {
		t.Errorf("error %v", err)
	}
}
