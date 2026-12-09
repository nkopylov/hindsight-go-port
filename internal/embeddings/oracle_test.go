//go:build oracle

package embeddings

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

var truncPieces = []string{
	"a", "Z", " ", "  ", "0", "123456", "x y", "ü", "Привет", "東京", "🧠", "👨‍👩‍👧", "\n", "\r\n", "\t",
	"'s", "'LL", "...", "—", "é", " ", "　", "مرحبا", "<|endoftext|>", "ﬁ", "ß", "İ",
	"Anna started at Siemens in Munich. ", "Вчера Маша записалась к стоматологу. ",
}

func genTruncText(r *rand.Rand) string {
	var b strings.Builder
	n := r.IntN(40)
	if r.IntN(5) == 0 {
		n = 200 + r.IntN(400)
	}
	for range n {
		b.WriteString(truncPieces[r.IntN(len(truncPieces))])
	}
	return b.String()
}

type truncResult struct {
	Encoding *string  `json:"encoding"`
	Texts    []string `json:"texts"`
}

// The input-token cap (encoding chosen by model, prefix charged to the budget, budget clamped at
// 0) equals the reference's _truncate_inputs on an OpenAIEmbeddings backend.
func TestOracleTruncateInputs(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	r := oracletest.Rand(t)
	models := []string{"text-embedding-3-small", "text-embedding-3-large", "text-embedding-ada-002", "openai/text-embedding-3-small", "m"}
	prefixes := []string{"", "", "query: ", "passage: ", "Represent this sentence for searching relevant passages: ", "🧠 "}
	var cases []oracletest.Case
	for range oracletest.N() {
		texts := make([]string, 1+r.IntN(4))
		for i := range texts {
			texts[i] = genTruncText(r)
		}
		model := models[r.IntN(len(models))]
		enc := []string{"o200k_base", "cl100k_base"}[r.IntN(2)]
		qp, pp := prefixes[r.IntN(len(prefixes))], prefixes[r.IntN(len(prefixes))]
		inputType := []InputType{Document, Query}[r.IntN(2)]
		budget := []int{0, 1, 3, 8, 20, 64, 200, 8192}[r.IntN(8)]
		args := map[string]any{"texts": texts, "max_input_tokens": budget, "model": model, "tokenizer_encoding": enc,
			"query_prefix": qp, "passage_prefix": pp, "input_type": string(inputType)}
		cases = append(cases, oracletest.Case{Fn: "embeddings.truncate_inputs", Args: args, Want: func() any {
			cfg, err := config.Load([]string{"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openai", "HINDSIGHT_API_LLM_API_KEY=k",
				"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL=" + model, "HINDSIGHT_API_TOKENIZER_ENCODING=" + enc})
			if err != nil {
				t.Fatal(err)
			}
			c, err := FromConfig(&cfg.Static, nil)
			if err != nil {
				t.Fatal(err)
			}
			c.QueryPrefix, c.PassagePrefix, c.MaxInputTokens = qp, pp, &budget
			var name *string
			if c.Encoding.Name() == "cl100k_base" && model != "m" && model != "openai/text-embedding-3-small" {
				s := "cl100k_base"
				name = &s
			}
			return truncResult{Encoding: name, Texts: c.truncate(texts, inputType)}
		}})
	}
	oracletest.Run(t, pool, cases)
}
