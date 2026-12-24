package mock

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

const (
	maxFacts          = 10
	maxEntities       = 5
	minSentenceRunes  = 10
	fallbackFactRunes = 200
)

// userText is a user message's text, without its attachments.
func userText(m llm.Message) string {
	if m.Parts == nil {
		return m.Content
	}
	var texts []string
	for _, p := range m.Parts {
		part, ok := p.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		if kind, _ := part.Get("type"); kind == "text" {
			v, _ := part.Get("text")
			s, _ := v.(string)
			texts = append(texts, s)
		}
	}
	return strings.Join(texts, " ")
}

func firstUserText(msgs []llm.Message) string {
	for _, m := range msgs {
		if m.Role == "user" {
			return userText(m)
		}
	}
	return ""
}

// BuildFacts is the canned fact extraction reply: one world fact per sentence of the first user
// message (at most 10), each with up to 5 capitalised words as entities.
func BuildFacts(msgs []llm.Message) *pyjson.OrderedMap {
	text := firstUserText(msgs)
	var sentences []string
	for _, s := range splitSentences(text) {
		if s = pyfmt.Strip(s); utf8.RuneCountInString(s) > minSentenceRunes {
			sentences = append(sentences, s)
		}
	}
	if len(sentences) == 0 {
		s := "mock fact"
		if text != "" {
			s = pyfmt.Slice(text, 0, fallbackFactRunes)
		}
		sentences = []string{s}
	}
	facts := []any{}
	for _, s := range sentences[:min(len(sentences), maxFacts)] {
		entities := []any{}
		seen := map[string]bool{}
		for _, w := range capitalizedWords(s) {
			if !seen[w] && len(entities) < maxEntities {
				seen[w] = true
				e := pyjson.NewOrderedMap()
				e.Set("text", w)
				entities = append(entities, e)
			}
		}
		f := pyjson.NewOrderedMap()
		f.Set("what", s)
		f.Set("when", "N/A")
		f.Set("where", "N/A")
		f.Set("who", "N/A")
		f.Set("why", "N/A")
		f.Set("fact_kind", "conversation")
		f.Set("fact_type", "world")
		f.Set("entities", entities)
		facts = append(facts, f)
	}
	out := pyjson.NewOrderedMap()
	out.Set("facts", facts)
	return out
}

// splitSentences is re.split(r"(?<=\.)\s+|\n+", text).
func splitSentences(text string) []string {
	var parts []string
	start, prevDot := 0, false
	for i := 0; i < len(text); {
		r, w := utf8.DecodeRuneInString(text[i:])
		if prevDot && pyre.IsSpace(r) || r == '\n' {
			j := i + w
			for j < len(text) {
				r2, w2 := utf8.DecodeRuneInString(text[j:])
				if prevDot && !pyre.IsSpace(r2) || !prevDot && r2 != '\n' {
					break
				}
				j += w2
			}
			parts = append(parts, text[start:i])
			start, i, prevDot = j, j, false
			continue
		}
		prevDot = r == '.'
		i += w
	}
	return append(parts, text[start:])
}

// capitalizedWords is re.findall(r"\b[A-Z][a-z]+\b", s) with Python's Unicode word boundary.
func capitalizedWords(s string) []string {
	var out []string
	prevWord := false
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if !prevWord && r >= 'A' && r <= 'Z' {
			j := i + 1
			for j < len(s) && s[j] >= 'a' && s[j] <= 'z' {
				j++
			}
			if j > i+1 {
				if next, _ := utf8.DecodeRuneInString(s[j:]); j == len(s) || !pyre.IsWord(next) {
					out = append(out, s[i:j])
					i, prevWord = j, true
					continue
				}
			}
		}
		prevWord = pyre.IsWord(r)
		i += w
	}
	return out
}

// BuildConsolidation is the canned consolidation reply: one new "lasting" observation per
// "[F<n>] text" line of the first user message, validated by the response model.
func BuildConsolidation(msgs []llm.Message, format llm.ResponseFormat) (any, error) {
	entries := []any{}
	for _, l := range factLines(firstUserText(msgs)) {
		e := pyjson.NewOrderedMap()
		e.Set("fact_id", l[0])
		e.Set("kind", "lasting")
		e.Set("adds", "yes")
		e.Set("new", []any{pyfmt.Strip(l[1])})
		entries = append(entries, e)
	}
	in := pyjson.NewOrderedMap()
	in.Set("facts", entries)
	return validate(format, in)
}

func validate(format llm.ResponseFormat, in *pyjson.OrderedMap) (any, error) {
	m, ok := format.(Model)
	if !ok {
		return nil, fmt.Errorf("mock: response format %s cannot validate a value", format.FormatName())
	}
	return m.Validate(in)
}

// factLines is re.findall(r"^\[(F\d+)\]\s*(.+?)(?:\n|$)", text, re.MULTILINE).
func factLines(text string) [][2]string {
	var out [][2]string
	for pos := 0; pos < len(text); {
		if id, body, end, ok := factLineAt(text, pos); ok {
			out = append(out, [2]string{id, body})
			pos = end
			continue
		}
		nl := indexByte(text, pos, '\n')
		if nl < 0 {
			break
		}
		pos = nl + 1
	}
	return out
}

func indexByte(s string, from int, c byte) int {
	for i := from; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func factLineAt(text string, p int) (id, body string, end int, ok bool) {
	if p+1 >= len(text) || text[p] != '[' || text[p+1] != 'F' {
		return "", "", 0, false
	}
	i := p + 2
	for i < len(text) {
		r, w := utf8.DecodeRuneInString(text[i:])
		if !pyre.IsDigit(r) {
			break
		}
		i += w
	}
	if i == p+2 || i >= len(text) || text[i] != ']' {
		return "", "", 0, false
	}
	id = text[p+1 : i]
	i++
	var spaces []int
	for i < len(text) {
		r, w := utf8.DecodeRuneInString(text[i:])
		if !pyre.IsSpace(r) {
			break
		}
		spaces = append(spaces, i)
		i += w
	}
	q := i
	if q == len(text) {
		q = -1
		for k := len(spaces) - 1; k >= 0; k-- {
			if text[spaces[k]] != '\n' {
				q = spaces[k]
				break
			}
		}
		if q < 0 {
			return "", "", 0, false
		}
	}
	_, w := utf8.DecodeRuneInString(text[q:])
	r := q + w
	for r < len(text) && text[r] != '\n' {
		r++
	}
	end = r
	if r < len(text) {
		end++
	}
	return id, text[q:r], end, true
}
