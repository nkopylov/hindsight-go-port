package fakellm

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"golang.org/x/crypto/blake2b"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// The harness/devstub/devstub.py algorithm: same vectors, same tokens, same answer bytes.
const (
	embedDimension  = 1536
	embedTextSlots  = 4
	embedTextWeight = 0.25
)

func devstubTokens(text string) []string { return pyre.FindAllWords(pyfmt.CaseFold(text)) }

func hash64(data []byte) uint64 {
	h, _ := blake2b.New(8, nil)
	h.Write(data)
	return binary.BigEndian.Uint64(h.Sum(nil))
}

// Embed is devstub.embed(text, dimension).
func Embed(text string, dimension int) []float32 {
	vector := make([]float64, dimension)
	d := uint64(dimension)
	for _, tok := range devstubTokens(text) {
		v := hash64([]byte(tok))
		vector[v%d] += 1.0
		vector[(v>>32)%d] += 0.5
	}
	h, _ := blake2b.New(8*embedTextSlots, nil)
	h.Write([]byte(text))
	digest := h.Sum(nil)
	for i := range embedTextSlots {
		vector[binary.BigEndian.Uint64(digest[8*i:8*i+8])%d] += embedTextWeight
	}
	var sum float64
	for _, c := range vector {
		sum += c * c
	}
	norm := math.Sqrt(sum)
	out := make([]float32, dimension)
	for i, c := range vector {
		out[i] = float32(c / norm)
	}
	return out
}

func encodeVector(v []float32, format string) any {
	if format == "base64" {
		b := make([]byte, 4*len(v))
		for i, f := range v {
			binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
		}
		return base64.StdEncoding.EncodeToString(b)
	}
	out := make([]any, len(v))
	for i, f := range v {
		out[i] = float64(f)
	}
	return out
}

// embeddingsAnswer is devstub.answer(body) serialized as json.dumps(..., ensure_ascii=False).
func embeddingsAnswer(body []byte) ([]byte, error) {
	v, err := pyjson.Loads(body)
	if err != nil {
		return nil, err
	}
	req, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("body is not an object")
	}
	raw, ok := req.Get("input")
	if !ok {
		return nil, errors.New("'input'")
	}
	var inputs []string
	switch x := raw.(type) {
	case string:
		inputs = []string{x}
	case []any:
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("input item %T is not a string", e)
			}
			inputs = append(inputs, s)
		}
	default:
		return nil, fmt.Errorf("input %T", raw)
	}
	dimension := embedDimension
	if d, ok := req.Get("dimensions"); ok && d != nil {
		n, ok := d.(int64)
		switch {
		case ok && n > 0:
			dimension = int(n)
		case ok && n == 0:
		default:
			return nil, fmt.Errorf("dimensions %v", d)
		}
	}
	format, _ := req.Get("encoding_format")
	fs, _ := format.(string)
	data := make([]any, 0, len(inputs))
	tokens := int64(0)
	for i, text := range inputs {
		tokens += int64(len(devstubTokens(text)))
		item := pyjson.NewOrderedMap()
		item.Set("object", "embedding")
		item.Set("index", int64(i))
		item.Set("embedding", encodeVector(Embed(text, dimension), fs))
		data = append(data, item)
	}
	model, ok := req.Get("model")
	if !ok {
		model = ""
	}
	usage := pyjson.NewOrderedMap()
	usage.Set("prompt_tokens", tokens)
	usage.Set("total_tokens", tokens)
	out := pyjson.NewOrderedMap()
	out.Set("object", "list")
	out.Set("data", data)
	out.Set("model", model)
	out.Set("usage", usage)
	s, err := pyjson.Dumps(out, pyjson.Options{})
	return []byte(s), err
}
