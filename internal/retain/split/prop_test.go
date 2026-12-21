package split

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/memorydefense"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"pgregory.net/rapid"
)

type propCase struct {
	contents []Item
	budget   int
	c        Chunking
	base     map[string]string
}

func drawCase(t *rapid.T) propCase {
	seed := rapid.Uint64().Draw(t, "seed")
	r := rand.New(rand.NewPCG(seed, seed))
	var items []Item
	for _, x := range genContents(r) {
		items = append(items, x.(Item))
	}
	a := pyjson.NewOrderedMap()
	setChunking(r, a)
	cs, _ := a.Get("chunk_size")
	c := Chunking{ChunkSize: cs.(int), MaxAttachmentsPerChunk: 8}
	if v, ok := a.Get("structured_chunk_size"); ok {
		n := v.(int)
		c.StructuredChunkSize = &n
	}
	if v, ok := a.Get("max_attachments_per_chunk"); ok {
		c.MaxAttachmentsPerChunk = v.(int)
	}
	var base map[string]string
	if b, ok := genAppendBase(r).(*pyjson.OrderedMap); ok {
		base = map[string]string{}
		for k, v := range b.All() {
			base[k] = v.(string)
		}
	}
	return propCase{items, genTokensPerBatch(r), c, base}
}

func TestPropRawSubBatches(t *testing.T) {
	count := counter()
	rapid.Check(t, func(t *rapid.T) {
		pc := drawCase(t)
		batches := slices.Collect(IterRawSubBatches(pc.contents, pc.budget, pc.c, pc.base, count))

		wantChunks, gotChunks := 0, 0
		for _, it := range pc.contents {
			wantChunks += len(pc.c.chunkText(contentOf(it)))
		}
		var origins []int
		rebuilt := map[int][]string{}
		for _, b := range batches {
			gotChunks += b.ChunkCount
			origins = append(origins, b.Origins...)
			if len(b.Contents) > 1 {
				tokens := 0
				for _, it := range b.Contents {
					tokens += count(contentOf(it))
				}
				if tokens > pc.budget {
					t.Fatalf("multi-item sub-batch of %d tokens over budget %d", tokens, pc.budget)
				}
			}
			if b.ItemBody != nil {
				slice := contentOf(b.Contents[0])
				if b.ChunkCount == 1 {
					rebuilt[b.Origins[0]] = append(rebuilt[b.Origins[0]], slice)
				} else {
					rebuilt[b.Origins[0]] = append(rebuilt[b.Origins[0]], pc.c.chunkText(slice)...)
				}
			}
		}
		if gotChunks != wantChunks {
			t.Fatalf("chunk counts sum to %d, items have %d chunks", gotChunks, wantChunks)
		}
		// An item without chunks yields no sub-batch when the request is split.
		seen := slices.Compact(slices.Clone(origins))
		for i, it := range pc.contents {
			if !slices.Contains(seen, i) && len(pc.c.chunkText(contentOf(it))) > 0 {
				t.Fatalf("origins %v miss item %d", origins, i)
			}
		}
		if !slices.IsSorted(origins) || len(seen) > 0 && (seen[0] < 0 || seen[len(seen)-1] >= len(pc.contents)) {
			t.Fatalf("origins %v are not in order within 0..%d", origins, len(pc.contents)-1)
		}
		for idx, chunks := range rebuilt {
			if want := pc.c.chunkText(contentOf(pc.contents[idx])); !slices.Equal(chunks, want) {
				t.Fatalf("item %d slices re-chunk to %q, want %q", idx, chunks, want)
			}
		}
	})
}

func TestPropSubBatchIndices(t *testing.T) {
	count := counter()
	rapid.Check(t, func(t *rapid.T) {
		pc := drawCase(t)
		raw := slices.Collect(IterRawSubBatches(pc.contents, pc.budget, pc.c, pc.base, count))
		i := 0
		for sb, err := range IterSubBatches(pc.contents, pc.budget, pc.c, Screen{}, pc.base, count) {
			if err != nil {
				t.Fatal(err)
			}
			i++
			if sb.Index != i || sb.IsLast != (i == len(raw)) || sb.ChunkCount != raw[i-1].ChunkCount {
				t.Fatalf("sub-batch %d of %d: index %d, is_last %v", i, len(raw), sb.Index, sb.IsLast)
			}
			want := raw[i-1].ItemBody
			if want != nil && raw[i-1].AppendBase != nil && *raw[i-1].AppendBase != "" {
				w := AppendDocumentBody(*raw[i-1].AppendBase, *want)
				want = &w
			}
			if (sb.DocumentBody == nil) != (want == nil) || sb.DocumentBody != nil && sb.DocumentBody.Text != *want {
				t.Fatalf("sub-batch %d body differs from the raw body", i)
			}
		}
		if i != len(raw) {
			t.Fatalf("%d sub-batches, %d raw", i, len(raw))
		}
	})
}

func TestPropAsyncChildren(t *testing.T) {
	count := counter()
	rapid.Check(t, func(t *rapid.T) {
		pc := drawCase(t)
		children := SplitContentsIntoAsyncChildren(pc.contents, pc.budget, count)
		var flat []Item
		for _, c := range children {
			if len(c) == 0 {
				t.Fatal("empty child")
			}
			if len(c) > 1 {
				tokens := 0
				for _, it := range c {
					tokens += count(contentOf(it))
				}
				if tokens > pc.budget {
					t.Fatalf("multi-item child of %d tokens over budget %d", tokens, pc.budget)
				}
			}
			flat = append(flat, c...)
		}
		if !slices.Equal(flat, pc.contents) {
			t.Fatal("children do not concatenate to the input")
		}
	})
}

func TestRedactorRequired(t *testing.T) {
	md, err := pyjson.LoadsString(`{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RedactDocumentBody("x", Screen{MemoryDefense: md}); err != ErrNoRedactor {
		t.Fatalf("err = %v, want ErrNoRedactor", err)
	}
	got, err := RedactDocumentBody("x", Screen{MemoryDefense: md, ApplyRedaction: func(s string, ex []string) string { return "[" + s + "]" }})
	if err != nil || got != "[x]" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// TestScreeningAnAppendRedactsOnlyTheTail ports test_screening_an_append_redacts_only_the_tail
// (upstream a047b408e, #7269).
func TestScreeningAnAppendRedactsOnlyTheTail(t *testing.T) {
	md, err := pyjson.LoadsString(`{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	s := Screen{MemoryDefense: md, ApplyRedaction: func(c string, ex []string) string { return memorydefense.ApplyRedaction(c, ex).Content }}
	old, fresh := "ghp_"+strings.Repeat("O", 36), "xoxb-"+strings.Repeat("N", 20)
	for name, pair := range map[string][2]string{
		"text": {"old token " + old, "new token " + fresh},
		"json": {`[{"content": "old token ` + old + `"}]`, `[{"content": "new token ` + fresh + `"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			stored := pair[0]
			got, err := ScreenDocumentBody(pair[1], &stored, s)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got.Text, old) || strings.Contains(got.Text, "xoxb-") || !strings.Contains(got.Text, "[REDACTED:slack_token]") {
				t.Fatalf("screened %q", got.Text)
			}
			if want := AppendDocumentBody(stored, s.ApplyRedaction(pair[1], nil)); got.Text != want {
				t.Fatalf("screened %q, want the stored body with the redacted tail %q", got.Text, want)
			}
		})
	}
}
