// Package tokenizer counts and truncates text in the o200k_base and cl100k_base BPE
// vocabularies, with no special-token handling.
package tokenizer

import (
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	tiktokenloader "github.com/pkoukk/tiktoken-go-loader"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

// Default is the encoding of HINDSIGHT_API_TOKENIZER_ENCODING when unset.
const Default = "o200k_base"

var patterns = map[string]string{
	"o200k_base": strings.Join([]string{
		`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
		`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
		`\p{N}{1,3}`,
		` ?[^\s\p{L}\p{N}]+[\r\n/]*`,
		`\s*[\r\n]+`,
		`\s+(?!\S)`,
		`\s+`,
	}, "|"),
	"cl100k_base": `(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+`,
}

var supported = []string{"o200k_base", "cl100k_base"}

// UnknownEncodingError reports an encoding name the port does not bundle.
type UnknownEncodingError struct{ Name string }

func (e *UnknownEncodingError) Error() string {
	name, _ := pyfmt.Repr(e.Name)
	return "Unknown tokenizer encoding " + name + ". Available: " + strings.Join(supported, ", ") + "."
}

// Encoding is a loaded vocabulary, safe for concurrent use.
type Encoding struct {
	name  string
	ranks map[string]int
	split *regexp2.Regexp
}

type loaded struct {
	once sync.Once
	enc  *Encoding
	err  error
}

var encodings = map[string]*loaded{"o200k_base": {}, "cl100k_base": {}}

// Get returns the named encoding, loading its embedded vocabulary on first use.
func Get(name string) (*Encoding, error) {
	l, ok := encodings[name]
	if !ok {
		return nil, &UnknownEncodingError{Name: name}
	}
	l.once.Do(func() { l.enc, l.err = load(name) })
	return l.enc, l.err
}

func load(name string) (*Encoding, error) {
	ranks, err := tiktokenloader.NewOfflineLoader().LoadTiktokenBpe(name + ".tiktoken")
	if err != nil {
		return nil, err
	}
	split, err := regexp2.Compile(patterns[name], regexp2.None)
	if err != nil {
		return nil, err
	}
	return &Encoding{name: name, ranks: ranks, split: split}, nil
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
	n := 0
	e.encode(normalize(text), func(int) { n++ })
	return n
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
	norm := normalize(text)
	n, cut := 0, 0
	e.encode(norm, func(end int) {
		n++
		if n <= maxTokens {
			cut = end
		}
	})
	if n <= maxTokens {
		if keepFitting {
			return Truncation{Text: text, OriginalTokens: n}
		}
		return Truncation{Text: norm, OriginalTokens: n}
	}
	for cut > 0 && !utf8.RuneStart(norm[cut]) {
		cut--
	}
	return Truncation{Text: norm[:cut], OriginalTokens: n}
}

// encode calls emit with the end byte offset of each token of the valid UTF-8 text s.
func (e *Encoding) encode(s string, emit func(end int)) {
	if s == "" {
		return
	}
	runes := []rune(s)
	offsets := make([]int, len(runes)+1)
	for i, r := range runes {
		offsets[i+1] = offsets[i] + utf8.RuneLen(r)
	}
	m, _ := e.split.FindRunesMatch(shadow(runes))
	for m != nil {
		start, end := offsets[m.Index], offsets[m.Index+m.Length]
		e.bytePairEncode(s[start:end], start, emit)
		m, _ = e.split.FindNextMatch(m)
	}
}

// bytePairEncode merges the lowest-ranked adjacent pair of piece, leftmost first, until no
// pair has a rank.
func (e *Encoding) bytePairEncode(piece string, base int, emit func(end int)) {
	if _, ok := e.ranks[piece]; ok {
		emit(base + len(piece))
		return
	}
	n := len(piece)
	next, prev, rank := make([]int, n), make([]int, n), make([]int, n)
	pairRank := func(i int) int {
		j := next[i]
		if j == n {
			return -1
		}
		if r, ok := e.ranks[piece[i:next[j]]]; ok {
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

type standIn struct{ lo, hi, rep rune }

// shadow replaces each code point whose class membership changed after Unicode 15.0 by a
// stand-in with the newer membership, so that the pattern splits as with current tables.
func shadow(runes []rune) []rune {
	out, copied := runes, false
	for i, r := range runes {
		if r < standIns[0].lo {
			continue
		}
		j := sort.Search(len(standIns), func(k int) bool { return standIns[k].hi >= r })
		if j == len(standIns) || r < standIns[j].lo {
			continue
		}
		if !copied {
			out, copied = append([]rune(nil), runes...), true
		}
		out[i] = standIns[j].rep
	}
	return out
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
