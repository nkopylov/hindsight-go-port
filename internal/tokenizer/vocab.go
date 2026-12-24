package tokenizer

import (
	_ "embed"
	"encoding/binary"
	"hash/maphash"
)

// The files are written by tools/tokenizer/vocab.py. As strings they stay in the program file and
// cost no heap.
var (
	//go:embed vocab/o200k_base.bin
	o200kBase string
	//go:embed vocab/cl100k_base.bin
	cl100kBase string

	vocabularies = map[string]string{"o200k_base": o200kBase, "cl100k_base": cl100kBase}
)

const (
	rankBits = 18
	tagMask  = 1<<32 - 1<<rankBits
)

// vocab maps a token to its rank: an open-addressing table whose slots hold rank+1 in the low
// rankBits bits and bits of the token's hash above them.
type vocab struct {
	bytes  string
	starts []uint32
	slots  []uint32
	seed   maphash.Seed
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
	return v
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
