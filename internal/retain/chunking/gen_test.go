package chunking

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

var textPieces = []string{
	"a", "Z", "word", "Alice met Bob", "0", "42", " ", "  ", "\t", "\n", "\n\n", "\n\n\n", "\r\n", "\r",
	". ", "! ", "? ", "; ", ", ", ".", "!", "?", ";", ",", ".  ", "..", "!!",
	"ü", "Привет", "Straße", "İstanbul", "ς", "東京", "日本語のテキスト", "中文。", "한국어",
	"🧠", "👩‍👩‍👧", "🏳️‍🌈", "e\u0301", "\u0301", "\u00a0", "\u2028", "\u2029", "\u3000", "\u2003", "\u200b", "\ufeff",
	"\x1c", "\x1d", "\x1e", "\x1f", "\u0085", "\x0b", "\x0c", "\x00", "\x07", "\x7f",
	"{", "}", "[", "]", `"`, ":", `\`, `{"a": 1}`, "⟦hs-att:0123456789ab⟧", "⟦hs-att:deadbeefcafe⟧", "⟦hs-att:XYZ⟧",
}

func genPlain(r *rand.Rand, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(textPieces[r.IntN(len(textPieces))])
	}
	return b.String()
}

var jsonStrPieces = []string{
	"a", "hi", " ", "ü", "Привет", "東京", "🧠", "👩‍👩‍👧", "e\u0301", "\u00a0", "\u2028", ". ", "\n",
	`\n`, `\t`, `\r`, `\"`, `\\`, `/`, `\u0000`, `\u0007`, `\u001c`, `\u001f`, `\u007f`, `\u0085`, `é`,
	`\ud800`, `\udfff`, `😀`, `\ud83d`, `\ude00`, "{", "}", "[", "]", ",", ":",
}

func genJSONString(r *rand.Rand, n int) string {
	var b strings.Builder
	b.WriteByte('"')
	for range r.IntN(n + 1) {
		b.WriteString(jsonStrPieces[r.IntN(len(jsonStrPieces))])
	}
	b.WriteByte('"')
	return b.String()
}

var jsonScalars = []string{
	"null", "true", "false", "0", "-12", "1.5", "1e5", "1E400", "-1e400", "1e-05", "NaN", "Infinity", "-Infinity",
	"123456789012345678901234567890", "2.0", "0.1", "-0.0", "1.7976931348623157e308",
}

func genJSONValue(r *rand.Rand, depth int) string {
	k := r.IntN(10)
	if depth > 2 {
		k = r.IntN(6)
	}
	switch {
	case k < 3:
		return genJSONString(r, 12)
	case k < 6:
		return jsonScalars[r.IntN(len(jsonScalars))]
	case k < 8:
		parts := make([]string, r.IntN(4))
		for i := range parts {
			parts[i] = genJSONValue(r, depth+1)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return genJSONObject(r, depth+1)
	}
}

var jsonKeys = []string{`"role"`, `"content"`, `"a"`, `"a\u0000"`, `"\u0001a"`, `"a\ud800"`, `"ключ"`, `"name"`, `"ts"`}

func genJSONObject(r *rand.Rand, depth int) string {
	parts := make([]string, r.IntN(5))
	for i := range parts {
		var key string
		if r.IntN(3) == 0 {
			key = genJSONString(r, 3)
		} else {
			key = jsonKeys[r.IntN(len(jsonKeys))]
		}
		parts[i] = key + []string{": ", ":", " : "}[r.IntN(3)] + genJSONValue(r, depth)
	}
	return "{" + strings.Join(parts, []string{", ", ",", ",\n "}[r.IntN(3)]) + "}"
}

func genTurn(r *rand.Rand) string {
	role := []string{`"user"`, `"assistant"`, `"system"`}[r.IntN(3)]
	content := genJSONString(r, 40)
	switch r.IntN(6) {
	case 0:
		return genJSONObject(r, 0)
	case 1:
		return fmt.Sprintf(`{"role": %s, "content": %s, "content": %s}`, role, content, genJSONString(r, 10))
	case 2:
		return fmt.Sprintf(`{"content": %s, "role": %s, "n": %s}`, content, role, jsonScalars[r.IntN(len(jsonScalars))])
	}
	return fmt.Sprintf(`{"role": %s, "content": %s}`, role, content)
}

func genConversation(r *rand.Rand) string {
	turns := make([]string, r.IntN(7))
	for i := range turns {
		turns[i] = genTurn(r)
	}
	if r.IntN(8) == 0 && len(turns) > 0 {
		turns[r.IntN(len(turns))] = genJSONValue(r, 1)
	}
	sep := []string{", ", ",", ",\n", " , "}[r.IntN(4)]
	pad := []string{"", " ", "\n", "\t "}[r.IntN(4)]
	return pad + "[" + strings.Join(turns, sep) + "]" + pad
}

func genJSONL(r *rand.Rand) string {
	lines := make([]string, r.IntN(7))
	for i := range lines {
		switch r.IntN(12) {
		case 0:
			lines[i] = ""
		case 1:
			lines[i] = []string{" ", "\t", "\x1c", "\u00a0", "\u3000 "}[r.IntN(5)]
		case 2:
			lines[i] = genJSONValue(r, 1)
		case 3:
			lines[i] = genPlain(r, 3)
		default:
			lines[i] = genTurn(r)
		}
		if r.IntN(5) == 0 {
			lines[i] += "\r"
		}
	}
	return strings.Join(lines, []string{"\n", "\n\n", "\r\n"}[r.IntN(3)])
}

func genText(r *rand.Rand) string {
	switch r.IntN(10) {
	case 0, 1:
		return genConversation(r)
	case 2, 3:
		return genJSONL(r)
	case 4:
		return genJSONObject(r, 0)
	case 5:
		return genJSONValue(r, 0)
	}
	return genPlain(r, r.IntN(80))
}

func genMaxChars(r *rand.Rand) int {
	switch r.IntN(6) {
	case 0:
		return r.IntN(7) - 3
	case 1:
		return 20 + r.IntN(400)
	}
	return 1 + r.IntN(60)
}

func genChunkArgs(r *rand.Rand) map[string]any {
	a := map[string]any{"text": genText(r), "max_chars": genMaxChars(r)}
	if r.IntN(3) == 0 {
		a["structured_chunk_size"] = r.IntN(200)
	}
	if r.IntN(3) == 0 {
		a["max_attachments_per_chunk"] = r.IntN(4)
	}
	return a
}

func genOverflowChunk(r *rand.Rand) string {
	var s string
	switch r.IntN(6) {
	case 0:
		var b strings.Builder
		b.WriteString("[")
		for i := range 2 + r.IntN(30) {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(genTurn(r))
		}
		b.WriteString("]")
		s = b.String()
	case 1:
		s = fmt.Sprintf(`[{"role": "user", "content": %s, "n": 1}]`, genJSONString(r, 400))
	case 2:
		s = "[" + genJSONValue(r, 0) + "]"
	case 3:
		pad := strings.Repeat(" ", 500)
		s = []string{
			"[" + pad + "]",
			"[" + pad + `{"content": 7}]`,
			"[" + pad + `{"content": "x"}]`,
			"[" + pad + `{"content": ""}]`,
			"[" + pad + `"text"]`,
			`[{"content": "\ud83d\ude00\ud800` + strings.Repeat("ab", r.IntN(300)) + `", "role": "user", "content": "` + strings.Repeat("é", 260+r.IntN(5)) + `"}]`,
			"{" + pad + `"a": 1}`,
		}[r.IntN(7)]
	}
	if s == "" {
		s = genPlain(r, 50+r.IntN(400))
	}
	pad := []string{"", " ", "\n\n", "\x1c\u00a0"}[r.IntN(4)]
	return pad + s + pad
}
