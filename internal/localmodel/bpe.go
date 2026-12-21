package localmodel

import (
	"container/heap"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const wordMark = "▁"

type merge struct{ rank, id int32 }

type bpe struct {
	vocab  map[string]int32
	merges map[uint64]merge // by the two ids
	bytes  [256]int32
}

func pairKey(a, b int32) uint64 { return uint64(uint32(a))<<32 | uint64(uint32(b)) }

// newMetaspaceBPE is the Gemma tokenizer as mmBERT ships it: words marked with ▁, BPE merges, bytes
// for characters outside the vocabulary.
func newMetaspaceBPE(raw []byte) (*tokenizer, error) {
	return parseTokenizer(raw, func(f *tokenizerFile, t *tokenizer) error {
		var m struct {
			Type         string           `json:"type"`
			Dropout      *float64         `json:"dropout"`
			Prefix       string           `json:"continuing_subword_prefix"`
			Suffix       string           `json:"end_of_word_suffix"`
			ByteFallback bool             `json:"byte_fallback"`
			IgnoreMerges bool             `json:"ignore_merges"`
			Vocab        map[string]int32 `json:"vocab"`
			Merges       [][2]string      `json:"merges"`
		}
		if err := json.Unmarshal(f.Model, &m); err != nil || m.Type != "BPE" || m.Dropout != nil || m.Prefix != "" ||
			m.Suffix != "" || !m.ByteFallback || m.IgnoreMerges ||
			!sameJSON(f.Normalizer, `{"type":"Replace","pattern":{"String":" "},"content":"▁"}`) ||
			!sameJSON(f.PreTokenizer, `{"type":"Metaspace","replacement":"▁","prepend_scheme":"always","split":true}`) {
			return unsupported("a tokenizer that is not BPE with ▁ word marks")
		}
		b := &bpe{vocab: m.Vocab, merges: make(map[uint64]merge, len(m.Merges))}
		for i := range b.bytes {
			id, ok := m.Vocab[fmt.Sprintf("<0x%02X>", i)]
			if !ok && i >= utf8.RuneSelf {
				return unsupported("a tokenizer without byte tokens")
			}
			b.bytes[i] = id
		}
		for i, p := range m.Merges {
			l, ok1 := m.Vocab[p[0]]
			r, ok2 := m.Vocab[p[1]]
			id, ok3 := m.Vocab[p[0]+p[1]]
			if !ok1 || !ok2 || !ok3 {
				return fmt.Errorf("tokenizer.json: merge %d is not in the vocabulary", i)
			}
			b.merges[pairKey(l, r)] = merge{int32(i), id}
		}
		var err error
		if t.bos, err = t.id("<bos>"); err != nil {
			return err
		}
		if t.eos, err = t.id("<eos>"); err != nil {
			return err
		}
		t.encode = b.encode
		return nil
	})
}

func (b *bpe) encode(ids []int32, piece string) []int32 {
	piece = strings.ReplaceAll(piece, " ", wordMark)
	if !strings.HasPrefix(piece, wordMark) {
		piece = wordMark + piece
	}
	for piece != "" {
		end := strings.Index(piece[len(wordMark):], wordMark)
		if end < 0 {
			return b.word(ids, piece)
		}
		end += len(wordMark)
		ids = b.word(ids, piece[:end])
		piece = piece[end:]
	}
	return ids
}

type symbol struct {
	id         int32 // -1 once merged into the symbol on its left
	prev, next int32
}

type mergeAt struct {
	merge
	pos int32
}

type mergeQueue []mergeAt

func (q mergeQueue) Len() int { return len(q) }
func (q mergeQueue) Less(i, j int) bool {
	return q[i].rank < q[j].rank || q[i].rank == q[j].rank && q[i].pos < q[j].pos
}
func (q mergeQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *mergeQueue) Push(x any)   { *q = append(*q, x.(mergeAt)) }
func (q *mergeQueue) Pop() any {
	old := *q
	x := old[len(old)-1]
	*q = old[:len(old)-1]
	return x
}

// word merges the characters of w, the lowest rank first and the leftmost of equals.
func (b *bpe) word(ids []int32, w string) []int32 {
	syms := make([]symbol, 0, len(w))
	add := func(id int32) {
		n := int32(len(syms))
		syms = append(syms, symbol{id, n - 1, n + 1})
	}
	for _, r := range w {
		c := string(r)
		if id, ok := b.vocab[c]; ok {
			add(id)
			continue
		}
		for i := range len(c) {
			add(b.bytes[c[i]])
		}
	}
	syms[len(syms)-1].next = -1
	q := make(mergeQueue, 0, len(syms))
	for i := range len(syms) - 1 {
		if m, ok := b.merges[pairKey(syms[i].id, syms[i+1].id)]; ok {
			q = append(q, mergeAt{m, int32(i)})
		}
	}
	heap.Init(&q)
	try := func(i int32) {
		if i < 0 || syms[i].next < 0 {
			return
		}
		if m, ok := b.merges[pairKey(syms[i].id, syms[syms[i].next].id)]; ok {
			heap.Push(&q, mergeAt{m, i})
		}
	}
	for len(q) > 0 {
		top := heap.Pop(&q).(mergeAt)
		s := &syms[top.pos]
		if s.id < 0 || s.next < 0 {
			continue
		}
		right := &syms[s.next]
		if m, ok := b.merges[pairKey(s.id, right.id)]; !ok || m.id != top.id {
			continue
		}
		s.id, right.id = top.id, -1
		s.next = right.next
		if s.next >= 0 {
			syms[s.next].prev = top.pos
		}
		try(s.prev)
		try(top.pos)
	}
	for i := int32(0); i >= 0; i = syms[i].next {
		ids = append(ids, syms[i].id)
	}
	return ids
}
