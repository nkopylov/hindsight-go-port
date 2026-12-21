package present

import (
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

func load(t *testing.T, s string) any {
	t.Helper()
	v, err := pyjson.LoadsString(s)
	if err != nil {
		t.Fatalf("load %s: %v", s, err)
	}
	return v
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	s, err := pyjson.Dumps(v, pyjson.Options{DefaultStr: true})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func present(t *testing.T, p *Presenter, s string) any {
	t.Helper()
	out, err := p.Present(load(t, s))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func expectJSON(t *testing.T, got any, want string) {
	t.Helper()
	if g, w := dumps(t, got), dumps(t, load(t, want)); g != w {
		t.Errorf("got  %s\nwant %s", g, w)
	}
}

func observations(ids ...string) string {
	items := make([]string, len(ids))
	for i, id := range ids {
		items[i] = `{"id": "` + id + `", "text": "fact ` + id + `", "fact_type": "observation",
			"mentioned_at": "2026-03-07T12:34:56.789+00:00", "occurred_start": "2026-03-01T00:00:00+00:00",
			"occurred_end": "2026-03-01T00:00:00+00:00", "source_fact_ids": ["src-` + id + `"]}`
	}
	return `{"query": "q", "count": 1, "observations": [` + strings.Join(items, ",") + `]}`
}

func TestPortedDatesKeepTheirMinute(t *testing.T) {
	for in, want := range map[string]string{
		"2026-03-07T12:34:56.789+00:00": "2026-03-07 12:34",
		"2026-03-07T12:34:56Z":          "2026-03-07 12:34",
		"2026-03-07T12:34:56+02:00":     "2026-03-07 10:34",
	} {
		if got, err := CompactTimestamp(in, nil); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	if got, _ := CompactTimestamp(nil, nil); got != nil {
		t.Errorf("nil: %v", got)
	}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	if got, _ := CompactTimestamp("2026-03-07T12:00:00.123+00:00", berlin); got != "2026-03-07 13:00" {
		t.Errorf("berlin: %v", got)
	}
	if got, _ := CompactTimestamp("0001-01-01T00:00:00", berlin); got != "0001-01-01T00:00:00" {
		t.Errorf("placeholder: %v", got)
	}
	if _, err := CompactTimestamp("2026-13-07T12:00", nil); err == nil || err.(*pyval.Exception).Class != "ValueError" || err.Error() != "month must be in 1..12" {
		t.Errorf("month 13: %v", err)
	}
}

func TestPortedObservationIsWrittenShort(t *testing.T) {
	out := present(t, New(nil, false), observations("uuid-a"))
	expectJSON(t, out, `{"query": "q", "observations": [{"id": "o1", "text": "fact uuid-a", "mentioned_at": "2026-03-07 12:34",
		"occurred_start": "2026-03-01 00:00", "source_fact_ids": ["f1"]}]}`)
}

func TestPortedDistinctEndAndMixedTypeKept(t *testing.T) {
	out := present(t, New(nil, false), `{"memories": [{"id": "m", "text": "t", "fact_type": "experience",
		"occurred_start": "2026-03-01T00:00:00+00:00", "occurred_end": "2026-03-04T00:00:00+00:00"}]}`)
	expectJSON(t, out, `{"memories": [{"id": "f1", "text": "t", "fact_type": "experience", "occurred_start": "2026-03-01 00:00",
		"occurred_end": "2026-03-04 00:00"}]}`)
}

func TestPortedAliasesResolve(t *testing.T) {
	p := New(nil, false)
	present(t, p, observations("uuid-a", "uuid-b"))
	got := p.Resolve(load(t, `{"memory_ids": ["o2", "o1", "unknown"], "query": "o1 again", "reason": "o2"}`))
	expectJSON(t, got, `{"memory_ids": ["uuid-b", "uuid-a", "unknown"], "query": "o1 again", "reason": "o2"}`)
	got = p.Resolve(load(t, `{"answer": "o1 contradicts o2 (see [o2]); c9 and vitamin C1 are untouched", "markdown": "## o1\n\no2 supersedes o1."}`))
	expectJSON(t, got, `{"answer": "uuid-a contradicts uuid-b (see [uuid-b]); c9 and vitamin C1 are untouched",
		"markdown": "## uuid-a\n\nuuid-b supersedes uuid-a."}`)
	if got := p.ResolveText("o10 is not o1"); got != "o10 is not uuid-a" {
		t.Error(got)
	}
}

func TestPortedAliasInsideIdentifierLeftAlone(t *testing.T) {
	p := New(nil, false)
	present(t, p, `{"memories": [{"id": "fact-1", "text": "x"}, {"id": "fact-2", "text": "x"}, {"id": "fact-3", "text": "x"},
		{"id": "fact-4", "text": "x"}, {"id": "fact-5", "text": "x"}]}`)
	present(t, p, observations("uuid-a"))
	present(t, p, `{"chunks": {"bank_doc-a_0": {"chunk_text": "a"}, "bank_doc-b_0": {"chunk_text": "b"}}}`)
	for _, text := range []string{"tra64-v1-c2-ui1", "runtime tra64-v1-c2", "o1-preview", "src/c2/x", "c2.example", "ns:c2",
		"c1-c2", "ssh admin@f5-1.example.org", "f5@host", "user@f5"} {
		if got := p.ResolveText(text); got != text {
			t.Errorf("%q -> %q", text, got)
		}
	}
	got := p.Resolve(load(t, `{"answer": "Candidate tra64-v1-c2-ui1 (runtime tra64-v1-c2), cited [c2]", "markdown": "f5-2.example.org: f5"}`))
	expectJSON(t, got, `{"answer": "Candidate tra64-v1-c2-ui1 (runtime tra64-v1-c2), cited [bank_doc-b_0]", "markdown": "f5-2.example.org: fact-5"}`)
}

func TestPortedAliasFollowedByPunctuation(t *testing.T) {
	p := New(nil, false)
	present(t, p, observations("uuid-a"))
	got := p.ResolveText("o1, (o1), [o1], `o1`, o1's, o1: and o1.\n- o1")
	if want := "uuid-a, (uuid-a), [uuid-a], `uuid-a`, uuid-a's, uuid-a: and uuid-a.\n- uuid-a"; got != want {
		t.Errorf("got %q", got)
	}
}

func TestPortedAlreadyShown(t *testing.T) {
	p := New(nil, false)
	present(t, p, observations("uuid-a"))
	again := present(t, p, observations("uuid-a", "uuid-b"))
	m := again.(*pyjson.OrderedMap)
	obs, _ := m.Get("observations")
	if l := obs.([]any); len(l) != 1 || dumps(t, l[0].(*pyjson.OrderedMap).Keys()[0]) != `"id"` {
		t.Fatalf("observations %s", dumps(t, obs))
	}
	shown, _ := m.Get("already_shown")
	expectJSON(t, shown, `{"observations": ["o1"]}`)
}

func TestPortedPageReadAfterSnippet(t *testing.T) {
	p := New(nil, false)
	present(t, p, `{"mental_models": [{"id": "uuid-a", "snippet": "Alice lives in", "content_chars": 407}]}`)
	read := present(t, p, `{"mental_models": [{"id": "uuid-a", "content": "Alice lives in Berlin."}]}`)
	expectJSON(t, read, `{"mental_models": [{"id": "p1", "content": "Alice lives in Berlin."}]}`)
	again := present(t, p, `{"mental_models": [{"id": "uuid-a", "content": "Alice lives in Berlin."}]}`)
	expectJSON(t, again, `{"already_shown": {"mental_models": ["p1"]}}`)
}

func TestPortedChunks(t *testing.T) {
	out := present(t, New(nil, false), `{"memories": [], "chunks": {"bank_doc-uuid_3": {"chunk_text": "a", "chunk_index": 3, "truncated": false},
		"bank_doc-uuid_4": {"chunk_text": "b", "chunk_index": 4, "truncated": true}}}`)
	expectJSON(t, out, `{"memories": [], "chunks": {"c1": {"chunk_text": "a"}, "c2": {"chunk_text": "b", "truncated": true}}}`)
}

func TestPortedErrorPassesThrough(t *testing.T) {
	in := load(t, `{"error": "recall requires a query parameter"}`)
	out, err := New(nil, false).Present(in)
	if err != nil || out != in {
		t.Errorf("got %v %v", out, err)
	}
}

func TestPortedDropUnseenIDs(t *testing.T) {
	seen := "3f2a9c1e-0b4d-4e6f-8a1b-2c3d4e5f6a7b"
	p := New(nil, false)
	p.See("asked about 11111111-2222-4333-8444-555555555555")
	present(t, p, `{"memories": [{"id": "`+seen+`", "text": "x"}]}`)
	text := strings.ToUpper(seen) + " 11111111-2222-4333-8444-555555555555 3f2a9c1e-0000-4e6f-8a1b-2c3d4e5f6a7b"
	want := strings.ToUpper(seen) + " 11111111-2222-4333-8444-555555555555 [unverified id]"
	if got := p.DropUnseenIDs(text); got != want {
		t.Errorf("got %q", got)
	}
}

func TestPortedDropUnreadFields(t *testing.T) {
	d := load(t, `{"id": "obs-1", "text": "The deploy runs at 09:00 UTC.", "occurred_start": "2026-08-01T00:00:00Z", "tags": ["ops"],
		"source_fact_ids": ["f1", "f2"], "scores": {"semantic": 0.71}, "metadata": {"ingest_batch": "b-17"},
		"entities": ["Robert Smith"], "chunk_id": "chunk-9", "document_id": "doc-3", "context": "`+strings.Repeat("x", 250)+`"}`).(*pyjson.OrderedMap)
	expectJSON(t, DropUnreadFields(d), `{"id": "obs-1", "text": "The deploy runs at 09:00 UTC.", "occurred_start": "2026-08-01T00:00:00Z",
		"tags": ["ops"], "source_fact_ids": ["f1", "f2"], "metadata": {"ingest_batch": "b-17"}, "entities": ["Robert Smith"],
		"context": "`+strings.Repeat("x", 200)+`..."}`)
	expectJSON(t, PruneNulls(load(t, `{"a": null, "b": "", "c": [], "d": {}, "e": 0, "f": false, "g": "x"}`).(*pyjson.OrderedMap)),
		`{"e": 0, "f": false, "g": "x"}`)
}

func TestPresentDoesNotMutate(t *testing.T) {
	in := load(t, observations("uuid-a"))
	before := dumps(t, in)
	if _, err := New(nil, false).Present(in); err != nil {
		t.Fatal(err)
	}
	if after := dumps(t, in); after != before {
		t.Errorf("mutated:\n%s\n%s", before, after)
	}
}

func TestPortedSearchThatMatchedOnlySeenItemsIsNotShownAsEmpty(t *testing.T) {
	p := New(nil, false)
	present(t, p, observations("uuid-a", "uuid-b"))
	again := present(t, p, observations("uuid-b", "uuid-a")).(*pyjson.OrderedMap)
	if _, ok := again.Get("observations"); ok {
		t.Fatalf("observations listed: %s", dumps(t, again))
	}
	shown, _ := again.Get("already_shown")
	expectJSON(t, shown, `{"observations": ["o2", "o1"]}`)
}

func TestPortedSearchThatFoundNothingStillSaysSo(t *testing.T) {
	out := present(t, New(nil, false), observations()).(*pyjson.OrderedMap)
	obs, _ := out.Get("observations")
	expectJSON(t, obs, `[]`)
}

func TestPortedExpandNamesTheMemoryByTheAliasTheModelUsed(t *testing.T) {
	p := New(nil, false)
	present(t, p, observations("11111111-1111-1111-1111-111111111111"))
	out := present(t, p, `{"results": [
		{"memory_id": "11111111-1111-1111-1111-111111111111", "memory": {"id": "11111111-1111-1111-1111-111111111111",
			"text": "fact", "type": "observation", "mentioned_at": "2026-03-07T12:34:56.789+00:00"}},
		{"memory_id": "22222222-2222-2222-2222-222222222222", "memory": {"id": "22222222-2222-2222-2222-222222222222",
			"text": "raw", "type": "world"},
			"chunk": {"id": "bank_doc_0", "text": "chunk text", "index": 0, "mentioned_at": "2026-03-07T12:34:56Z"}},
		{"memory_id": "nope", "error": "Memory not found: nope"},
		{"memory_id": "11111111-1111-1111-1111-111111111111", "error": "Memory not found"}]}`).(*pyjson.OrderedMap)
	results, _ := out.Get("results")
	expectJSON(t, results, `[
		{"memory_id": "o1", "memory": {"id": "o1", "text": "fact", "type": "observation", "mentioned_at": "2026-03-07 12:34"}},
		{"memory_id": "f2", "memory": {"id": "f2", "text": "raw", "type": "world"},
			"chunk": {"id": "c1", "text": "chunk text", "index": 0, "mentioned_at": "2026-03-07 12:34"}},
		{"memory_id": "nope", "error": "Memory not found: nope"},
		{"memory_id": "o1", "error": "Memory not found"}]`)
	expectJSON(t, p.Resolve(load(t, `["o1", "f2", "c1"]`)),
		`["11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "bank_doc_0"]`)
}

func TestPortedTextOnlyPresenterShowsAMemoryAsItsTextAndDates(t *testing.T) {
	item := `{"memories": [{"id": "8b0e2f8e-0a0b-4c4c-9e9e-1a2b3c4d5e6f", "text": "Half cents round down.",
		"fact_type": "world", "entities": ["rounding", "pay"], "tags": ["source:chat"], "metadata": {"ref_id": "chat:x"},
		"context": "developer chat", "mentioned_at": "2026-12-11T03:50:55.320000+00:00", "source_fact_ids": []}]}`
	only := present(t, New(nil, true), item).(*pyjson.OrderedMap)
	l, _ := only.Get("memories")
	if got := l.([]any)[0].(*pyjson.OrderedMap).Keys(); strings.Join(got, ",") != "id,text,fact_type,mentioned_at,source_fact_ids" {
		t.Fatalf("text-only fields %v", got)
	}
	full := present(t, New(nil, false), item).(*pyjson.OrderedMap)
	l, _ = full.Get("memories")
	m := l.([]any)[0].(*pyjson.OrderedMap)
	for _, k := range []string{"entities", "tags", "metadata", "context"} {
		if _, ok := m.Get(k); !ok {
			t.Fatalf("full view lost %s", k)
		}
	}
}
