package localmodel

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/nn"
)

// CrossEncoder is a ModernBERT classifier with one label (hindsight-ai/hs-rerank-1): the relevance
// of a document to a query as a raw logit.
type CrossEncoder struct {
	tok            *tokenizer
	d, hidden      int
	maxTokens      int
	heads          int
	eps            float32
	words          nn.Tensor
	cos, sin       []float32 // maxTokens × half a head
	embG, finalG   []float32
	layers         []modernLayer
	head, classify matrix
	headG          []float32
}

type modernLayer struct {
	attnG, mlpG      []float32 // attnG is nil in the first layer
	qkv, o, up, down matrix
	window           int
}

type modernConfig struct {
	ModelType     string            `json:"model_type"`
	Architectures []string          `json:"architectures"`
	AttentionBias bool              `json:"attention_bias"`
	MLPBias       bool              `json:"mlp_bias"`
	NormBias      bool              `json:"norm_bias"`
	ClassBias     bool              `json:"classifier_bias"`
	ClassAct      string            `json:"classifier_activation"`
	Pooling       string            `json:"classifier_pooling"`
	HiddenAct     string            `json:"hidden_activation"`
	HiddenSize    int               `json:"hidden_size"`
	Intermediate  int               `json:"intermediate_size"`
	LayerTypes    []string          `json:"layer_types"`
	Local         int               `json:"local_attention"`
	MaxPositions  int               `json:"max_position_embeddings"`
	NormEps       float64           `json:"norm_eps"`
	Heads         int               `json:"num_attention_heads"`
	Layers        int               `json:"num_hidden_layers"`
	Labels        map[string]string `json:"id2label"`
	Vocab         int               `json:"vocab_size"`
	Rope          map[string]struct {
		Theta float64 `json:"rope_theta"`
		Type  string  `json:"rope_type"`
	} `json:"rope_parameters"`
}

func parseModernConfig(raw []byte) (modernConfig, error) {
	var c modernConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("config.json: %w", err)
	}
	if c.ModelType != "modernbert" || !slices.Equal(c.Architectures, []string{"ModernBertForSequenceClassification"}) {
		return c, unsupported("model type %q, %v", c.ModelType, c.Architectures)
	}
	full, sliding := c.Rope["full_attention"], c.Rope["sliding_attention"]
	if c.AttentionBias || c.MLPBias || c.NormBias || c.ClassBias || c.Pooling != "cls" || len(c.Labels) != 1 ||
		c.HiddenAct != "gelu_pytorch_tanh" || c.ClassAct != "gelu_pytorch_tanh" || len(c.LayerTypes) != c.Layers ||
		c.Heads < 1 || c.HiddenSize%(2*c.Heads) != 0 || c.HiddenSize%4 != 0 || full != sliding || full.Type != "default" || full.Theta <= 0 {
		return c, unsupported("this variant of ModernBERT")
	}
	return c, nil
}

func loadCrossEncoder(files map[string][]byte) (*CrossEncoder, error) {
	c, err := parseModernConfig(files["config.json"])
	if err != nil {
		return nil, err
	}
	limits := struct {
		MaxSeqLength int `json:"max_seq_length"`
	}{c.MaxPositions}
	if err := json.Unmarshal(files["sentence_bert_config.json"], &limits); err != nil {
		return nil, fmt.Errorf("sentence_bert_config.json: %w", err)
	}
	tok, err := newMetaspaceBPE(files["tokenizer.json"])
	if err != nil {
		return nil, err
	}
	tensors, err := nn.ParseSafetensors(files[weightsFile])
	if err != nil {
		return nil, err
	}
	w := &weights{tensors: tensors}
	d := c.HiddenSize
	m := &CrossEncoder{tok: tok, d: d, hidden: c.Intermediate, maxTokens: min(limits.MaxSeqLength, c.MaxPositions), heads: c.Heads,
		eps:      float32(c.NormEps),
		words:    w.get("model.embeddings.tok_embeddings.weight", c.Vocab, d),
		embG:     w.vector("model.embeddings.norm.weight", d),
		finalG:   w.vector("model.final_norm.weight", d),
		head:     w.linear(d, d, false, "head.dense"),
		headG:    w.vector("head.norm.weight", d),
		classify: w.linear(d, 1, true, "classifier"),
	}
	for i, typ := range c.LayerTypes {
		p := "model.layers." + strconv.Itoa(i) + "."
		l := modernLayer{
			mlpG: w.vector(p+"mlp_norm.weight", d),
			qkv:  w.linear(d, 3*d, false, p+"attn.Wqkv"),
			o:    w.linear(d, d, false, p+"attn.Wo"),
			up:   w.linear(d, 2*c.Intermediate, false, p+"mlp.Wi"),
			down: w.linear(c.Intermediate, d, false, p+"mlp.Wo"),
		}
		if i > 0 {
			l.attnG = w.vector(p+"attn_norm.weight", d)
		}
		switch typ {
		case "sliding_attention":
			l.window = c.Local / 2
		case "full_attention":
		default:
			return nil, unsupported("layer type %q", typ)
		}
		m.layers = append(m.layers, l)
	}
	if err := w.err(); err != nil {
		return nil, err
	}
	m.rotations(c.Rope["full_attention"].Theta)
	return m, nil
}

func (m *CrossEncoder) rotations(theta float64) {
	hd := m.d / m.heads
	half := hd / 2
	m.cos, m.sin = make([]float32, m.maxTokens*half), make([]float32, m.maxTokens*half)
	for e := range half {
		freq := 1 / float32(math.Pow(theta, float64(2*e)/float64(hd)))
		for p := range m.maxTokens {
			s, c := math.Sincos(float64(float32(p) * freq))
			m.cos[p*half+e], m.sin[p*half+e] = float32(c), float32(s)
		}
	}
}

// Predict returns one logit per (query, document) pair. When ctx ends first, the scores of the
// pairs it did not reach are nil and the error is ctx's.
func (m *CrossEncoder) Predict(ctx context.Context, pairs [][2]string) ([]*float64, error) {
	ids := make([][]int32, len(pairs))
	queries := map[string][]int32{}
	for i, p := range pairs {
		q, ok := queries[p[0]]
		if !ok {
			q = m.tok.ids(p[0])
			queries[p[0]] = q
		}
		ids[i] = m.tok.pair(q, m.tok.ids(p[1]), m.maxTokens)
	}
	out := make([]*float64, len(pairs))
	if !eachChunk(ctx, ids, func(first int, chunk [][]int32) {
		for i, s := range m.forward(chunk) {
			out[first+i] = &s
		}
	}) {
		return out, ctx.Err()
	}
	return out, nil
}

func (m *CrossEncoder) forward(chunk [][]int32) []float64 {
	d := m.d
	spans, rows := spansOf(chunk)
	x, y := make([]float32, rows*d), make([]float32, rows*d)
	for k, s := range spans {
		for i, id := range chunk[k] {
			m.words.CopyFloats(x[(s.from+i)*d:(s.from+i+1)*d], int(id)*d)
		}
	}
	norm := func(x, g []float32) {
		for t := range len(x) / d {
			nn.LayerNorm(x[t*d:(t+1)*d], g, nil, m.eps)
		}
	}
	norm(x, m.embG)
	qkv := make([]float32, rows*3*d)
	z, act := make([]float32, rows*2*m.hidden), make([]float32, rows*m.hidden)
	for i := range m.layers {
		l := &m.layers[i]
		copy(y, x)
		if l.attnG != nil {
			norm(y, l.attnG)
		}
		l.qkv.apply(qkv, y, rows)
		m.rotate(qkv, spans)
		attention(y, qkv, spans, d, m.heads, l.window)
		l.o.apply(qkv[:rows*d], y, rows)
		addTo(x, qkv)
		copy(y, x)
		norm(y, l.mlpG)
		l.up.apply(z, y, rows)
		for t := range rows {
			in, gate := z[t*2*m.hidden:(2*t+1)*m.hidden], z[(2*t+1)*m.hidden:(2*t+2)*m.hidden]
			nn.GELUTanh.Apply(in)
			o := act[t*m.hidden : (t+1)*m.hidden]
			for j := range o {
				o[j] = in[j] * gate[j]
			}
		}
		l.down.apply(y, act, rows)
		addTo(x, y)
	}
	out := make([]float64, len(spans))
	for k, s := range spans {
		v := x[s.from*d : (s.from+1)*d]
		norm(v, m.finalG)
		h := make([]float32, d)
		m.head.apply(h, v, 1)
		nn.GELUTanh.Apply(h)
		norm(h, m.headG)
		score := make([]float32, 1)
		m.classify.apply(score, h, 1)
		out[k] = float64(score[0])
	}
	return out
}

// rotate turns the queries and keys by their positions.
func (m *CrossEncoder) rotate(qkv []float32, spans []span) {
	hd := m.d / m.heads
	half := hd / 2
	for _, s := range spans {
		for p := range s.to - s.from {
			cos, sin := m.cos[p*half:(p+1)*half], m.sin[p*half:(p+1)*half]
			row := qkv[(s.from+p)*3*m.d:]
			for h := range 2 * m.heads {
				a, b := row[h*hd:h*hd+half], row[h*hd+half:(h+1)*hd]
				for e, c := range cos {
					u, v := a[e], b[e]
					a[e], b[e] = u*c-v*sin[e], v*c+u*sin[e]
				}
			}
		}
	}
}
