package localmodel

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
)

// tokenizer turns text into token ids as the model's tokenizer.json describes.
type tokenizer struct {
	added    map[byte][]addedToken // by first byte, the longest first
	encode   func(ids []int32, piece string) []int32
	bos, eos int32
}

type addedToken struct {
	ID         int32  `json:"id"`
	Content    string `json:"content"`
	SingleWord bool   `json:"single_word"`
	LStrip     bool   `json:"lstrip"`
	RStrip     bool   `json:"rstrip"`
	Normalized bool   `json:"normalized"`
}

type tokenizerFile struct {
	AddedTokens  []addedToken    `json:"added_tokens"`
	Normalizer   json.RawMessage `json:"normalizer"`
	PreTokenizer json.RawMessage `json:"pre_tokenizer"`
	Model        json.RawMessage `json:"model"`
}

// sameJSON reports whether raw holds the fields of want, given as a JSON object.
func sameJSON(raw json.RawMessage, want string) bool {
	var got, exp map[string]any
	if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(want), &exp) != nil {
		return false
	}
	for k, v := range exp {
		if fmt.Sprint(got[k]) != fmt.Sprint(v) {
			return false
		}
	}
	return true
}

func parseTokenizer(raw []byte, build func(*tokenizerFile, *tokenizer) error) (*tokenizer, error) {
	var f tokenizerFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("tokenizer.json: %w", err)
	}
	t := &tokenizer{added: map[byte][]addedToken{}}
	for _, a := range f.AddedTokens {
		if a.Content == "" || a.SingleWord || a.RStrip || a.Normalized {
			return nil, unsupported("added token %q", a.Content)
		}
		l := t.added[a.Content[0]]
		at := 0
		for at < len(l) && len(l[at].Content) >= len(a.Content) {
			at++
		}
		t.added[a.Content[0]] = append(l[:at], append([]addedToken{a}, l[at:]...)...)
	}
	if err := build(&f, t); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *tokenizer) id(content string) (int32, error) {
	if content != "" {
		for _, a := range t.added[content[0]] {
			if a.Content == content {
				return a.ID, nil
			}
		}
	}
	return 0, unsupported("a tokenizer without %s", content)
}

// ids are the token ids of text without the special tokens around it. Added tokens written in the
// text are taken out first, the leftmost longest one each time.
func (t *tokenizer) ids(text string) []int32 {
	text = strings.ToValidUTF8(text, "\uFFFD")
	ids := make([]int32, 0, len(text)/3+2)
	start := 0
	for i := 0; i < len(text); {
		tok, ok := t.addedAt(text[i:])
		if !ok {
			i++
			continue
		}
		piece := text[start:i]
		if tok.LStrip {
			piece = strings.TrimRightFunc(piece, unicode.IsSpace)
		}
		if piece != "" {
			ids = t.encode(ids, piece)
		}
		ids = append(ids, tok.ID)
		i += len(tok.Content)
		start = i
	}
	if start < len(text) {
		ids = t.encode(ids, text[start:])
	}
	return ids
}

func (t *tokenizer) addedAt(s string) (addedToken, bool) {
	for _, a := range t.added[s[0]] {
		if strings.HasPrefix(s, a.Content) {
			return a, true
		}
	}
	return addedToken{}, false
}

// single is bos text eos, cut to limit tokens.
func (t *tokenizer) single(text string, limit int) []int32 {
	ids := t.ids(text)
	ids = ids[:min(len(ids), limit-2)]
	return append(append([]int32{t.bos}, ids...), t.eos)
}

// pair is bos a eos b eos, cut to limit tokens at the end of the longer text first.
func (t *tokenizer) pair(a, b []int32, limit int) []int32 {
	limit -= 3
	if len(a)+len(b) > limit {
		short, long := min(len(a), len(b)), 0
		if short > limit {
			long = short
		} else {
			long = max(short, limit-short)
		}
		if short+long > limit {
			short = limit / 2
			long = short + limit%2
		}
		if len(a) > len(b) {
			short, long = long, short
		}
		a, b = a[:min(short, len(a))], b[:min(long, len(b))]
	}
	out := make([]int32, 0, len(a)+len(b)+3)
	out = append(append(out, t.bos), a...)
	out = append(append(out, t.eos), b...)
	return append(out, t.eos)
}
