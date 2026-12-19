//go:build oracle

package split

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

type raised struct{ class string }

func canon(t testing.TB, v any) string {
	if r, ok := v.(raised); ok {
		return "raised " + r.class
	}
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatalf("dumps: %v", err)
	}
	return s
}

func pythonCanon(t testing.TB, res oracle.Result) string {
	if res.Err != nil {
		return "raised " + res.Err.Class
	}
	v, err := pyjson.Loads(res.Raw)
	if err != nil {
		t.Fatalf("oracle result %s: %v", res.Raw, err)
	}
	return canon(t, v)
}

func getInt(a *pyjson.OrderedMap, k string, def int) int {
	v, ok := a.Get(k)
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	}
	panic("not an int: " + k)
}

func getIntPtr(a *pyjson.OrderedMap, k string) *int {
	if v, ok := a.Get(k); !ok || v == nil {
		return nil
	}
	n := getInt(a, k, 0)
	return &n
}

func getStrings(a *pyjson.OrderedMap, k string) []string {
	v, _ := a.Get(k)
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func getItems(a *pyjson.OrderedMap) []Item {
	v, _ := a.Get("contents")
	var out []Item
	for _, x := range v.([]any) {
		out = append(out, x.(*pyjson.OrderedMap))
	}
	return out
}

func getBase(a *pyjson.OrderedMap) map[string]string {
	v, _ := a.Get("append_base_text")
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil
	}
	out := map[string]string{}
	for k, x := range m.All() {
		out[k] = x.(string)
	}
	return out
}

func chunkingOf(a *pyjson.OrderedMap) Chunking {
	return Chunking{ChunkSize: getInt(a, "chunk_size", 0), StructuredChunkSize: getIntPtr(a, "structured_chunk_size"), MaxAttachmentsPerChunk: getInt(a, "max_attachments_per_chunk", 8)}
}

func om(kv ...any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for i := 0; i < len(kv); i += 2 {
		m.Set(kv[i].(string), kv[i+1])
	}
	return m
}

func itemsJSON(items []Item) []any {
	out := []any{}
	for _, it := range items {
		out = append(out, it)
	}
	return out
}

func intsJSON(xs []int) []any {
	out := []any{}
	for _, x := range xs {
		out = append(out, x)
	}
	return out
}

func strsJSON(xs []string) []any {
	out := []any{}
	for _, x := range xs {
		out = append(out, x)
	}
	return out
}

func strPtrJSON(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

type target struct {
	fn    string
	gen   func(r *rand.Rand) *pyjson.OrderedMap
	local func(t testing.TB, pool *oracle.Pool, a *pyjson.OrderedMap) any
}

func redactor(t testing.TB, pool *oracle.Pool) func(string, []string) string {
	return func(content string, exclude []string) string {
		var res struct {
			Content string `json:"content"`
		}
		if err := pool.CallInto(context.Background(), "defense.apply_redaction", map[string]any{"content": content, "exclude": exclude}, &res); err != nil {
			t.Fatalf("apply_redaction: %v", err)
		}
		return res.Content
	}
}

var policies = []string{
	`null`,
	`{}`,
	`{"enabled": false, "rules": [{"on": "sensitive_data", "action": "redact"}]}`,
	`{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact"}]}`,
	`{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact", "exclude": ["credit_card", "openai_key"]}]}`,
	`{"enabled": true, "rules": [{"on": "prompt_injection", "action": "block"}, {"on": "sensitive_data", "action": "block", "exclude": ["github_token"]}]}`,
	`{"enabled": true, "rules": [{"on": "prompt_injection", "action": "block"}]}`,
	`{"enabled": 1, "rules": null}`,
	`{"enabled": true, "rules": [{"on": "", "action": "redact"}]}`,
	`{"enabled": true, "rules": [{"on": "sensitive_data", "action": "redact", "exclude": ["nope"]}]}`,
	`{"enabled": true, "rules": "ab"}`,
	`{"enabled": true, "rules": [{"on": "x", "action": ["redact"]}]}`,
}

func genSubBatchArgs(r *rand.Rand) *pyjson.OrderedMap {
	a := om("contents", genContents(r), "tokens_per_batch", genTokensPerBatch(r))
	setChunking(r, a)
	if b := genAppendBase(r); b != nil {
		a.Set("append_base_text", b)
	}
	return a
}

func genRun(r *rand.Rand, a *pyjson.OrderedMap) (string, []string) {
	text := genText(r)
	chunks := chunkingOf(a).chunkText(text)
	if len(chunks) == 0 {
		chunks = []string{genPlain(r, 2)}
	}
	i := r.IntN(len(chunks))
	j := i + 1 + r.IntN(len(chunks)-i)
	run := slices.Clone(chunks[i:j])
	if r.IntN(8) == 0 {
		run[r.IntN(len(run))] = genPlain(r, 3)
	}
	return text, run
}

func runeToByte(s string, cp int) int {
	n := 0
	for i := range s {
		if n == cp {
			return i
		}
		n++
	}
	return len(s) + cp - n
}

var targets = []target{
	{
		fn:  "retain.iter_raw_sub_batches",
		gen: genSubBatchArgs,
		local: func(t testing.TB, _ *oracle.Pool, a *pyjson.OrderedMap) any {
			out := []any{}
			for b := range IterRawSubBatches(getItems(a), getInt(a, "tokens_per_batch", 0), chunkingOf(a), getBase(a), counter()) {
				out = append(out, om("contents", itemsJSON(b.Contents), "origins", intsJSON(b.Origins), "item_body", strPtrJSON(b.ItemBody), "chunk_count", b.ChunkCount, "append_base", strPtrJSON(b.AppendBase)))
			}
			return out
		},
	},
	{
		fn: "retain.iter_sub_batches",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			a := genSubBatchArgs(r)
			p, err := pyjson.LoadsString(policies[r.IntN(len(policies))])
			if err != nil {
				panic(err)
			}
			if p != nil {
				a.Set("memory_defense", p)
			}
			return a
		},
		local: func(t testing.TB, pool *oracle.Pool, a *pyjson.OrderedMap) any {
			md, _ := a.Get("memory_defense")
			s := Screen{MemoryDefense: md, ApplyRedaction: redactor(t, pool)}
			out := []any{}
			for b, err := range IterSubBatches(getItems(a), getInt(a, "tokens_per_batch", 0), chunkingOf(a), s, getBase(a), counter()) {
				if err != nil {
					var pe *pyval.Exception
					if !errors.As(err, &pe) {
						t.Fatalf("unexpected error %v", err)
					}
					return raised{pe.Class}
				}
				var body any
				if b.DocumentBody != nil {
					body = om("text", b.DocumentBody.Text, "content_hash", b.DocumentBody.ContentHash)
				}
				out = append(out, om("contents", itemsJSON(b.Contents), "origins", intsJSON(b.Origins), "document_body", body, "chunk_count", b.ChunkCount, "index", b.Index, "is_last", b.IsLast))
			}
			return out
		},
	},
	{
		fn: "retain.split_contents_into_async_children",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			return om("contents", genContents(r), "tokens_per_batch", genTokensPerBatch(r))
		},
		local: func(t testing.TB, _ *oracle.Pool, a *pyjson.OrderedMap) any {
			out := []any{}
			for _, c := range SplitContentsIntoAsyncChildren(getItems(a), getInt(a, "tokens_per_batch", 0), counter()) {
				out = append(out, itemsJSON(c))
			}
			return out
		},
	},
	{
		fn: "retain.pack_native_chunks",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			return om("chunks", strsJSON(Chunking{ChunkSize: genChunkSize(r), MaxAttachmentsPerChunk: 8}.chunkText(genText(r))), "tokens_per_batch", genTokensPerBatch(r))
		},
		local: func(t testing.TB, _ *oracle.Pool, a *pyjson.OrderedMap) any {
			out := []any{}
			for run := range PackNativeChunks(slices.Values(getStrings(a, "chunks")), getInt(a, "tokens_per_batch", 0), counter()) {
				out = append(out, strsJSON(run))
			}
			return out
		},
	},
	{
		fn: "retain.span_of_native_chunks",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			a := om("chunk_size", genChunkSize(r))
			text, run := genRun(r, a)
			cursor := 0
			if r.IntN(2) == 0 {
				cursor = r.IntN(utf8.RuneCountInString(text) + 3)
			}
			return om("source", text, "chunks", strsJSON(run), "cursor", cursor)
		},
		local: func(t testing.TB, _ *oracle.Pool, a *pyjson.OrderedMap) any {
			src, _ := a.Get("source")
			s := src.(string)
			cp := getInt(a, "cursor", 0)
			text, ok, next := SpanOfNativeChunks(s, getStrings(a, "chunks"), runeToByte(s, cp))
			if !ok {
				return om("text", nil, "cursor", cp)
			}
			return om("text", text, "cursor", utf8.RuneCountInString(s[:next]))
		},
	},
	{
		fn: "retain.rejoin_native_chunks",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			a := pyjson.NewOrderedMap()
			setChunking(r, a)
			_, run := genRun(r, a)
			a.Set("chunks", strsJSON(run))
			return a
		},
		local: func(t testing.TB, _ *oracle.Pool, a *pyjson.OrderedMap) any {
			text, ok := RejoinNativeChunks(getStrings(a, "chunks"), chunkingOf(a))
			if !ok {
				return nil
			}
			return text
		},
	},
}

func seedArgs(t testing.TB, fn string) []json.RawMessage {
	f, err := os.Open("../../../testdata/oracle/seeds/retain.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []json.RawMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var s struct {
			Fn     string          `json:"fn"`
			Args   json.RawMessage `json:"args"`
			Expect string          `json:"expect"`
		}
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		if s.Fn == fn && s.Expect == "ok" {
			out = append(out, s.Args)
		}
	}
	return out
}

func encodeArgs(t testing.TB, a *pyjson.OrderedMap) json.RawMessage {
	s, err := pyjson.Dumps(a, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatal(err)
	}
	return json.RawMessage(s)
}

func decodeArgs(t testing.TB, raw json.RawMessage) *pyjson.OrderedMap {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*pyjson.OrderedMap)
}

// compare returns whether the case counted (the oracle could encode it) and whether it matched.
func compare(t testing.TB, pool *oracle.Pool, tg target, raw json.RawMessage, res oracle.Result) (bool, bool) {
	if res.Err != nil && res.Err.Class == "OracleEncodeError" {
		return false, true
	}
	w := pythonCanon(t, res)
	g := canon(t, tg.local(t, pool, decodeArgs(t, raw)))
	if w != g {
		t.Errorf("args %.1500s\npython %.1500s\n    go %.1500s", raw, w, g)
		return true, false
	}
	return true, true
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			seeds := seedArgs(t, tg.fn)
			total, skipped, mismatches := 0, 0, 0
			const batch = 5000
			for done := 0; done < n+len(seeds); {
				var args []json.RawMessage
				for ; done < n+len(seeds) && len(args) < batch; done++ {
					if done < len(seeds) {
						args = append(args, seeds[done])
					} else {
						args = append(args, encodeArgs(t, tg.gen(r)))
					}
				}
				calls := make([]oracle.BatchCall, len(args))
				for i, a := range args {
					calls[i] = oracle.BatchCall{Fn: tg.fn, Args: a}
				}
				res, err := pool.CallMany(context.Background(), calls, 200)
				if err != nil {
					t.Fatal(err)
				}
				for i := range res {
					counted, ok := compare(t, pool, tg, args[i], res[i])
					total++
					if !counted {
						skipped++
					}
					if !ok {
						mismatches++
						if mismatches >= 10 {
							t.Fatal("stopping after 10 mismatches")
						}
					}
				}
			}
			t.Logf("target %s: %d cases (%d seeds, %d not encodable by the oracle), %d mismatches", tg.fn, total, len(seeds), skipped, mismatches)
		})
	}
}

func fuzzBySeed(f *testing.F, fn string) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	var tg target
	for _, x := range targets {
		if x.fn == fn {
			tg = x
		}
	}
	for s := range uint64(8) {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		raw := encodeArgs(t, tg.gen(rand.New(rand.NewPCG(seed, seed))))
		res, err := pool.CallBatch(context.Background(), []oracle.BatchCall{{Fn: tg.fn, Args: raw}})
		if err != nil {
			t.Fatal(err)
		}
		compare(t, pool, tg, raw, res[0])
	})
}

func FuzzDiffIterRawSubBatches(f *testing.F) { fuzzBySeed(f, "retain.iter_raw_sub_batches") }
func FuzzDiffIterSubBatches(f *testing.F)    { fuzzBySeed(f, "retain.iter_sub_batches") }
func FuzzDiffSplitContentsIntoAsyncChildren(f *testing.F) {
	fuzzBySeed(f, "retain.split_contents_into_async_children")
}
func FuzzDiffPackNativeChunks(f *testing.F)   { fuzzBySeed(f, "retain.pack_native_chunks") }
func FuzzDiffSpanOfNativeChunks(f *testing.F) { fuzzBySeed(f, "retain.span_of_native_chunks") }
func FuzzDiffRejoinNativeChunks(f *testing.F) { fuzzBySeed(f, "retain.rejoin_native_chunks") }
