package text2date

import (
	"fmt"
	"math"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// linear holds a weight matrix transposed, out × in, so each output is one contiguous dot product.
type linear struct {
	wt   []float32
	b    []float32
	in   int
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
	z, err := loadSafetensors(raw)
	if err != nil {
		return nil, err
	}
	cfg, ok := z["config"]
	if !ok || len(cfg.i64) < 3 {
		return nil, fmt.Errorf("text2date: weights have no config")
	}
	p := &Parser{heads: int(cfg.i64[0]), stride: 2}
	if len(cfg.i64) > 3 {
		p.stride = int(cfg.i64[3])
	}
	var missing []string
	get := func(name string, dims int) tensor {
		t, ok := z[name]
		if !ok || len(t.shape) != dims || t.f32 == nil {
			missing = append(missing, name)
			return tensor{shape: make([]int, dims)}
		}
		return t
	}
	lin := func(prefix string) linear {
		w, b := get(prefix+".w", 2), get(prefix+".b", 1)
		return newLinear(w, b.f32)
	}
	conv := func(name string) (linear, int) {
		w, b := get(name+".w", 3), get(name+".b", 1)
		// torch (out, in, k) reshaped to (out, in*k) is already out × in.
		return linear{wt: w.f32, b: b.f32, in: w.shape[1] * w.shape[2], outN: w.shape[0]}, w.shape[2]
	}
	be := get("byte_emb", 2)
	p.byteEmb, p.embDim = be.f32, be.shape[1]
	p.conv1, p.k1 = conv("conv1")
	p.conv2, p.k2 = conv("conv2")
	p.encPos = get("enc_pos", 2).f32
	p.decPos = get("dec_pos", 2).f32
	te := get("tok_emb", 2)
	p.tokEmb, p.d = te.f32, te.shape[1]
	p.tokOut = linear{wt: append([]float32(nil), te.f32...), b: make([]float32, te.shape[0]), in: te.shape[1], outN: te.shape[0]}
	norms := map[string][2][]float32{}
	ln := func(name string) {
		norms[name] = [2][]float32{get(name+".g", 1).f32, get(name+".b", 1).f32}
	}
	for i := range int(cfg.i64[1]) {
		pre := fmt.Sprintf("enc%d.", i)
		p.enc = append(p.enc, encLayer{qkv: lin(pre + "qkv"), o: lin(pre + "o"), f1: lin(pre + "f1"), f2: lin(pre + "f2")})
		ln(pre + "ln1")
		ln(pre + "ln2")
	}
	for i := range int(cfg.i64[2]) {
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

func newLinear(w tensor, b []float32) linear {
	in, out := w.shape[0], w.shape[1]
	wt := make([]float32, in*out)
	for i := range in {
		for j := range out {
			wt[j*in+i] = w.f32[i*out+j]
		}
	}
	return linear{wt: wt, b: b, in: in, outN: out}
}

// fold is Parser._fold: (n*g+b) @ W + c = n @ (g*W) + (b@W + c), and 1/sqrt(head size) moves into
// the query weights.
func (p *Parser) fold(norms map[string][2][]float32) {
	fold := func(name string, l *linear) {
		g, b := norms[name][0], norms[name][1]
		nb := make([]float32, l.outN)
		matmul(nb, b, 1, l.in, l.wt, l.outN)
		for j := range nb {
			nb[j] += l.b[j]
		}
		l.b = nb
		for j := range l.outN {
			row := l.wt[j*l.in : (j+1)*l.in]
			for i := range row {
				row[i] *= g[i]
			}
		}
	}
	scale := float32(1.0 / math.Sqrt(float64(p.d/p.heads)))
	scaleRows := func(l *linear, n int) {
		for j := range n {
			row := l.wt[j*l.in : (j+1)*l.in]
			for i := range row {
				row[i] *= scale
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

// matmul sets out[t*n+j] to the dot product of row t of x (rows × k) and row j of wt (n × k),
// summed in k order with each product rounded to float32 (no fused multiply-add on any platform).
func matmul(out, x []float32, rows, k int, wt []float32, n int) {
	t := 0
	for ; t+2 <= rows; t += 2 {
		x0 := x[t*k : t*k+k]
		x1 := x[(t+1)*k : (t+1)*k+k][:len(x0)]
		o0 := out[t*n : t*n+n]
		o1 := out[(t+1)*n : (t+1)*n+n][:len(o0)]
		j := 0
		for ; j+4 <= n; j += 4 {
			w0 := wt[j*k : j*k+k][:len(x0)]
			w1 := wt[(j+1)*k : (j+1)*k+k][:len(x0)]
			w2 := wt[(j+2)*k : (j+2)*k+k][:len(x0)]
			w3 := wt[(j+3)*k : (j+3)*k+k][:len(x0)]
			var s00, s01, s02, s03, s10, s11, s12, s13 float32
			for i, a := range x0 {
				c := x1[i]
				s00 += float32(a * w0[i])
				s01 += float32(a * w1[i])
				s02 += float32(a * w2[i])
				s03 += float32(a * w3[i])
				s10 += float32(c * w0[i])
				s11 += float32(c * w1[i])
				s12 += float32(c * w2[i])
				s13 += float32(c * w3[i])
			}
			o0[j], o0[j+1], o0[j+2], o0[j+3] = s00, s01, s02, s03
			o1[j], o1[j+1], o1[j+2], o1[j+3] = s10, s11, s12, s13
		}
		for ; j < n; j++ {
			o0[j] = dot(x0, wt[j*k:j*k+k])
			o1[j] = dot(x1, wt[j*k:j*k+k])
		}
	}
	for ; t < rows; t++ {
		xr := x[t*k : t*k+k]
		o := out[t*n : t*n+n]
		j := 0
		for ; j+4 <= n; j += 4 {
			w0 := wt[j*k : j*k+k][:len(xr)]
			w1 := wt[(j+1)*k : (j+1)*k+k][:len(xr)]
			w2 := wt[(j+2)*k : (j+2)*k+k][:len(xr)]
			w3 := wt[(j+3)*k : (j+3)*k+k][:len(xr)]
			var s0, s1, s2, s3 float32
			for i, xv := range xr {
				s0 += float32(xv * w0[i])
				s1 += float32(xv * w1[i])
				s2 += float32(xv * w2[i])
				s3 += float32(xv * w3[i])
			}
			o[j], o[j+1], o[j+2], o[j+3] = s0, s1, s2, s3
		}
		for ; j < n; j++ {
			o[j] = dot(xr, wt[j*k:j*k+k])
		}
	}
}

func dot(x, w []float32) float32 {
	w = w[:len(x)]
	var s float32
	for i, v := range x {
		s += float32(v * w[i])
	}
	return s
}

// apply is x @ W + b for rows of x.
func (l *linear) apply(x []float32, rows int) []float32 {
	out := make([]float32, rows*l.outN)
	matmul(out, x, rows, l.in, l.wt, l.outN)
	for t := range rows {
		o := out[t*l.outN : (t+1)*l.outN]
		for j := range o {
			o[j] += l.b[j]
		}
	}
	return out
}

// residual is (x + y @ W) + b, the order runtime.py writes it in.
func (l *linear) residual(x, y []float32, rows int) {
	m := make([]float32, rows*l.outN)
	matmul(m, y, rows, l.in, l.wt, l.outN)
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
func norm(x []float32, rows, d int) []float32 {
	out := make([]float32, len(x))
	sq := make([]float32, d)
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
func (p *Parser) attnQKV(qkv []float32, t int) []float32 {
	d, h := p.d, p.heads
	hd := d / h
	out := make([]float32, t*d)
	a := make([]float32, t)
	for head := range h {
		for i := range t {
			q := qkv[i*3*d+head*hd : i*3*d+head*hd+hd]
			for j := range t {
				k := qkv[j*3*d+d+head*hd : j*3*d+d+head*hd+hd][:len(q)]
				var s float32
				for e, qv := range q {
					s += float32(qv * k[e])
				}
				a[j] = s
			}
			softmaxRow(a)
			o := out[i*d+head*hd : i*d+head*hd+hd]
			for e := range o {
				var s float32
				for j, av := range a {
					s += float32(av * qkv[j*3*d+2*d+head*hd+e])
				}
				o[e] = s
			}
		}
	}
	return out
}

// attn1 is runtime._attn1: one query row against s cached keys and values, laid out row-major as
// (s, d) each, heads side by side.
func (p *Parser) attn1(q, keys, vals []float32, s int) []float32 {
	d, h := p.d, p.heads
	hd := d / h
	out := make([]float32, d)
	e := make([]float32, s)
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
func conv(l linear, x []float32, t, cin, k, stride int) ([]float32, int) {
	pad := k / 2
	n := (t + 2*pad - k + 1 + stride - 1) / stride
	win := make([]float32, n*cin*k)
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
	out := l.apply(win, n)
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
	x := make([]float32, t*p.embDim)
	for i, c := range bs {
		copy(x[i*p.embDim:(i+1)*p.embDim], p.byteEmb[(int(c)+1)*p.embDim:])
	}
	x, t = conv(p.conv1, x, t, p.embDim, p.k1, 1)
	x, t = conv(p.conv2, x, t, p.conv1.outN, p.k2, p.stride)
	for i := range x {
		x[i] += p.encPos[i]
	}
	for i := range p.enc {
		l := &p.enc[i]
		att := p.attnQKV(l.qkv.apply(norm(x, t, d), t), t)
		l.o.residual(x, att, t)
		y := l.f1.apply(norm(x, t, d), t)
		relu(y)
		l.f2.residual(x, y, t)
	}
	mem := norm(x, t, d)
	type cross struct{ k, v []float32 }
	crosses := make([]cross, len(p.dec))
	for i := range p.dec {
		kv := p.dec[i].kv.apply(mem, t)
		c := cross{k: make([]float32, t*d), v: make([]float32, t*d)}
		for r := range t {
			copy(c.k[r*d:(r+1)*d], kv[r*2*d:r*2*d+d])
			copy(c.v[r*d:(r+1)*d], kv[r*2*d+d:(r+1)*2*d])
		}
		crosses[i] = c
	}
	selfK := make([][]float32, len(p.dec))
	selfV := make([][]float32, len(p.dec))
	for i := range p.dec {
		selfK[i] = make([]float32, MaxOut*d)
		selfV[i] = make([]float32, MaxOut*d)
	}
	var out []int
	tok, low := tokBOS, 1.0
	y := make([]float32, d)
	for step := range MaxOut {
		for j := range y {
			y[j] = p.tokEmb[tok*d+j] + p.decPos[step*d+j]
		}
		for i := range p.dec {
			l := &p.dec[i]
			qkv := l.qkv.apply(norm(y, 1, d), 1)
			copy(selfK[i][step*d:(step+1)*d], qkv[d:2*d])
			copy(selfV[i][step*d:(step+1)*d], qkv[2*d:])
			l.o.residual(y, p.attn1(qkv[:d], selfK[i], selfV[i], step+1), 1)
			q := l.q.apply(norm(y, 1, d), 1)
			l.o2.residual(y, p.attn1(q, crosses[i].k, crosses[i].v, t), 1)
			z := l.f1.apply(norm(y, 1, d), 1)
			relu(z)
			l.f2.residual(y, z, 1)
		}
		logits := p.tokOut.apply(norm(y, 1, d), 1)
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
