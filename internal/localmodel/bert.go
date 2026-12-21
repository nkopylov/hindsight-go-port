package localmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/nn"
)

// Embedder is a BERT sentence-embedding model (BAAI/bge-small-en-v1.5 and its siblings): the
// normalized vector of the first token.
type Embedder struct {
	Dim int

	tok       *tokenizer
	maxTokens int
	heads     int
	eps       float32
	words     nn.Tensor
	positions []float32 // with the first token type added
	normG     []float32
	normB     []float32
	layers    []bertLayer
}

type bertLayer struct {
	qkv, o, up, down matrix
	attnG, attnB     []float32
	outG, outB       []float32
}

type bertConfig struct {
	ModelType    string  `json:"model_type"`
	HiddenAct    string  `json:"hidden_act"`
	HiddenSize   int     `json:"hidden_size"`
	Intermediate int     `json:"intermediate_size"`
	LayerNormEps float64 `json:"layer_norm_eps"`
	MaxPositions int     `json:"max_position_embeddings"`
	Heads        int     `json:"num_attention_heads"`
	Layers       int     `json:"num_hidden_layers"`
	PositionType string  `json:"position_embedding_type"`
	TypeVocab    int     `json:"type_vocab_size"`
	Vocab        int     `json:"vocab_size"`
}

func parseBertConfig(raw []byte) (bertConfig, error) {
	c := bertConfig{PositionType: "absolute"}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	if c.ModelType != "bert" {
		return c, unsupported("model type %q", c.ModelType)
	}
	if c.HiddenAct != "gelu" || c.PositionType != "absolute" || c.Layers < 1 || c.Heads < 1 || c.HiddenSize%c.Heads != 0 || c.HiddenSize%4 != 0 {
		return c, unsupported("this variant of BERT")
	}
	return c, nil
}

func loadEmbedder(files map[string][]byte) (*Embedder, error) {
	c, err := parseBertConfig(files["config.json"])
	if err != nil {
		return nil, err
	}
	if err := checkSentenceModules(files); err != nil {
		return nil, err
	}
	limits := struct {
		MaxSeqLength int `json:"max_seq_length"`
	}{c.MaxPositions}
	if err := json.Unmarshal(files["sentence_bert_config.json"], &limits); err != nil {
		return nil, fmt.Errorf("sentence_bert_config.json: %w", err)
	}
	tok, err := newWordPiece(files["tokenizer.json"])
	if err != nil {
		return nil, err
	}
	tensors, err := nn.ParseSafetensors(files[weightsFile])
	if err != nil {
		return nil, err
	}
	w := &weights{tensors: tensors}
	d := c.HiddenSize
	m := &Embedder{Dim: d, tok: tok, maxTokens: min(limits.MaxSeqLength, c.MaxPositions), heads: c.Heads, eps: float32(c.LayerNormEps),
		words:     w.get("embeddings.word_embeddings.weight", c.Vocab, d),
		positions: w.get("embeddings.position_embeddings.weight", c.MaxPositions, d).Floats(),
		normG:     w.vector("embeddings.LayerNorm.weight", d), normB: w.vector("embeddings.LayerNorm.bias", d),
	}
	types := w.get("embeddings.token_type_embeddings.weight", c.TypeVocab, d).Floats()
	for i := range m.positions {
		m.positions[i] += types[i%d]
	}
	for i := range c.Layers {
		p := "encoder.layer." + strconv.Itoa(i) + "."
		m.layers = append(m.layers, bertLayer{
			qkv:   w.linear(d, d, true, p+"attention.self.query", p+"attention.self.key", p+"attention.self.value"),
			o:     w.linear(d, d, true, p+"attention.output.dense"),
			up:    w.linear(d, c.Intermediate, true, p+"intermediate.dense"),
			down:  w.linear(c.Intermediate, d, true, p+"output.dense"),
			attnG: w.vector(p+"attention.output.LayerNorm.weight", d), attnB: w.vector(p+"attention.output.LayerNorm.bias", d),
			outG: w.vector(p+"output.LayerNorm.weight", d), outB: w.vector(p+"output.LayerNorm.bias", d),
		})
	}
	if err := w.err(); err != nil {
		return nil, err
	}
	return m, nil
}

// checkSentenceModules accepts the pipeline Transformer, first-token pooling, normalization.
func checkSentenceModules(files map[string][]byte) error {
	var modules []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(files["modules.json"], &modules); err != nil {
		return fmt.Errorf("modules.json: %w", err)
	}
	want := []string{"sentence_transformers.models.Transformer", "sentence_transformers.models.Pooling", "sentence_transformers.models.Normalize"}
	ok := len(modules) == len(want)
	for i := range min(len(modules), len(want)) {
		ok = ok && modules[i].Type == want[i]
	}
	if !ok || !sameJSON(files["1_Pooling/config.json"], `{"pooling_mode_cls_token":true,"pooling_mode_mean_tokens":false,`+
		`"pooling_mode_max_tokens":false,"pooling_mode_mean_sqrt_len_tokens":false}`) {
		return unsupported("an embedding model without first-token pooling and normalization")
	}
	return nil
}

// Embed returns one vector per text.
func (m *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	ids := make([][]int32, len(texts))
	for i, s := range texts {
		ids[i] = m.tok.single(s, m.maxTokens)
	}
	out := make([][]float32, len(texts))
	if !eachChunk(ctx, ids, func(first int, chunk [][]int32) { copy(out[first:], m.forward(chunk)) }) {
		return nil, ctx.Err()
	}
	return out, nil
}

func (m *Embedder) forward(chunk [][]int32) [][]float32 {
	d := m.Dim
	spans, rows := spansOf(chunk)
	x := make([]float32, rows*d)
	for k, s := range spans {
		for i, id := range chunk[k] {
			r := x[(s.from+i)*d : (s.from+i+1)*d]
			m.words.CopyFloats(r, int(id)*d)
			addTo(r, m.positions[i*d:])
		}
	}
	norm := func(g, b []float32) {
		for t := range rows {
			nn.LayerNorm(x[t*d:(t+1)*d], g, b, m.eps)
		}
	}
	norm(m.normG, m.normB)
	qkv, y := make([]float32, rows*3*d), make([]float32, rows*d)
	z := make([]float32, rows*m.layers[0].up.w.N)
	for i := range m.layers {
		l := &m.layers[i]
		l.qkv.apply(qkv, x, rows)
		attention(y, qkv, spans, d, m.heads, 0)
		l.o.apply(qkv[:rows*d], y, rows)
		addTo(x, qkv)
		norm(l.attnG, l.attnB)
		l.up.apply(z, x, rows)
		nn.GELU.Apply(z)
		l.down.apply(y, z, rows)
		addTo(x, y)
		norm(l.outG, l.outB)
	}
	out := make([][]float32, len(spans))
	for k, s := range spans {
		v := x[s.from*d : (s.from+1)*d]
		var sum float64
		for _, f := range v {
			sum += float64(f) * float64(f)
		}
		n := float32(max(math.Sqrt(sum), 1e-12))
		o := make([]float32, d)
		for i, f := range v {
			o[i] = f / n
		}
		out[k] = o
	}
	return out
}
