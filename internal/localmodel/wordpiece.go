package localmodel

import (
	"encoding/json"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// newWordPiece is the uncased BERT tokenizer: BertNormalizer, BertPreTokenizer and WordPiece.
func newWordPiece(raw []byte) (*tokenizer, error) {
	return parseTokenizer(raw, func(f *tokenizerFile, t *tokenizer) error {
		var m struct {
			Type     string           `json:"type"`
			Unk      string           `json:"unk_token"`
			Prefix   string           `json:"continuing_subword_prefix"`
			MaxChars int              `json:"max_input_chars_per_word"`
			Vocab    map[string]int32 `json:"vocab"`
		}
		if err := json.Unmarshal(f.Model, &m); err != nil || m.Type != "WordPiece" || m.Prefix != "##" ||
			!sameJSON(f.Normalizer, `{"type":"BertNormalizer","clean_text":true,"handle_chinese_chars":true,"lowercase":true}`) ||
			sameJSON(f.Normalizer, `{"strip_accents":false}`) ||
			!sameJSON(f.PreTokenizer, `{"type":"BertPreTokenizer"}`) {
			return unsupported("a tokenizer that is not uncased WordPiece")
		}
		var err error
		if t.bos, err = t.id("[CLS]"); err != nil {
			return err
		}
		if t.eos, err = t.id("[SEP]"); err != nil {
			return err
		}
		unk := m.Vocab[m.Unk]
		t.encode = func(ids []int32, piece string) []int32 {
			for _, w := range bertWords(piece) {
				ids = wordPieces(ids, w, m.Vocab, unk, m.MaxChars)
			}
			return ids
		}
		return nil
	})
}

func isBertControl(r rune) bool {
	return r != '\t' && r != '\n' && r != '\r' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co)
}

func isCJK(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF || r >= 0x20000 && r <= 0x2A6DF ||
		r >= 0x2A700 && r <= 0x2B73F || r >= 0x2B740 && r <= 0x2B81F || r >= 0x2B920 && r <= 0x2CEAF ||
		r >= 0xF900 && r <= 0xFAFF || r >= 0x2F800 && r <= 0x2FA1F
}

func isBertPunct(r rune) bool {
	return unicode.IsPunct(r) || r < utf8.RuneSelf && unicode.IsSymbol(r)
}

// bertWords cleans s (control characters out, CJK characters apart, accents off, lower case) and
// splits it at spaces and around punctuation.
func bertWords(s string) []string {
	clean := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r == utf8.RuneError || isBertControl(r):
		case unicode.IsSpace(r):
			clean = append(clean, ' ')
		case isCJK(r):
			clean = append(clean, ' ', r, ' ')
		default:
			clean = append(clean, r)
		}
	}
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words = append(words, string(word))
			word = word[:0]
		}
	}
	for _, r := range norm.NFD.String(string(clean)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		for _, l := range lower(r) {
			switch {
			case unicode.IsSpace(l):
				flush()
			case isBertPunct(l):
				flush()
				words = append(words, string(l))
			default:
				word = append(word, l)
			}
		}
	}
	flush()
	return words
}

func lower(r rune) []rune {
	if r == 'İ' {
		return []rune{'i', '\u0307'}
	}
	return []rune{unicode.ToLower(r)}
}

func wordPieces(ids []int32, w string, vocab map[string]int32, unk int32, maxChars int) []int32 {
	if utf8.RuneCountInString(w) > maxChars {
		return append(ids, unk)
	}
	from := len(ids)
	for start := 0; start < len(w); {
		end := len(w)
		for ; end > start; end-- {
			sub := w[start:end]
			if start > 0 {
				sub = "##" + sub
			}
			if id, ok := vocab[sub]; ok {
				ids = append(ids, id)
				break
			}
		}
		if end == start {
			return append(ids[:from], unk)
		}
		start = end
	}
	return ids
}
