package chunking

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Ports test_chunking_split_entry.py (upstream 31c52125f).

func entryDoc(v any) string { return dumps(v, true) }

func loadT(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatalf("chunk is not JSON: %v: %.80q", err, s)
	}
	return v
}

func field(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			v, _ = v.(*pyjson.OrderedMap).Get(k)
		case int:
			v = v.([]any)[k]
		}
	}
	return v
}

func obj(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func within(t *testing.T, chunks []string, limit int) {
	t.Helper()
	for _, c := range chunks {
		if runeLen(c) > limit {
			t.Fatalf("%d > %d: %.80q", runeLen(c), limit, c)
		}
	}
}

func rechunkStable(t *testing.T, chunks []string, maxChars int, opt Options) {
	t.Helper()
	for _, c := range chunks {
		if got := ChunkText(c, maxChars, opt); !slices.Equal(got, []string{c}) {
			t.Fatalf("re-chunking %.80q gave %d chunks", c, len(got))
		}
	}
}

func plainSplit(text string, limit int) []string {
	var out []string
	recursiveSplits(text, limit, separators, func(s string) bool { out = append(out, s); return true })
	return out
}

func TestLongStringTurnKeepsRoleAndTimestamp(t *testing.T) {
	content := strings.TrimSpace(strings.Repeat("The assistant recommends Postgres for this workload. ", 120))
	first := obj("role", "user", "content", "Which database?")
	turns := []any{first, obj("role", "assistant", "content", content, "timestamp", "2026-06-15T17:22:29Z")}
	chunks := ChunkText(entryDoc(turns), 1000, Options{})
	if dumps(loadT(t, chunks[0]), true) != entryDoc([]any{first}) {
		t.Fatalf("first chunk %q", chunks[0])
	}
	if len(chunks) < 3 {
		t.Fatalf("%d chunks", len(chunks))
	}
	var joined strings.Builder
	for _, c := range chunks[1:] {
		piece := loadT(t, c).([]any)
		p := piece[0].(*pyjson.OrderedMap)
		if len(piece) != 1 || !slices.Equal(p.Keys(), []string{"role", "content", "timestamp"}) ||
			field(p, "role") != "assistant" || field(p, "timestamp") != "2026-06-15T17:22:29Z" {
			t.Fatalf("piece %q", c)
		}
		joined.WriteString(field(p, "content").(string))
	}
	if joined.String() != content {
		t.Fatal("content lost")
	}
	within(t, chunks, 1000)
	rechunkStable(t, chunks, 1000, Options{})
}

func TestListContentKeepsWholeParts(t *testing.T) {
	var parts []any
	for i := range 30 {
		parts = append(parts, obj("type", "text", "text", "Part "+string(rune('0'+i%10))+": "+strings.Repeat("word ", 40)))
	}
	chunks := ChunkText(entryDoc([]any{obj("role", "assistant", "content", parts)}), 1000, Options{})
	if len(chunks) < 2 {
		t.Fatalf("%d chunks", len(chunks))
	}
	var got []any
	for i, c := range chunks {
		p := field(loadT(t, c), 0)
		content := field(p, "content").([]any)
		if field(p, "role") != "assistant" || i < len(chunks)-1 && len(content) < 2 {
			t.Fatalf("piece %q", c)
		}
		got = append(got, content...)
	}
	if dumps(got, true) != dumps(parts, true) {
		t.Fatal("parts lost or reordered")
	}
	within(t, chunks, 1000)
}

func TestNestedEnvelopeAndToolCallPathSurvive(t *testing.T) {
	code := strings.Repeat("def f():\n    return 1\n", 300)
	write := obj("type", "toolCall", "id", "functions.write:21", "name", "write",
		"arguments", obj("content", code, "path", "/repo/src/app.py"))
	line := obj("type", "message", "id", "1d908012", "timestamp", "2026-06-20T01:54:38.248Z",
		"message", obj("role", "assistant", "content", []any{obj("type", "text", "text", "Writing the file."), write}))
	doc := strings.Join([]string{entryDoc(obj("type", "session")), entryDoc(line), entryDoc(obj("type", "end"))}, "\n")
	chunks := ChunkText(doc, 1000, Options{})
	if field(loadT(t, chunks[0]), "type") != "session" || field(loadT(t, chunks[len(chunks)-1]), "type") != "end" {
		t.Fatal("first or last line changed")
	}
	var calls []any
	for _, c := range chunks[1 : len(chunks)-1] {
		p := loadT(t, c)
		if field(p, "timestamp") != "2026-06-20T01:54:38.248Z" || field(p, "id") != "1d908012" || field(p, "message", "role") != "assistant" {
			t.Fatalf("piece %q", c)
		}
		for _, part := range field(p, "message", "content").([]any) {
			if field(part, "type") == "toolCall" {
				calls = append(calls, part)
			}
		}
	}
	if len(calls) < 2 {
		t.Fatalf("%d tool calls", len(calls))
	}
	var joined strings.Builder
	for _, c := range calls {
		if field(c, "arguments", "path") != "/repo/src/app.py" || field(c, "name") != "write" {
			t.Fatalf("call %v", c)
		}
		joined.WriteString(field(c, "arguments", "content").(string))
	}
	if joined.String() != code {
		t.Fatal("arguments lost")
	}
	within(t, chunks, 1000)
	rechunkStable(t, chunks, 1000, Options{})
}

func TestHeavyEscapingNeverOverflows(t *testing.T) {
	content := strings.Repeat("She said \"no\".\n\tTab\\slash café 日本語 🙂 ", 200)
	for _, limit := range []int{200, 257, 1000} {
		chunks := ChunkText(entryDoc([]any{obj("role", "user", "content", content)}), limit, Options{})
		within(t, chunks, limit)
		var joined strings.Builder
		for _, c := range chunks {
			joined.WriteString(field(loadT(t, c), 0, "content").(string))
		}
		if joined.String() != content {
			t.Fatalf("limit %d: content lost", limit)
		}
		rechunkStable(t, chunks, limit, Options{})
	}
}

func TestSmallLimitsFallBackToPlainSplit(t *testing.T) {
	turn := obj("role", "user", "content", strings.Repeat("word ", 200))
	chunks := ChunkText(entryDoc([]any{turn}), 100, Options{})
	if !slices.Equal(chunks, plainSplit(entryDoc(turn), 100)) {
		t.Fatal("not the plain text split")
	}
	within(t, chunks, 100)
}

func TestSingleJSONObjectIsSplitIntoObjects(t *testing.T) {
	content := strings.Repeat("a single object ", 300)
	chunks := ChunkText(entryDoc(obj("role", "user", "timestamp", "2026-01-01T00:00:00Z", "content", content)), 1000, Options{})
	if len(chunks) < 2 {
		t.Fatalf("%d chunks", len(chunks))
	}
	var joined strings.Builder
	for _, c := range chunks {
		p := loadT(t, c)
		if field(p, "role") != "user" || field(p, "timestamp") != "2026-01-01T00:00:00Z" {
			t.Fatalf("piece %q", c)
		}
		joined.WriteString(field(p, "content").(string))
	}
	if joined.String() != content {
		t.Fatal("content lost")
	}
	within(t, chunks, 1000)
}

func TestStructuredLimitBelowChunkSizeBoundsPieces(t *testing.T) {
	chunks := ChunkText(entryDoc([]any{obj("role", "user", "content", strings.Repeat("sentence here. ", 200))}), 3000,
		Options{StructuredChunkSize: intp(500)})
	within(t, chunks, 500)
	for _, c := range chunks {
		if field(loadT(t, c), 0, "role") != "user" {
			t.Fatalf("piece %q", c)
		}
	}
}

func TestEnvelopeTooBigFallsBackToPlainSplit(t *testing.T) {
	turn := obj("role", "user", "note", strings.Repeat("n", 400), "content", strings.Repeat("c", 3000))
	if got := ChunkText(entryDoc([]any{turn}), 1000, Options{}); !slices.Equal(got, plainSplit(dumps(turn, false), 1000)) {
		t.Fatal("not the plain text split")
	}
}

func TestEntriesThatFitAreUnchanged(t *testing.T) {
	doc := entryDoc([]any{obj("role", "user", "content", "short"), obj("role", "assistant", "content", "also short")})
	if got := ChunkText(doc, 1000, Options{}); !slices.Equal(got, []string{doc}) {
		t.Fatalf("got %q", got)
	}
}

func TestNoPieceOverflowsAndNothingIsLost(t *testing.T) {
	alphabet := []string{"word ", "\n", "\n\n", ". ", `"`, `\`, "\t", "é", "日", "🙂", strings.Repeat("x", 30)}
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 0))
		var b strings.Builder
		for range 200 + rng.IntN(1801) {
			b.WriteString(alphabet[rng.IntN(len(alphabet))])
		}
		content := b.String()
		rs := []rune(content)
		useParts := rng.Float64() < 0.5
		var body any = content
		if useParts {
			var parts []any
			for i := 0; i < len(rs); i += 300 {
				parts = append(parts, obj("type", "text", "text", string(rs[i:min(i+300, len(rs))])))
			}
			body = parts
		}
		maxChars := []int{800, 1000, 3000}[rng.IntN(3)]
		var opt Options
		structuredLimit := maxChars
		if pick := rng.IntN(4); pick > 0 {
			structuredLimit = []int{maxChars / 2, maxChars, maxChars * 3}[pick-1]
			opt.StructuredChunkSize = intp(structuredLimit)
		}
		doc := dumps([]any{obj("role", "assistant", "content", body, "timestamp", "2026-03-01T10:00:00Z")}, false)
		chunks := ChunkText(doc, maxChars, opt)
		if runeLen(doc) > max(maxChars, structuredLimit) {
			within(t, chunks, min(structuredLimit, maxChars))
		} else if len(chunks) != 1 {
			t.Fatalf("seed %d: a document that fits gave %d chunks", seed, len(chunks))
		}
		rechunkStable(t, chunks, maxChars, opt)
		var joined strings.Builder
		for _, c := range chunks {
			p := field(loadT(t, c), 0)
			if field(p, "role") != "assistant" || field(p, "timestamp") != "2026-03-01T10:00:00Z" {
				t.Fatalf("seed %d: piece %q", seed, c)
			}
			if useParts {
				for _, part := range field(p, "content").([]any) {
					joined.WriteString(field(part, "text").(string))
				}
			} else {
				joined.WriteString(field(p, "content").(string))
			}
		}
		if joined.String() != content {
			t.Fatalf("seed %d: content lost", seed)
		}
	}
}
