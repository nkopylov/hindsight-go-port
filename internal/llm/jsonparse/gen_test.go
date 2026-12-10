//go:build oracle

package jsonparse

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

var genWords = []string{
	"Alice", "moved", "to", "Berlin", "in", "2024", "she", "likes", "tea", "Привет", "東京", "🧠", "ü",
	"Q3", "x", "true", "null", "None", "e5", "-3", "1.5", "a,b", "a:b", "{x}", "[y]", "(z)", "\"q\"", "'s'",
	"it's", "`code`", "“smart”", "„low”", "http://x.y/z", "#tag", "//", "/*c*/", "\\n", "\\\"", "\\u00e9",
	"\\x41", "\\ud83d", "...", "_", "k-v", " ", " ", "\x1c",
}

func genText(r *rand.Rand) string {
	n := r.IntN(6)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = genWords[r.IntN(len(genWords))]
	}
	return strings.Join(parts, " ")
}

func genKey(r *rand.Rand) string {
	return []string{"facts", "what", "when", "where", "who", "why", "fact_type", "entities", "occurred_start",
		"causal_relations", "text", "type", "a", "b", "", "k k", "ключ"}[r.IntN(17)]
}

func genScalar(r *rand.Rand) string {
	switch r.IntN(8) {
	case 0:
		return []string{"null", "true", "false", "0", "-12", "1.5", "1e-05", "123456789012345678901234567890", "2.0", "1e999"}[r.IntN(10)]
	case 1:
		return fmt.Sprint(r.IntN(100000))
	default:
		return quoteJSON(genText(r))
	}
}

func quoteJSON(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			if c < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, c)
			} else {
				b.WriteRune(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func genValue(r *rand.Rand, depth int) string {
	k := r.IntN(10)
	if depth > 3 {
		k = r.IntN(5)
	}
	switch {
	case k < 5:
		return genScalar(r)
	case k < 7:
		items := make([]string, r.IntN(4))
		for i := range items {
			items[i] = genValue(r, depth+1)
		}
		return "[" + strings.Join(items, ", ") + "]"
	default:
		return genObject(r, depth+1)
	}
}

func genObject(r *rand.Rand, depth int) string {
	members := make([]string, r.IntN(5))
	for i := range members {
		members[i] = quoteJSON(genKey(r)) + ": " + genValue(r, depth)
	}
	if r.IntN(3) == 0 {
		return "{\n  " + strings.Join(members, ",\n  ") + "\n}"
	}
	return "{" + strings.Join(members, ", ") + "}"
}

func genFacts(r *rand.Rand) string {
	facts := make([]string, 1+r.IntN(3))
	for i := range facts {
		facts[i] = fmt.Sprintf(`{"what": %s, "when": %s, "fact_type": %s, "entities": [%s]}`,
			quoteJSON(genText(r)), quoteJSON(genText(r)), quoteJSON([]string{"world", "experience"}[r.IntN(2)]), quoteJSON(genText(r)))
	}
	return `{"facts": [` + strings.Join(facts, ", ") + `]}`
}

var mutationPieces = []string{
	"{", "}", "[", "]", "(", ")", ",", ":", "\"", "'", "“", "”", "„", "`", "```", "```json", "\\", "\\\\", "\\\"",
	"\n", "\r", "\t", "\x00", "\x01", "\x1f", "\x7f", " ", "#", "//", "/*", "*/", "...", "-", ".", "e", "+", "_",
	"\xed\xa0\xbd", "(", "]]", "}}", `""`, "''", "1e", "1,", ",,", `\\\"`, "[[1, 2], [3, 4]", `"a": [1, 2], [3]`,
	"true", "True", "None", "null", "x", "é", "1", "0", "\\u", "\\x", "a:", "\"k\":", ", \"k\": 1", " ",
}

func mutate(r *rand.Rand, s string) string {
	rs := []rune(s)
	for range 1 + r.IntN(4) {
		pos := 0
		if len(rs) > 0 {
			pos = r.IntN(len(rs) + 1)
		}
		switch r.IntN(4) {
		case 0, 1:
			ins := []rune(mutationPieces[r.IntN(len(mutationPieces))])
			rs = append(rs[:pos], append(ins, rs[pos:]...)...)
		case 2:
			if pos < len(rs) {
				rs = append(rs[:pos], rs[pos+1:]...)
			}
		default:
			if pos < len(rs) {
				rs[pos] = []rune(mutationPieces[r.IntN(len(mutationPieces))])[0]
			}
		}
	}
	return string(rs)
}

func rawControls(r *rand.Rand, s string) string {
	repl := []string{"\n", "\t", "\r", "\x01", "\x0b", "\x7f", "\x1f", "\x0c", "\x08"}
	var b strings.Builder
	for _, c := range s {
		if c == ' ' && r.IntN(4) == 0 {
			b.WriteString(repl[r.IntN(len(repl))])
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

func singleQuotes(s string) string { return strings.ReplaceAll(s, `"`, "'") }

func wrap(r *rand.Rand, s string) string {
	switch r.IntN(7) {
	case 0:
		return "```json\n" + s + "\n```"
	case 1:
		return "```\n" + s + "```"
	case 2:
		return "Here is the JSON:\n" + s
	case 3:
		return s + "\nLet me know if you need more."
	case 4:
		return "<think>hmm</think>\n" + s
	case 5:
		return "Sure! ```json\n" + s + "\n``` done"
	}
	return "  " + s + "\n"
}

// genCase returns a JSON-ish LLM reply: valid, fenced, truncated, with raw control characters,
// single-quoted, or randomly mutated.
func genCase(r *rand.Rand) string {
	var s string
	switch r.IntN(5) {
	case 0:
		s = genFacts(r)
	case 1:
		s = genObject(r, 0)
	case 2:
		s = genValue(r, 0)
	case 3:
		var b strings.Builder
		for range 1 + r.IntN(30) {
			b.WriteString(mutationPieces[r.IntN(len(mutationPieces))])
		}
		return b.String()
	default:
		s = genObject(r, 0)
		for range r.IntN(12) {
			s = mutate(r, s)
		}
		return s
	}
	for range 1 + r.IntN(3) {
		switch r.IntN(8) {
		case 0:
			rs := []rune(s)
			s = string(rs[:r.IntN(len(rs)+1)])
		case 1:
			s = wrap(r, s)
		case 2:
			s = rawControls(r, s)
		case 3:
			s = singleQuotes(s)
		case 4:
			s = s + []string{",", "\n" + s, ", " + s, " " + genObject(r, 0), "]", "}"}[r.IntN(6)]
		case 5:
			s = strings.Replace(s, ", ", []string{",, ", " ", ",\n// note\n", ", # c\n"}[r.IntN(4)], 1+r.IntN(3))
		default:
			s = mutate(r, s)
		}
	}
	return s
}
