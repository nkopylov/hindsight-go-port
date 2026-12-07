package split

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

var textPieces = []string{
	"a", "Z", "word", "Alice met Bob", "0", "42", " ", "  ", "\t", "\n", "\n\n", "\n\n\n", "\r\n",
	". ", "! ", "? ", "; ", ", ", ".", "..", "The quarterly review covered revenue. ", "Maria said so. ",
	"ü", "Привет, мир. ", "Straße", "İstanbul", "東京", "日本語のテキスト。", "🧠", "👩‍👩‍👧", "é",
	" ", " ", "　", "\ufeff", "\x1c", "\x1f", "\u0085", "\x00", "\x07", "\x7f",
	"{", "}", "[", "]", `"`, ":", `\`, `{"a": 1}`, `[{"role": "user", "content": "x"}]`,
	"⟦hs-att:0123456789ab⟧", "⟦hs-att:deadbeefcafe⟧",
	"sk-proj-abcdefghijklmnopqrstuvwxyz0123456789 ", "ghp_abcdefghijklmnopqrstuvwxyz0123456789 ",
	"4111 1111 1111 1111 ", "123e4567-e89b-12d3-a456-426614174000 ", "AKIAIOSFODNN7EXAMPLE ",
}

func genPlain(r *rand.Rand, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(textPieces[r.IntN(len(textPieces))])
	}
	return b.String()
}

var jsonStrPieces = []string{
	"a", "hi", " ", "ü", "Привет", "東京", "🧠", ". ", "\n", `\n`, `\t`, `\"`, `\\`, `\u0000`, `\u001c`,
	"Alice met Bob. ", "The deployment slipped. ",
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

var jsonScalars = []string{"null", "true", "false", "0", "-12", "1.5", "1e5", "NaN", "Infinity", "123456789012345678901234567890"}

func genTurn(r *rand.Rand) string {
	role := []string{`"user"`, `"assistant"`}[r.IntN(2)]
	switch r.IntN(8) {
	case 0:
		return jsonScalars[r.IntN(len(jsonScalars))]
	case 1:
		return fmt.Sprintf(`{"content": %s, "role": %s, "n": %s}`, genJSONString(r, 30), role, jsonScalars[r.IntN(len(jsonScalars))])
	case 2:
		return "{}"
	}
	return fmt.Sprintf(`{"role": %s, "content": %s}`, role, genJSONString(r, 30))
}

func genConversation(r *rand.Rand) string {
	turns := make([]string, r.IntN(12))
	for i := range turns {
		turns[i] = genTurn(r)
	}
	sep := []string{", ", ",", ",\n"}[r.IntN(3)]
	pad := []string{"", " ", "\n"}[r.IntN(3)]
	return pad + "[" + strings.Join(turns, sep) + "]" + pad
}

func genJSONL(r *rand.Rand) string {
	lines := make([]string, r.IntN(10))
	for i := range lines {
		switch r.IntN(10) {
		case 0:
			lines[i] = ""
		case 1:
			lines[i] = genPlain(r, 3)
		case 2:
			lines[i] = " "
		default:
			lines[i] = genTurn(r)
		}
	}
	return strings.Join(lines, []string{"\n", "\n\n", "\r\n"}[r.IntN(3)])
}

func genText(r *rand.Rand) string {
	switch r.IntN(10) {
	case 0, 1:
		return genConversation(r)
	case 2:
		return genJSONL(r)
	case 3:
		return ""
	}
	return genPlain(r, r.IntN(120))
}

var docIDs = []any{"d1", "d2", "", nil}

var itemKeys = []string{"content", "document_id", "update_mode", "context", "tags", "metadata", "event_date"}

func genItem(r *rand.Rand) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for _, i := range r.Perm(len(itemKeys)) {
		k := itemKeys[i]
		if k != "content" && r.IntN(2) == 0 || k == "content" && r.IntN(20) == 0 {
			continue
		}
		switch k {
		case "content":
			if r.IntN(25) == 0 {
				m.Set(k, nil)
			} else {
				m.Set(k, genText(r))
			}
		case "document_id":
			m.Set(k, docIDs[r.IntN(len(docIDs))])
		case "update_mode":
			m.Set(k, []any{"append", "append", "replace", nil}[r.IntN(4)])
		case "context":
			m.Set(k, genPlain(r, 2))
		case "tags":
			m.Set(k, []any{"t1", "Тег"})
		case "metadata":
			md := pyjson.NewOrderedMap()
			md.Set("k", "v")
			m.Set(k, md)
		case "event_date":
			m.Set(k, "2024-03-01T10:00:00+01:00")
		}
	}
	return m
}

func genContents(r *rand.Rand) []any {
	out := make([]any, r.IntN(6))
	for i := range out {
		out[i] = genItem(r)
	}
	return out
}

func genTokensPerBatch(r *rand.Rand) int {
	switch r.IntN(8) {
	case 0:
		return r.IntN(4) - 2
	case 1:
		return 100 + r.IntN(400)
	}
	return 1 + r.IntN(60)
}

func genChunkSize(r *rand.Rand) int {
	switch r.IntN(6) {
	case 0:
		return 1 + r.IntN(5)
	case 1:
		return 100 + r.IntN(400)
	}
	return 5 + r.IntN(80)
}

func genAppendBase(r *rand.Rand) any {
	if r.IntN(3) == 0 {
		return nil
	}
	m := pyjson.NewOrderedMap()
	for _, k := range []string{"d1", "d2", ""} {
		switch r.IntN(4) {
		case 0:
		case 1:
			m.Set(k, "")
		case 2:
			m.Set(k, genConversation(r))
		default:
			m.Set(k, genPlain(r, r.IntN(20)))
		}
	}
	return m
}

func setChunking(r *rand.Rand, a *pyjson.OrderedMap) {
	a.Set("chunk_size", genChunkSize(r))
	if r.IntN(3) == 0 {
		a.Set("structured_chunk_size", r.IntN(200))
	}
	if r.IntN(3) == 0 {
		a.Set("max_attachments_per_chunk", r.IntN(4))
	}
}

func counter() Counter {
	enc, err := tokenizer.Get(tokenizer.Default)
	if err != nil {
		panic(err)
	}
	return enc.Count
}
