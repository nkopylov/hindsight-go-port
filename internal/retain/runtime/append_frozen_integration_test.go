//go:build integration

package runtime_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/chunking"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
)

// An append keeps the stored chunks as they are, even when the chunker now cuts differently
// (upstream d8d03e044, test_append_freezes_stored_chunks.py, the engine and Postgres cases).

const frozenTail = "One more short message."

var seedDate = "2025-01-01T00:00:00+00:00"

func frozenParagraph(i int) string {
	var s []string
	for k := range 8 {
		s = append(s, fmt.Sprintf("Topic %d fact %d: the garden bed number %d gets watered on day %d.", i, k, i, k))
	}
	return strings.Join(s, " ")
}

func frozenTurns() []any {
	var turns []any
	for i := range 6 {
		ts := fmt.Sprintf("2026-03-%02dT10:00:00Z", i+1)
		turns = append(turns, item("role", "user", "content", fmt.Sprintf("How does garden bed %d work?", i), "timestamp", ts))
		turns = append(turns, item("role", "assistant", "content", strings.Repeat(frozenParagraph(i), 3), "timestamp", ts))
	}
	return turns
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type frozenCase struct {
	body                func(t *testing.T) (string, string)
	seedConfig, appConf map[string]any
	seedItem, appItem   map[string]any
	appends             int
	explicitDate        bool
}

func cfg(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

func merge(a, b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func toOrdered(m map[string]any) *pyjson.OrderedMap {
	o := pyjson.NewOrderedMap()
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			v = toOrdered(sub)
		}
		o.Set(k, v)
	}
	return o
}

type unitRow struct {
	id, chunkID string
	mentioned   time.Time
}

func (a *appendEnv) units(bankID, documentID string) []unitRow {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), "SELECT id::text, chunk_id, mentioned_at FROM "+appendSchema+
		".memory_units WHERE bank_id = $1 AND document_id = $2 AND fact_type IN ('world', 'experience')", bankID, documentID)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []unitRow
	for rows.Next() {
		var u unitRow
		if err := rows.Scan(&u.id, &u.chunkID, &u.mentioned); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, u)
	}
	return out
}

func (a *appendEnv) chunkTexts(bankID, documentID string) []string {
	a.t.Helper()
	c, err := a.e.Pool.Acquire(context.Background())
	if err != nil {
		a.t.Fatal(err)
	}
	defer c.Release()
	rows, err := c.Query(context.Background(), "SELECT chunk_text FROM "+appendSchema+
		".chunks WHERE bank_id = $1 AND document_id = $2 ORDER BY chunk_index", bankID, documentID)
	if err != nil {
		a.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			a.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func chunkIndexOf(t *testing.T, chunkID string) int {
	i := strings.LastIndex(chunkID, "_")
	n, err := strconv.Atoi(chunkID[i+1:])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAppendFreezesStoredChunksUpstream(t *testing.T) {
	plain := func(*testing.T) (string, string) {
		var ps []string
		for i := range 10 {
			ps = append(ps, frozenParagraph(i))
		}
		return strings.Join(ps, "\n\n"), frozenTail
	}
	tailTurn := func() *pyjson.OrderedMap {
		return item("role", "user", "content", frozenTail, "timestamp", "2026-04-01T10:00:00Z")
	}
	conversation := func(t *testing.T) (string, string) { return dumps(t, frozenTurns()), dumps(t, []any{tailTurn()}) }
	jsonl := func(t *testing.T) (string, string) {
		var lines []string
		for _, turn := range frozenTurns() {
			lines = append(lines, dumps(t, turn))
		}
		return strings.Join(lines, "\n"), dumps(t, tailTurn())
	}
	oneChunk := func(*testing.T) (string, string) { return frozenParagraph(0), frozenTail }
	small, large := cfg("retain_chunk_size", 1000), cfg("retain_chunk_size", 2500)
	cases := map[string]frozenCase{
		"plain_text":   {body: plain, seedConfig: small, appConf: large},
		"conversation": {body: conversation, seedConfig: small, appConf: large},
		"jsonl":        {body: jsonl, seedConfig: small, appConf: large},
		"structured_chunk_size_changes": {body: conversation,
			seedConfig: cfg("retain_chunk_size", 2500, "retain_structured_chunk_size", 1000),
			appConf:    cfg("retain_chunk_size", 2500, "retain_structured_chunk_size", 2500)},
		"strategy_sets_the_size": {body: conversation,
			seedConfig: cfg("retain_strategies", cfg("small", cfg("retain_chunk_size", 1000))),
			appConf:    cfg("retain_strategies", cfg("small", cfg("retain_chunk_size", 2500))),
			seedItem:   cfg("strategy", "small"), appItem: cfg("strategy", "small")},
		"delta_batch_of_one_chunk": {body: conversation, seedConfig: small, appConf: merge(large, cfg("retain_chunk_batch_size", 1))},
		"extraction_mode_verbatim": {body: conversation, seedConfig: merge(small, cfg("retain_extraction_mode", "verbatim")),
			appConf: merge(large, cfg("retain_extraction_mode", "verbatim"))},
		"extraction_mode_chunks": {body: conversation, seedConfig: merge(small, cfg("retain_extraction_mode", "chunks")),
			appConf: merge(large, cfg("retain_extraction_mode", "chunks"))},
		"two_appends_in_a_row": {body: conversation, seedConfig: small, appConf: large, appends: 2},
		"explicit_date_on_the_append": {body: conversation, seedConfig: small, appConf: large,
			appItem: cfg("event_date", "2026-04-01T10:00:00+00:00"), explicitDate: true},
		"one_chunk_document": {body: oneChunk, seedConfig: small, appConf: large},
	}
	envs := map[string][]string{"": nil, "no_neighbour_context": {"HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS=0"},
		"wide_neighbour_context": {"HINDSIGHT_API_RETAIN_CHUNK_CONTEXT_TOKENS=4000"}}
	for envName, env := range envs {
		a := openAppendEnv(t, env...)
		run := cases
		if envName != "" {
			run = map[string]frozenCase{envName: cases["conversation"]}
		}
		for name, c := range run {
			t.Run(name, func(t *testing.T) { runFrozenCase(t, a, name, c) })
		}
	}
}

func runFrozenCase(t *testing.T, a *appendEnv, name string, c frozenCase) {
	ctx := context.Background()
	rc := &engine.RequestContext{Internal: true}
	bankID := a.bank("append-freeze-" + strings.ReplaceAll(name, "_", "-"))
	docID := "long-conversation"
	appends := max(c.appends, 1)
	body, tail := c.body(t)
	svc := banks.New(a.e)
	if _, err := svc.UpdateConfig(ctx, rc, bankID, toOrdered(c.seedConfig)); err != nil {
		t.Fatal(err)
	}
	seed := toOrdered(merge(cfg("content", body, "document_id", docID, "event_date", seedDate), c.seedItem))
	if err := a.retain(bankID, pipeline.Item(seed)); err != nil {
		t.Fatal(err)
	}
	stored := a.chunkTexts(bankID, docID)
	before := a.units(bankID, docID)
	if len(before) == 0 {
		t.Fatal("no facts before the append")
	}
	if _, err := svc.UpdateConfig(ctx, rc, bankID, toOrdered(c.appConf)); err != nil {
		t.Fatal(err)
	}
	for n := range appends {
		was := a.chunkTexts(bankID, docID)
		it := toOrdered(merge(cfg("content", tail, "document_id", docID, "update_mode", "append"), c.appItem))
		if err := a.retain(bankID, pipeline.Item(it)); err != nil {
			t.Fatal(err)
		}
		after := a.chunkTexts(bankID, docID)
		for i := 0; i < len(was)-1; i++ {
			if i >= len(after) || after[i] != was[i] {
				t.Fatalf("append %d re-cut stored chunk %d", n+1, i)
			}
		}
		if !strings.Contains(after[len(after)-1], frozenTail) {
			t.Fatalf("append %d: the last chunk lacks the new text", n+1)
		}
	}
	if got := strings.Count(a.originalText(bankID, docID), frozenTail); got != appends {
		t.Fatalf("the document holds the tail %d times, want %d", got, appends)
	}
	after := a.units(bankID, docID)
	afterByID := map[string]unitRow{}
	for _, u := range after {
		afterByID[u.id] = u
	}
	last := len(stored) - 1
	var firstRetained time.Time
	for _, u := range before {
		au, kept := afterByID[u.id]
		if chunkIndexOf(t, u.chunkID) < last && !kept {
			t.Fatalf("fact %s of untouched chunk %s was replaced", u.id, u.chunkID)
		}
		if kept && !au.mentioned.Equal(u.mentioned) {
			t.Fatalf("kept fact %s moved from %v to %v", u.id, u.mentioned, au.mentioned)
		}
		if chunkIndexOf(t, u.chunkID) == last && (firstRetained.IsZero() || u.mentioned.Before(firstRetained)) {
			firstRetained = u.mentioned
		}
	}
	if c.explicitDate {
		return
	}
	seedAt, _ := time.Parse(time.RFC3339, seedDate)
	if d := firstRetained.Sub(seedAt); d < 0 || d >= 5*time.Second {
		t.Fatalf("the last chunk was first retained at %v", firstRetained)
	}
	beforeIDs := map[string]bool{}
	for _, u := range before {
		beforeIDs[u.id] = true
	}
	replaced := 0
	for _, u := range after {
		if beforeIDs[u.id] {
			continue
		}
		replaced++
		if d := u.mentioned.Sub(firstRetained); d < 0 || d >= 5*time.Second {
			t.Fatalf("a re-cut fact is dated %v, want about %v", u.mentioned, firstRetained)
		}
	}
	if replaced == 0 {
		t.Fatal("no fact was replaced")
	}
}

func TestChunkEndsBodyShapesUpstream(t *testing.T) {
	turn := func(role, content string) *pyjson.OrderedMap { return item("role", role, "content", content) }
	var escaped, repeated, splitTurns []any
	var sentences []string
	for i := range 60 {
		escaped = append(escaped, turn("user", fmt.Sprintf("Città %d è bella, perché?", i)))
	}
	var jl []string
	for i := range 30 {
		jl = append(jl, dumpsT(t, turn("user", strings.Repeat(fmt.Sprintf("turn %d ", i), 20)), true))
	}
	for i := range 400 {
		sentences = append(sentences, fmt.Sprintf("Sentence %d about gardens.", i))
	}
	for i := range 20 {
		repeated = append(repeated, turn("assistant", fmt.Sprintf("Step %d: ", i)+strings.Repeat("dig the bed and water it. ", 4)), turn("user", "continue"))
	}
	for i := range 4 {
		var s []string
		for k := range 80 {
			s = append(s, fmt.Sprintf("Turn %d sentence %d is unique.", i, k))
		}
		splitTurns = append(splitTurns, turn("assistant", strings.Join(s, " ")), turn("user", "continue"))
	}
	shapes := map[string]string{
		"short_last_piece_of_a_long_turn": dumpsT(t, []any{turn("user", "hi"), turn("assistant", strings.Repeat("word ", 190)+"end.")}, true),
		"escaped_non_ascii":               dumpsT(t, escaped, true),
		"raw_non_ascii":                   dumpsT(t, escaped, false),
		"jsonl":                           strings.Join(jl, "\n"),
		"plain_text":                      strings.Join(sentences, " "),
		"repeated_turns":                  dumpsT(t, repeated, true),
		"split_turns_and_repeated_turns":  dumpsT(t, splitTurns, true),
	}
	for name, body := range shapes {
		t.Run(name, func(t *testing.T) {
			chunks := chunking.ChunkText(body, 900, chunking.Options{})
			if len(chunks) <= 2 {
				t.Fatalf("%d chunks", len(chunks))
			}
			for i, ch := range chunks {
				var prev *string
				if i > 0 {
					prev = &chunks[i-1]
				}
				if got, want := pipeline.ChunkEndsBody(body, ch, prev), i == len(chunks)-1; got != want {
					t.Errorf("chunk %d of %d: ends the body %v, want %v", i, len(chunks), got, want)
				}
			}
		})
	}
}

func dumpsT(t *testing.T, v any, ascii bool) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: ascii})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
