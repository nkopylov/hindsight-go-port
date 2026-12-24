package tokenizer

import (
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"hash/maphash"
	"io"
	"strings"
	"sync"
)

// The files are written by tools/tokenizer/vocab.py and qwen.py. As strings they stay in the program
// file and cost no heap; only the packed one is unpacked on first use.
var (
	//go:embed vocab/o200k_base.bin
	o200kBase string
	//go:embed vocab/cl100k_base.bin
	cl100kBase string

	//go:embed vocab/qwen35.bin.gz
	qwen35Packed string

	vocabularies = map[string]func() *vocab{
		"o200k_base": o200kVocab, "o200k_harmony": o200kVocab, "cl100k_base": cl100kVocab, Jev: cl100kVocab,
		"qwen3.5": qwen35Vocab, "hs-decide-1-flash": qwen35Vocab,
	}

	o200kVocab  = sync.OnceValue(func() *vocab { return newVocab(o200kBase) })
	cl100kVocab = sync.OnceValue(func() *vocab { return newVocab(cl100kBase) })
	qwen35Vocab = sync.OnceValue(func() *vocab { return newVocab(unpack(qwen35Packed)) })
)

func unpack(packed string) string {
	r, err := gzip.NewReader(strings.NewReader(packed))
	if err != nil {
		panic(err)
	}
	var b strings.Builder
	if _, err := io.Copy(&b, r); err != nil {
		panic(err)
	}
	return b.String()
}

const (
	rankBits = 18
	tagMask  = 1<<32 - 1<<rankBits
)

// vocab maps a token to its rank: an open-addressing table whose slots hold rank+1 in the low
// rankBits bits and bits of the token's hash above them.
type vocab struct {
	bytes  string
	starts []uint32
	// lefts is, per token, the length of the left part of the only merge that makes it, 0 without one;
	// "" when any two parts that make a token merge.
	lefts string
	slots []uint32
	seed  maphash.Seed
}

func newVocab(file string) *vocab {
	n := int(binary.LittleEndian.Uint32([]byte(file[:4])))
	lengths := file[4 : 4+n]
	size := 1
	for size*4 < n*5 {
		size *= 2
	}
	v := &vocab{bytes: file[4+n:], starts: make([]uint32, n+1), slots: make([]uint32, size), seed: maphash.MakeSeed()}
	for r := range n {
		v.starts[r+1] = v.starts[r] + uint32(lengths[r])
		h := maphash.String(v.seed, v.token(r))
		i := int(h) & (size - 1)
		for v.slots[i] != 0 {
			i = (i + 1) & (size - 1)
		}
		v.slots[i] = uint32(h>>32)&tagMask | uint32(r+1)
	}
	if end := v.starts[n]; int(end) < len(v.bytes) {
		v.lefts = v.bytes[end:]
	}
	return v
}

// merge is the rank of token when its first left bytes and the rest merge to it.
func (v *vocab) merge(token string, left int) (int, bool) {
	r, ok := v.rank(token)
	if ok && v.lefts != "" && int(v.lefts[r]) != left {
		return 0, false
	}
	return r, ok
}

// whole reports whether a piece of text is one token.
func (v *vocab) whole(piece string) bool {
	r, ok := v.rank(piece)
	return ok && (v.lefts == "" || v.lefts[r] != 0 || len(piece) == 1)
}

func (v *vocab) len() int { return len(v.starts) - 1 }

func (v *vocab) token(rank int) string { return v.bytes[v.starts[rank]:v.starts[rank+1]] }

func (v *vocab) rank(s string) (int, bool) {
	h := maphash.String(v.seed, s)
	mask := len(v.slots) - 1
	for i := int(h) & mask; v.slots[i] != 0; i = (i + 1) & mask {
		slot := v.slots[i]
		if (slot^uint32(h>>32))&tagMask != 0 {
			continue
		}
		if r := int(slot&^tagMask) - 1; v.token(r) == s {
			return r, true
		}
	}
	return 0, false
}
