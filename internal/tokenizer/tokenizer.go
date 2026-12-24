// Package tokenizer counts and truncates text in the BPE vocabularies of OpenAI and Qwen, with no
// special-token handling, and estimates TypeSafe's Jev, which publishes no tokenizer.
package tokenizer

import (
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Default is the encoding of HINDSIGHT_API_TOKENIZER_ENCODING when unset.
const Default = "o200k_base"

// Jev is an upper bound of the token count of TypeSafe's Jev, not a vocabulary.
const Jev = "jev"

var supported = []string{"o200k_base", "cl100k_base", "o200k_harmony", "qwen3.5", "hs-decide-1-flash"}

// UnknownEncodingError reports an encoding name the port does not bundle.
type UnknownEncodingError struct {
	Name      string
	available []string
}

func (e *UnknownEncodingError) Error() string {
	name, _ := pyfmt.Repr(e.Name)
	return "Unknown tokenizer encoding " + name + ". Available: " + strings.Join(e.available, ", ") + "."
}

// Encoding is a loaded vocabulary, safe for concurrent use.
type Encoding struct {
	name  string
	ranks *vocab
	split func(s string, i int) int
	// nfc: the model reads normalized text, so a truncation starts from it.
	nfc bool
	jev bool
}

type loaded struct {
	once sync.Once
	enc  *Encoding
}

var encodings = map[string]*loaded{"o200k_base": {}, "cl100k_base": {}, "o200k_harmony": {}, "qwen3.5": {},
	"hs-decide-1-flash": {}, Jev: {}}

// Get returns the named encoding, loading its embedded vocabulary on first use.
func Get(name string) (*Encoding, error) {
	if name == Jev {
		return nil, &UnknownEncodingError{Name: name, available: supported}
	}
	enc, err := GetModel(name)
	if err != nil {
		return nil, &UnknownEncodingError{Name: name, available: supported}
	}
	return enc, nil
}

// CheckModel is the error of GetModel, without loading a vocabulary.
func CheckModel(name string) error {
	if _, ok := encodings[name]; !ok {
		return &UnknownEncodingError{Name: name, available: append(slices.Clone(supported), Jev)}
	}
	return nil
}

// GetModel is Get, with Jev among the names: for a budget in one model's own tokens.
func GetModel(name string) (*Encoding, error) {
	if err := CheckModel(name); err != nil {
		return nil, err
	}
	l := encodings[name]
	l.once.Do(func() {
		l.enc = &Encoding{name: name, ranks: vocabularies[name](), split: splitters[name], jev: name == Jev,
			nfc: name == "qwen3.5" || name == "hs-decide-1-flash"}
	})
	return l.enc, nil
}

// EmbeddingEncoding names the vocabulary of an OpenAI embedding model given by its exact
// name, or "" when the configured encoding applies.
func EmbeddingEncoding(model string) string {
	switch model {
	case "text-embedding-3-small", "text-embedding-3-large", "text-embedding-ada-002":
		return "cl100k_base"
	}
	return ""
}

// Name returns the encoding name.
func (e *Encoding) Name() string { return e.name }

// Count returns the number of tokens in text.
func (e *Encoding) Count(text string) int {
	if e.jev {
		return e.jevCount(normalize(text))
	}
	n := 0
	e.encode(normalize(text), func(int) { n++ })
	return n
}

// SurelyFits reports, without counting, that text has at most maxTokens tokens; false means it may have more.
func (e *Encoding) SurelyFits(text string, maxTokens int) bool {
	most := len(text) // a token is a byte or more
	if e.jev {
		most = 6*len(text) + 6 // jevCost: 5.752 at most for a byte, and 4.313 once
	}
	return most <= maxTokens && utf8.ValidString(text)
}

// Truncation is the result of a truncation.
type Truncation struct {
	Text           string
	OriginalTokens int
}

// Truncate keeps the longest prefix of whole tokens of text, at most maxTokens of them, minus
// a trailing partial character. A negative budget counts as 0. Text that fits is returned
// unchanged.
func (e *Encoding) Truncate(text string, maxTokens int) Truncation {
	return e.truncate(text, maxTokens, true)
}

// TruncateMany is Truncate over texts, except that a text which fits comes back with each lone
// surrogate replaced by U+FFFD.
func (e *Encoding) TruncateMany(texts []string, maxTokens int) []Truncation {
	out := make([]Truncation, len(texts))
	for i, t := range texts {
		out[i] = e.truncate(t, maxTokens, false)
	}
	return out
}

func (e *Encoding) truncate(text string, maxTokens int, keepFitting bool) Truncation {
	maxTokens = max(maxTokens, 0)
	if e.nfc {
		text = norm.NFC.String(text)
	}
	valid := normalize(text)
	n, cut := 0, 0
	if e.jev {
		n, cut = e.jevTruncate(valid, maxTokens)
	} else {
		e.encode(valid, func(end int) {
			n++
			if n <= maxTokens {
				cut = end
			}
		})
	}
	if n <= maxTokens {
		if keepFitting {
			return Truncation{Text: text, OriginalTokens: n}
		}
		return Truncation{Text: valid, OriginalTokens: n}
	}
	for cut > 0 && !utf8.RuneStart(valid[cut]) {
		cut--
	}
	return Truncation{Text: valid[:cut], OriginalTokens: n}
}

// encode calls emit with the end byte offset of each token of the valid UTF-8 text s.
func (e *Encoding) encode(s string, emit func(end int)) {
	for i := 0; i < len(s); {
		end := e.split(s, i)
		e.bytePairEncode(s[i:end], i, emit)
		i = end
	}
}

// shortPiece is up to how many bytes a piece is merged without a heap, in memory on the stack.
const shortPiece = 64

// bytePairEncode merges the lowest-ranked adjacent pair of piece, leftmost first, until no
// pair has a rank.
func (e *Encoding) bytePairEncode(piece string, base int, emit func(end int)) {
	if e.ranks.whole(piece) {
		emit(base + len(piece))
		return
	}
	if len(piece) <= shortPiece {
		e.mergeShort(piece, base, emit)
		return
	}
	e.mergeLong(piece, base, emit)
}

func (e *Encoding) mergeLong(piece string, base int, emit func(end int)) {
	n := len(piece)
	next, prev, rank := make([]int, n), make([]int, n), make([]int, n)
	pairRank := func(i int) int {
		j := next[i]
		if j == n {
			return -1
		}
		if r, ok := e.ranks.merge(piece[i:next[j]], j-i); ok {
			return r
		}
		return -1
	}
	h := &pairHeap{}
	for i := range n {
		next[i], prev[i] = i+1, i-1
	}
	for i := range n {
		if rank[i] = pairRank(i); rank[i] >= 0 {
			h.push(pair{rank[i], i})
		}
	}
	for h.len() > 0 {
		p := h.pop()
		if rank[p.start] != p.rank {
			continue
		}
		i, j := p.start, next[p.start]
		next[i] = next[j]
		if next[j] < n {
			prev[next[j]] = i
		}
		rank[j] = -1
		for _, k := range []int{i, prev[i]} {
			if k < 0 {
				continue
			}
			if rank[k] = pairRank(k); rank[k] >= 0 {
				h.push(pair{rank[k], k})
			}
		}
	}
	for i := 0; i < n; i = next[i] {
		emit(base + next[i])
	}
}

// mergeShort keeps the start of each part and the rank of the part joined with the next one.
func (e *Encoding) mergeShort(piece string, base int, emit func(end int)) {
	const none = math.MaxInt32
	var starts [shortPiece + 1]int
	var ranks [shortPiece + 1]int32
	n := len(piece)
	joined := func(i int) int32 {
		if i+2 > n {
			return none
		}
		if r, ok := e.ranks.merge(piece[starts[i]:starts[i+2]], starts[i+1]-starts[i]); ok {
			return int32(r)
		}
		return none
	}
	for i := range n + 1 {
		starts[i] = i
	}
	for i := range n {
		ranks[i] = joined(i)
	}
	for {
		at := 0
		for i := 1; i < n; i++ {
			if ranks[i] < ranks[at] {
				at = i
			}
		}
		if ranks[at] == none {
			break
		}
		copy(starts[at+1:n], starts[at+2:n+1])
		copy(ranks[at+1:n-1], ranks[at+2:n])
		n--
		ranks[at] = joined(at)
		if at > 0 {
			ranks[at-1] = joined(at - 1)
		}
	}
	for _, end := range starts[1 : n+1] {
		emit(base + end)
	}
}

type pair struct{ rank, start int }

type pairHeap struct{ a []pair }

func (h *pairHeap) len() int { return len(h.a) }

func (h *pairHeap) less(i, j int) bool {
	return h.a[i].rank < h.a[j].rank || h.a[i].rank == h.a[j].rank && h.a[i].start < h.a[j].start
}

func (h *pairHeap) push(p pair) {
	h.a = append(h.a, p)
	for i := len(h.a) - 1; i > 0; {
		parent := (i - 1) / 2
		if !h.less(i, parent) {
			break
		}
		h.a[i], h.a[parent] = h.a[parent], h.a[i]
		i = parent
	}
}

func (h *pairHeap) pop() pair {
	top := h.a[0]
	last := len(h.a) - 1
	h.a[0] = h.a[last]
	h.a = h.a[:last]
	for i := 0; ; {
		l, r, m := 2*i+1, 2*i+2, i
		if l < last && h.less(l, m) {
			m = l
		}
		if r < last && h.less(r, m) {
			m = r
		}
		if m == i {
			return top
		}
		h.a[i], h.a[m] = h.a[m], h.a[i]
		i = m
	}
}

// normalize turns the surrogatepass form of surrogates into valid UTF-8: a high surrogate
// directly followed by a low one becomes their code point, any other surrogate U+FFFD, as do
// other invalid bytes.
func normalize(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		hi, ok := surrogateAt(s, i)
		if !ok {
			c, w := utf8.DecodeRuneInString(s[i:])
			b.WriteRune(c)
			i += w
			continue
		}
		if lo, ok := surrogateAt(s, i+3); ok && hi < 0xDC00 && lo >= 0xDC00 {
			b.WriteRune(0x10000 + (hi-0xD800)<<10 + (lo - 0xDC00))
			i += 6
			continue
		}
		b.WriteRune(utf8.RuneError)
		i += 3
	}
	return b.String()
}

func surrogateAt(s string, i int) (rune, bool) {
	if i+3 > len(s) || s[i] != 0xED || s[i+1] < 0xA0 || s[i+1] > 0xBF || s[i+2] < 0x80 || s[i+2] > 0xBF {
		return 0, false
	}
	return 0xD000 | rune(s[i+1]&0x3F)<<6 | rune(s[i+2]&0x3F), true
}
