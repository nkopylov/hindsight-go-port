package text2date

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/nn"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

type tensor struct {
	shape []int
	f32   []float32
}

// linear is a weight matrix and its bias.
type linear struct {
	w    panels
	b    []float32
	outN int
}

type encLayer struct{ qkv, o, f1, f2 linear }

type decLayer struct{ qkv, o, q, o2, f1, f2, kv linear }

// Parser is runtime.Parser: the hs-date-1 network with its LayerNorms and attention scale folded
// into the matrices. It is read-only after NewParser, so one Parser serves concurrent calls.
type Parser struct {
	heads, stride  int
	d, embDim      int
	byteEmb        []float32
	conv1, conv2   linear
	k1, k2         int
	encPos, decPos []float32
	tokEmb         []float32
	tokOut         linear
	enc            []encLayer
	dec            []decLayer
}

// NewParser loads a .safetensors model as runtime.Parser.__init__ does.
func NewParser(raw []byte) (*Parser, error) {
	z, err := nn.ParseSafetensors(raw)
	if err != nil {
		return nil, err
	}
	var cfg []int64
	if t, ok := z["config"]; ok && t.Dtype == "I64" {
		cfg = t.Ints()
	}
	if len(cfg) < 3 {
		return nil, fmt.Errorf("text2date: weights have no config")
	}
	p := &Parser{heads: int(cfg[0]), stride: 2}
	if len(cfg) > 3 {
		p.stride = int(cfg[3])
	}
	var missing []string
	var matrix []float32 // the matrix read last, until newLinear has rearranged it
	get := func(name string, dims int) tensor {
		t, ok := z[name]
		if !ok || len(t.Shape) != dims || t.Dtype == "I64" {
			missing = append(missing, name)
			return tensor{shape: make([]int, dims)}
		}
		if !strings.HasSuffix(name, ".w") {
			return tensor{shape: t.Shape, f32: t.Floats()}
		}
		n := 1
		for _, d := range t.Shape {
			n *= d
		}
		matrix = slices.Grow(matrix[:0], n)[:n]
		t.CopyFloats(matrix, 0)
		return tensor{shape: t.Shape, f32: matrix}
	}
	lin := func(prefix string) linear {
		w, b := get(prefix+".w", 2), get(prefix+".b", 1)
		return newLinear(w.shape[0], w.shape[1], b.f32, func(i, j int) float32 { return w.f32[i*w.shape[1]+j] })
	}
	conv := func(name string) (linear, int) {
		w, b := get(name+".w", 3), get(name+".b", 1)
		in := w.shape[1] * w.shape[2]
		return newLinear(in, w.shape[0], b.f32, func(i, j int) float32 { return w.f32[j*in+i] }), w.shape[2]
	}
	be := get("byte_emb", 2)
	p.byteEmb, p.embDim = be.f32, be.shape[1]
	p.conv1, p.k1 = conv("conv1")
	p.conv2, p.k2 = conv("conv2")
	p.encPos = get("enc_pos", 2).f32
	p.decPos = get("dec_pos", 2).f32
	te := get("tok_emb", 2)
	p.tokEmb, p.d = te.f32, te.shape[1]
	p.tokOut = newLinear(te.shape[1], te.shape[0], make([]float32, te.shape[0]),
		func(i, j int) float32 { return te.f32[j*te.shape[1]+i] })
	norms := map[string][2][]float32{}
	ln := func(name string) {
		norms[name] = [2][]float32{get(name+".g", 1).f32, get(name+".b", 1).f32}
	}
	for i := range int(cfg[1]) {
		pre := fmt.Sprintf("enc%d.", i)
		p.enc = append(p.enc, encLayer{qkv: lin(pre + "qkv"), o: lin(pre + "o"), f1: lin(pre + "f1"), f2: lin(pre + "f2")})
		ln(pre + "ln1")
		ln(pre + "ln2")
	}
	for i := range int(cfg[2]) {
		pre := fmt.Sprintf("dec%d.", i)
		p.dec = append(p.dec, decLayer{qkv: lin(pre + "qkv"), o: lin(pre + "o"), q: lin(pre + "q"), o2: lin(pre + "o2"),
			f1: lin(pre + "f1"), f2: lin(pre + "f2"), kv: lin(pre + "kv")})
		ln(pre + "ln1")
		ln(pre + "ln2")
		ln(pre + "ln3")
	}
	ln("enc_ln")
	ln("dec_ln")
	if len(missing) > 0 {
		return nil, fmt.Errorf("text2date: weights miss %v", missing)
	}
	p.fold(norms)
	return p, nil
}

func newLinear(in, out int, b []float32, at func(i, j int) float32) linear {
	w := newPanels(in, out)
	for i := range in {
		for j := range out {
			*w.at(i, j) = at(i, j)
		}
	}
	return linear{w: w, b: b, outN: out}
}

// fold is Parser._fold: (n*g+b) @ W + c = n @ (g*W) + (b@W + c), and 1/sqrt(head size) moves into
// the query weights.
func (p *Parser) fold(norms map[string][2][]float32) {
	fold := func(name string, l *linear) {
		g, b := norms[name][0], norms[name][1]
		nb := make([]float32, l.outN)
		matmul(nb, b, 1, &l.w)
		for j := range nb {
			nb[j] += l.b[j]
		}
		l.b = nb
		for i := range l.w.k {
			for j := range l.outN {
				*l.w.at(i, j) *= g[i]
			}
		}
	}
	scale := float32(1.0 / math.Sqrt(float64(p.d/p.heads)))
	scaleRows := func(l *linear, n int) {
		for j := range n {
			for i := range l.w.k {
				*l.w.at(i, j) *= scale
			}
			l.b[j] *= scale
		}
	}
	for i := range p.enc {
		e := &p.enc[i]
		pre := fmt.Sprintf("enc%d.", i)
		fold(pre+"ln1", &e.qkv)
		fold(pre+"ln2", &e.f1)
		scaleRows(&e.qkv, p.d)
	}
	for i := range p.dec {
		d := &p.dec[i]
		pre := fmt.Sprintf("dec%d.", i)
		fold(pre+"ln1", &d.qkv)
		fold(pre+"ln2", &d.q)
		fold(pre+"ln3", &d.f1)
		fold("enc_ln", &d.kv)
		scaleRows(&d.qkv, p.d)
		scaleRows(&d.q, d.q.outN)
	}
	fold("dec_ln", &p.tokOut)
}

// apply is x @ W + b for rows of x.
func (l *linear) apply(m *arena, x []float32, rows int) []float32 {
	out := m.take(rows * l.outN)
	matmul(out, x, rows, &l.w)
	for t := range rows {
		o := out[t*l.outN : (t+1)*l.outN]
		for j := range o {
			o[j] += l.b[j]
		}
	}
	return out
}

// residual is (x + y @ W) + b, the order runtime.py writes it in.
func (l *linear) residual(a *arena, x, y []float32, rows int) {
	m := a.take(rows * l.outN)
	matmul(m, y, rows, &l.w)
	for t := range rows {
		xr, mr := x[t*l.outN:(t+1)*l.outN], m[t*l.outN:(t+1)*l.outN]
		for j := range xr {
			xr[j] = (xr[j] + mr[j]) + l.b[j]
		}
	}
}

func relu(x []float32) {
	for i, v := range x {
		x[i] = max(v, 0)
	}
}

// pairwiseSum is numpy's float32 pairwise summation, as x.sum(-1) runs it on a contiguous row.
func pairwiseSum(a []float32) float32 {
	n := len(a)
	switch {
	case n < 8:
		var r float32
		for _, v := range a {
			r += v
		}
		return r
	case n <= 128:
		var r [8]float32
		copy(r[:], a[:8])
		i := 8
		for ; i < n-n%8; i += 8 {
			for j := range 8 {
				r[j] += a[i+j]
			}
		}
		res := ((r[0] + r[1]) + (r[2] + r[3])) + ((r[4] + r[5]) + (r[6] + r[7]))
		for ; i < n; i++ {
			res += a[i]
		}
		return res
	}
	n2 := n / 2
	n2 -= n2 % 8
	return pairwiseSum(a[:n2]) + pairwiseSum(a[n2:])
}

// norm is runtime._norm on each row: LayerNorm without scale and shift.
func norm(m *arena, x []float32, rows, d int) []float32 {
	out, sq := m.take(len(x)), m.take(d)
	eps := float32(1e-5)
	for t := range rows {
		xr, o := x[t*d:(t+1)*d], out[t*d:(t+1)*d]
		mean := pairwiseSum(xr) / float32(d)
		for j, v := range xr {
			o[j] = v - mean
			sq[j] = o[j] * o[j]
		}
		s := float32(math.Sqrt(float64(pairwiseSum(sq)/float32(d) + eps)))
		for j := range o {
			o[j] /= s
		}
	}
	return out
}

func exp32(x float32) float32 { return float32(math.Exp(float64(x))) }

// softmaxRow is a -= a.max(); exp(a); a /= a.sum() on one row.
func softmaxRow(a []float32) {
	m := a[0]
	for _, v := range a[1:] {
		m = max(m, v)
	}
	for i, v := range a {
		a[i] = exp32(v - m)
	}
	s := pairwiseSum(a)
	for i := range a {
		a[i] /= s
	}
}

// attnQKV is runtime._attn_qkv: self-attention over all t rows from the fused q|k|v projection.
func (p *Parser) attnQKV(m *arena, qkv []float32, t int) []float32 {
	d, h := p.d, p.heads
	hd := d / h
	out := m.take(t * d)
	q, o, a := m.take(t*hd), m.take(t*hd), m.take(t*t)
	keys, vals := m.panels(hd, t), m.panels(t, hd)
	for head := range h {
		for i := range t {
			row := qkv[i*3*d+head*hd:]
			copy(q[i*hd:(i+1)*hd], row)
			for e := range hd {
				*keys.at(e, i) = row[d+e]
				*vals.at(i, e) = row[2*d+e]
			}
		}
		matmul(a, q, t, &keys)
		for i := range t {
			softmaxRow(a[i*t : (i+1)*t])
		}
		matmul(o, a, t, &vals)
		for i := range t {
			copy(out[i*d+head*hd:], o[i*hd:(i+1)*hd])
		}
	}
	return out
}

// attn1 is runtime._attn1: one query row against s cached keys and values, laid out row-major as
// (s, d) each, heads side by side.
func (p *Parser) attn1(mem *arena, q, keys, vals []float32, s int) []float32 {
	d, h := p.d, p.heads
	hd := d / h
	out, e := mem.take(d), mem.take(s)
	for head := range h {
		qh := q[head*hd : head*hd+hd]
		m := float32(math.Inf(-1))
		for j := range s {
			k := keys[j*d+head*hd : j*d+head*hd+hd][:len(qh)]
			var acc float32
			for i, qv := range qh {
				acc += float32(qv * k[i])
			}
			e[j] = acc
			m = max(m, acc)
		}
		for j := range e {
			e[j] = exp32(e[j] - m)
		}
		sum := pairwiseSum(e)
		o := out[head*hd : head*hd+hd]
		for i := range o {
			var acc float32
			for j, ev := range e {
				acc += float32(ev * vals[j*d+head*hd+i])
			}
			o[i] = acc / sum
		}
	}
	return out
}

// conv is runtime._conv: Conv1d over time with padding k//2 and the given stride, then ReLU.
func conv(m *arena, l linear, x []float32, t, cin, k, stride int) ([]float32, int) {
	pad := k / 2
	n := (t + 2*pad - k + 1 + stride - 1) / stride
	win := m.take(n * cin * k)
	for r := range n {
		row := win[r*cin*k : (r+1)*cin*k]
		for c := range cin {
			for j := range k {
				src := r*stride + j - pad
				if src >= 0 && src < t {
					row[c*k+j] = x[src*cin+c]
				}
			}
		}
	}
	out := l.apply(m, win, n)
	relu(out)
	return out, n
}

// Code is Parser.code: the meaning code for text and the lowest token probability on the way.
func (p *Parser) Code(text string) (string, float64) { return p.code(text, nil) }

// code is Code; margins, when not nil, gets each step's gap between the top two logits.
func (p *Parser) code(text string, margins *[]float32) (string, float64) {
	if pyfmt.Strip(text) == "" {
		return "none", 1.0
	}
	bs := utf8Replace(text)
	if len(bs) > MaxBytes {
		bs = bs[:MaxBytes]
	}
	t, d := len(bs), p.d
	m := arenas.Get().(*arena)
	defer m.free()
	x := m.take(t * p.embDim)
	for i, c := range bs {
		copy(x[i*p.embDim:(i+1)*p.embDim], p.byteEmb[(int(c)+1)*p.embDim:])
	}
	x, t = conv(m, p.conv1, x, t, p.embDim, p.k1, 1)
	x, t = conv(m, p.conv2, x, t, p.conv1.outN, p.k2, p.stride)
	for i := range x {
		x[i] += p.encPos[i]
	}
	for i := range p.enc {
		l, mark := &p.enc[i], m.off
		att := p.attnQKV(m, l.qkv.apply(m, norm(m, x, t, d), t), t)
		l.o.residual(m, x, att, t)
		y := l.f1.apply(m, norm(m, x, t, d), t)
		relu(y)
		l.f2.residual(m, x, y, t)
		m.release(mark)
	}
	mem := norm(m, x, t, d)
	type cross struct{ k, v []float32 }
	crosses := make([]cross, len(p.dec))
	for i := range p.dec {
		kv := p.dec[i].kv.apply(m, mem, t)
		c := cross{k: m.take(t * d), v: m.take(t * d)}
		for r := range t {
			copy(c.k[r*d:(r+1)*d], kv[r*2*d:r*2*d+d])
			copy(c.v[r*d:(r+1)*d], kv[r*2*d+d:(r+1)*2*d])
		}
		crosses[i] = c
	}
	selfK := make([][]float32, len(p.dec))
	selfV := make([][]float32, len(p.dec))
	for i := range p.dec {
		selfK[i] = m.take(MaxOut * d)
		selfV[i] = m.take(MaxOut * d)
	}
	var out []int
	tok, low := tokBOS, 1.0
	y := m.take(d)
	state := m.off
	for step := range MaxOut {
		m.release(state)
		for j := range y {
			y[j] = p.tokEmb[tok*d+j] + p.decPos[step*d+j]
		}
		for i := range p.dec {
			l := &p.dec[i]
			qkv := l.qkv.apply(m, norm(m, y, 1, d), 1)
			copy(selfK[i][step*d:(step+1)*d], qkv[d:2*d])
			copy(selfV[i][step*d:(step+1)*d], qkv[2*d:])
			l.o.residual(m, y, p.attn1(m, qkv[:d], selfK[i], selfV[i], step+1), 1)
			q := l.q.apply(m, norm(m, y, 1, d), 1)
			l.o2.residual(m, y, p.attn1(m, q, crosses[i].k, crosses[i].v, t), 1)
			z := l.f1.apply(m, norm(m, y, 1, d), 1)
			relu(z)
			l.f2.residual(m, y, z, 1)
		}
		logits := p.tokOut.apply(m, norm(m, y, 1, d), 1)
		tok = 0
		for j, v := range logits {
			if v > logits[tok] {
				tok = j
			}
		}
		top := logits[tok]
		if margins != nil {
			second := float32(math.Inf(-1))
			for j, v := range logits {
				if j != tok {
					second = max(second, v)
				}
			}
			*margins = append(*margins, top-second)
		}
		for j, v := range logits {
			logits[j] = exp32(v - top)
		}
		low = min(low, float64(1/pairwiseSum(logits)))
		if tok == tokEOS {
			break
		}
		out = append(out, tok)
	}
	return DecodeCode(out), low
}
