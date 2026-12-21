package localmodel

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/nkopylov/hindsight-go-port/internal/nn"
)

// chunkTokens is about how many tokens go through the network together: enough rows to reuse a
// block of weights in the cache, few enough that the rows stay there too.
const chunkTokens = 256

// matrix is x @ w + b; b may be nil.
type matrix struct {
	w nn.Panels
	b []float32
}

func (m *matrix) apply(dst, x []float32, rows int) {
	nn.MatMul(dst, x, rows, &m.w)
	if m.b == nil {
		return
	}
	for t := range rows {
		o := dst[t*m.w.N : (t+1)*m.w.N]
		for j, b := range m.b {
			o[j] += b
		}
	}
}

// weights reads a model's tensors and remembers what is missing.
type weights struct {
	tensors map[string]nn.Tensor
	missing []string
}

func (w *weights) get(name string, shape ...int) nn.Tensor {
	t, ok := w.tensors[name]
	if !ok || !slices.Equal(t.Shape, shape) || t.Dtype == "I64" {
		w.missing = append(w.missing, fmt.Sprintf("%s %v", name, shape))
		n := 4
		for _, d := range shape {
			n *= d
		}
		return nn.Tensor{Dtype: "F32", Shape: shape, Data: make([]byte, n)}
	}
	return t
}

func (w *weights) err() error {
	if len(w.missing) > 0 {
		return fmt.Errorf("model.safetensors: missing or of another shape: %v", w.missing)
	}
	return nil
}

func (w *weights) vector(name string, n int) []float32 { return w.get(name, n).Floats() }

// linear joins torch Linear layers of the same input into one matrix, their outputs side by side.
func (w *weights) linear(in, out int, bias bool, names ...string) matrix {
	m := matrix{w: nn.NewPanels(in, out*len(names))}
	for k, name := range names {
		v := w.get(name+".weight", out, in).Floats()
		for j := range out {
			for i := range in {
				*m.w.At(i, k*out+j) = v[j*in+i]
			}
		}
		if bias {
			m.b = append(m.b, w.vector(name+".bias", out)...)
		}
	}
	return m
}

// span is one text's rows in a chunk.
type span struct{ from, to int }

// attention is multi-head self-attention within each span, from rows of q|k|v to out. window > 0
// lets a token see only its neighbours up to that distance.
func attention(out, qkv []float32, spans []span, d, heads, window int) {
	const block = 64
	hd := d / heads
	scale := float32(1 / math.Sqrt(float64(hd)))
	longest := 0
	for _, s := range spans {
		longest = max(longest, s.to-s.from)
	}
	q, o := make([]float32, block*hd), make([]float32, block*hd)
	a := make([]float32, block*longest)
	for _, s := range spans {
		n := s.to - s.from
		keys, vals := nn.NewPanels(hd, n), nn.NewPanels(n, hd)
		for h := range heads {
			for i := range n {
				row := qkv[(s.from+i)*3*d+h*hd:]
				for e := range hd {
					*keys.At(e, i) = row[d+e] * scale
					*vals.At(i, e) = row[2*d+e]
				}
			}
			for i0 := 0; i0 < n; i0 += block {
				rows := min(block, n-i0)
				for i := range rows {
					copy(q[i*hd:(i+1)*hd], qkv[(s.from+i0+i)*3*d+h*hd:])
				}
				nn.MatMul(a, q, rows, &keys)
				for i := range rows {
					ar := a[i*n : (i+1)*n]
					if window > 0 {
						lo, hi := max(0, i0+i-window), min(n, i0+i+window+1)
						clear(ar[:lo])
						clear(ar[hi:])
						ar = ar[lo:hi]
					}
					nn.Softmax(ar)
				}
				nn.MatMul(o, a, rows, &vals)
				for i := range rows {
					copy(out[(s.from+i0+i)*d+h*hd:], o[i*hd:(i+1)*hd])
				}
			}
		}
	}
}

func addTo(x, y []float32) {
	y = y[:len(x)]
	for i := range x {
		x[i] += y[i]
	}
}

// eachChunk calls run for groups of neighbouring texts of about chunkTokens tokens, on all cores.
// It starts no more groups once ctx is done and reports whether all of them ran.
func eachChunk(ctx context.Context, ids [][]int32, run func(first int, chunk [][]int32)) bool {
	var starts []int
	total := chunkTokens
	for i, s := range ids {
		if total+len(s)/2 >= chunkTokens {
			starts = append(starts, i)
			total = 0
		}
		total += len(s)
	}
	var next, done atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(starts)) {
		wg.Go(func() {
			for ctx.Err() == nil {
				c := int(next.Add(1)) - 1
				if c >= len(starts) {
					return
				}
				end := len(ids)
				if c+1 < len(starts) {
					end = starts[c+1]
				}
				run(starts[c], ids[starts[c]:end])
				done.Add(1)
			}
		})
	}
	wg.Wait()
	return int(done.Load()) == len(starts)
}

func spansOf(chunk [][]int32) (spans []span, rows int) {
	for _, s := range chunk {
		spans = append(spans, span{rows, rows + len(s)})
		rows += len(s)
	}
	return spans, rows
}
