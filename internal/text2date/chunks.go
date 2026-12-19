package text2date

import (
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

func byteLen(s string) int { return len(utf8Replace(s)) }

func sentenceEnd(r rune) bool { return strings.ContainsRune(".!?。！？\n", r) }

// splitSentences is filter(None, runtime._SENTENCE_END.split(text)) with
// _SENTENCE_END = (?<=[.!?。！？\n])\s*, empty matches included as re.split makes them.
func splitSentences(text string) []string {
	rs := []rune(text)
	var out []string
	last, start, mustAdvance := 0, 0, false
	for {
		i, j := -1, -1
		for pos := start; pos <= len(rs); pos++ {
			if pos == 0 || !sentenceEnd(rs[pos-1]) {
				continue
			}
			end := pos
			for end < len(rs) && pyre.IsSpace(rs[end]) {
				end++
			}
			if mustAdvance && pos == start && end == pos {
				continue
			}
			i, j = pos, end
			break
		}
		if i < 0 {
			break
		}
		if s := string(rs[last:i]); s != "" {
			out = append(out, s)
		}
		mustAdvance = j == i
		last, start = j, j
	}
	if s := string(rs[last:]); s != "" {
		out = append(out, s)
	}
	return out
}

// Chunks is runtime._chunks: whole sentences packed into pieces of at most MaxBytes; a longer
// sentence is cut, at a space when there is one in its last three quarters.
func Chunks(text string) []string {
	if byteLen(text) <= MaxBytes {
		return []string{text}
	}
	var pieces []string
	cur := ""
	for _, sentence := range splitSentences(text) {
		for byteLen(sentence) > MaxBytes {
			b := utf8Replace(sentence)[:MaxBytes]
			for len(b) > 0 && !utf8.Valid(b) {
				b = b[:len(b)-1]
			}
			head := []rune(string(b))
			if containsSpace(head[min(len(head), MaxBytes/4):]) {
				head = head[:lastSpace(head)]
			}
			for _, p := range []string{cur, string(head)} {
				if p != "" {
					pieces = append(pieces, p)
				}
			}
			cur = ""
			sentence = pyfmt.LStrip(string([]rune(sentence)[len(head):]))
		}
		if cur != "" && byteLen(cur+" "+sentence) > MaxBytes {
			pieces = append(pieces, cur)
			cur = sentence
		} else {
			cur = pyfmt.Strip(cur + " " + sentence)
		}
	}
	if cur != "" {
		pieces = append(pieces, cur)
	}
	return pieces
}

func containsSpace(rs []rune) bool {
	for _, r := range rs {
		if r == ' ' {
			return true
		}
	}
	return false
}

func lastSpace(rs []rune) int {
	for i := len(rs) - 1; i >= 0; i-- {
		if rs[i] == ' ' {
			return i
		}
	}
	return -1
}
