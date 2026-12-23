package tokenizer

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// The hashes are tiktoken's own (tiktoken_ext/openai_public.py) of its .tiktoken files.
func TestVocabulariesAreTiktokens(t *testing.T) {
	for name, want := range map[string]string{
		"o200k_base":  "446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d",
		"cl100k_base": "223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7",
	} {
		v := mustGet(t, name).ranks
		h := sha256.New()
		for r := range v.len() {
			_, _ = fmt.Fprintf(h, "%s %d\n", base64.StdEncoding.EncodeToString([]byte(v.token(r))), r)
			if got, ok := v.rank(v.token(r)); !ok || got != r {
				t.Fatalf("%s: rank(%q) = %d, %t, want %d", name, v.token(r), got, ok, r)
			}
		}
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
		if _, ok := v.rank("no such token of the vocabulary"); ok {
			t.Errorf("%s: a rank for an unknown token", name)
		}
	}
}

// Both ways of merging find the same tokens.
func TestMergeShort(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	alphabets := []string{"abcdefghijklmnopqrstuvwxyz", "aab", " \n\t", "оеаинтсрвл", "東京タワー🚗é", "=-_#"}
	for _, name := range supported {
		e := mustGet(t, name)
		for range 20000 {
			letters := []rune(alphabets[r.IntN(len(alphabets))])
			var b strings.Builder
			for b.Len() < 1+r.IntN(shortPiece-4) {
				b.WriteRune(letters[r.IntN(len(letters))])
			}
			var short, heap []int
			e.mergeShort(b.String(), 0, func(end int) { short = append(short, end) })
			e.mergeLong(b.String(), 0, func(end int) { heap = append(heap, end) })
			if !slices.Equal(short, heap) {
				t.Fatalf("%s %q: %v with the short way, %v with the heap", name, b.String(), short, heap)
			}
		}
	}
}
