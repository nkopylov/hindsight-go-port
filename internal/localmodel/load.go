// Package localmodel runs Hindsight's two default local models inside the process, in Go: the
// embeddings model BAAI/bge-small-en-v1.5 (BERT) and the reranker hindsight-ai/hs-rerank-1
// (ModernBERT). It also finds, checks and downloads their files.
package localmodel

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// The original's default local models.
const (
	DefaultEmbedder     = "BAAI/bge-small-en-v1.5"
	DefaultCrossEncoder = "hindsight-ai/hs-rerank-1"
)

const weightsFile = "model.safetensors"

// config.json comes first: it decides whether the rest is worth downloading.
var (
	embedderFiles     = []string{"config.json", "modules.json", "1_Pooling/config.json", "sentence_bert_config.json", "tokenizer.json", weightsFile}
	crossEncoderFiles = []string{"config.json", "sentence_bert_config.json", "tokenizer.json", weightsFile}
)

// UnsupportedError is a model this package has no code for.
type UnsupportedError struct{ What string }

func (e *UnsupportedError) Error() string { return "not supported: " + e.What }

func unsupported(format string, args ...any) error {
	return &UnsupportedError{fmt.Sprintf(format, args...)}
}

// errNotFinite: the weights compute garbage.
var errNotFinite = errors.New("the startup probe gave a value that is not finite; refusing to serve with this model")

const probe = "hindsight startup probe"

// loaded keeps the models in use: one copy serves the whole process.
var loaded struct {
	sync.Mutex
	embedders     map[string]*Embedder
	crossEncoders map[string]*CrossEncoder
}

// LoadEmbedder loads an embeddings model, a directory or the name of a Hugging Face model, which is
// downloaded when the cache does not have it.
func LoadEmbedder(ctx context.Context, model string) (*Embedder, error) {
	loaded.Lock()
	defer loaded.Unlock()
	if m := loaded.embedders[model]; m != nil {
		return m, nil
	}
	m, err := open(ctx, model, embedderFiles, func(raw []byte) error { _, err := parseBertConfig(raw); return err }, loadEmbedder)
	if err != nil {
		return nil, err
	}
	v, err := m.Embed(ctx, []string{probe})
	if err != nil {
		return nil, err
	}
	for _, f := range v[0] {
		if !finite(float64(f)) {
			return nil, errNotFinite
		}
	}
	if loaded.embedders == nil {
		loaded.embedders = map[string]*Embedder{}
	}
	loaded.embedders[model] = m
	return m, nil
}

// LoadCrossEncoder loads a reranker like LoadEmbedder.
func LoadCrossEncoder(ctx context.Context, model string) (*CrossEncoder, error) {
	loaded.Lock()
	defer loaded.Unlock()
	if m := loaded.crossEncoders[model]; m != nil {
		return m, nil
	}
	m, err := open(ctx, model, crossEncoderFiles, func(raw []byte) error { _, err := parseModernConfig(raw); return err }, loadCrossEncoder)
	if err != nil {
		return nil, err
	}
	s, err := m.Predict(ctx, [][2]string{{probe, probe}})
	if err != nil {
		return nil, err
	}
	if !finite(*s[0]) {
		return nil, errNotFinite
	}
	if loaded.crossEncoders == nil {
		loaded.crossEncoders = map[string]*CrossEncoder{}
	}
	loaded.crossEncoders[model] = m
	return m, nil
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func open[T any](ctx context.Context, model string, names []string, check func([]byte) error, load func(map[string][]byte) (T, error)) (T, error) {
	var none T
	dir, err := locate(ctx, model, names, check)
	if err != nil {
		return none, err
	}
	files := map[string][]byte{}
	for _, n := range names {
		read := os.ReadFile
		if n == weightsFile {
			read = mapFile
		}
		b, err := read(filepath.Join(dir, n))
		if err != nil {
			return none, err
		}
		if n == "config.json" {
			if err := check(b); err != nil {
				return none, err
			}
		}
		files[n] = b
	}
	m, err := load(files)
	if err != nil {
		return none, fmt.Errorf("%s: %w", dir, err)
	}
	return m, nil
}

// mapFile maps a file for the life of the process: the word vectors, most of a model file, are read
// from it as they are needed.
func mapFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("map %s: %w", path, err)
	}
	return b, nil
}
