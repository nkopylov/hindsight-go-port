//go:build oracle

package chunking

import (
	"bufio"
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func canon(t testing.TB, v any) string {
	s, err := pyjson.Dumps(v, pyjson.Options{EnsureASCII: true})
	if err != nil {
		t.Fatalf("dumps: %v", err)
	}
	return s
}

func pythonCanon(t testing.TB, raw json.RawMessage) string {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatalf("oracle result %s: %v", raw, err)
	}
	return canon(t, v)
}

func optInt(a map[string]any, k string) *int {
	if v, ok := a[k]; ok {
		n := v.(int)
		return &n
	}
	return nil
}

func chunkOptions(a map[string]any) Options {
	return Options{StructuredChunkSize: optInt(a, "structured_chunk_size"), MaxAttachmentsPerChunk: optInt(a, "max_attachments_per_chunk")}
}

func strings2any(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

type target struct {
	fn    string
	gen   func(r *rand.Rand) map[string]any
	local func(a map[string]any) any
}

var targets = []target{
	{
		fn:  "retain.iter_chunks",
		gen: genChunkArgs,
		local: func(a map[string]any) any {
			var out []any
			for c := range IterChunks(a["text"].(string), a["max_chars"].(int), chunkOptions(a)) {
				out = append(out, c)
			}
			if out == nil {
				out = []any{}
			}
			return out
		},
	},
	{
		fn:  "retain.chunk_text",
		gen: genChunkArgs,
		local: func(a map[string]any) any {
			return strings2any(ChunkText(a["text"].(string), a["max_chars"].(int), chunkOptions(a)))
		},
	},
	{
		fn:  "retain.split_chunk_for_output_retry",
		gen: func(r *rand.Rand) map[string]any { return map[string]any{"chunk": genOverflowChunk(r)} },
		local: func(a map[string]any) any {
			first, second, ok := SplitChunkForOutputRetry(a["chunk"].(string))
			if !ok {
				return nil
			}
			return []any{first, second}
		},
	},
	{
		fn:    "retain.compute_chunk_hash",
		gen:   func(r *rand.Rand) map[string]any { return map[string]any{"chunk_text": genText(r)} },
		local: func(a map[string]any) any { return ComputeChunkHash(a["chunk_text"].(string)) },
	},
	{
		fn: "retain.build_chunk_id",
		gen: func(r *rand.Rand) map[string]any {
			ids := []string{"", "a", "b_c", "a_b", "~", "~7E", "~5F", "__", "x~_y", "банк_1", "🧠~"}
			pick := func() string {
				if r.IntN(3) == 0 {
					return genPlain(r, 3)
				}
				return ids[r.IntN(len(ids))] + ids[r.IntN(len(ids))]
			}
			return map[string]any{"bank_id": pick(), "document_id": pick(), "chunk_index": r.IntN(2000) - 5}
		},
		local: func(a map[string]any) any {
			return BuildChunkID(a["bank_id"].(string), a["document_id"].(string), a["chunk_index"].(int))
		},
	},
}

// roundTrip makes generated args look as the oracle sees them: JSON numbers come back as int.
func roundTrip(t testing.TB, a map[string]any) map[string]any {
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	for k, v := range m {
		if n, ok := v.(json.Number); ok {
			i, err := n.Int64()
			if err != nil {
				t.Fatal(err)
			}
			m[k] = int(i)
		}
	}
	return m
}

func seedCalls(t testing.TB, fn string) []map[string]any {
	f, err := os.Open("../../../testdata/oracle/seeds/retain.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var s struct {
			Fn     string         `json:"fn"`
			Args   map[string]any `json:"args"`
			Expect string         `json:"expect"`
		}
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		if s.Fn == fn && s.Expect == "ok" {
			out = append(out, roundTrip(t, s.Args))
		}
	}
	return out
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			seeds := seedCalls(t, tg.fn)
			total, mismatches := 0, 0
			const batch = 20000
			for done := 0; done < n+len(seeds); {
				var args []map[string]any
				for ; done < n+len(seeds) && len(args) < batch; done++ {
					if done < len(seeds) {
						args = append(args, seeds[done])
					} else {
						args = append(args, roundTrip(t, tg.gen(r)))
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
				for i, want := range res {
					total++
					if want.Err != nil {
						t.Fatalf("case %v: %v", args[i], want.Err)
					}
					w, g := pythonCanon(t, want.Raw), canon(t, tg.local(args[i]))
					if w != g {
						mismatches++
						if mismatches <= 10 {
							a, _ := json.Marshal(args[i])
							t.Errorf("args %.800s\npython %.800s\n    go %.800s", a, w, g)
						}
					}
				}
			}
			t.Logf("target %s: %d cases (%d seeds), %d mismatches", tg.fn, total, len(seeds), mismatches)
		})
	}
}

// FuzzDiffIterChunks compares IterChunks with the oracle on fuzzer-built texts.
func FuzzDiffIterChunks(f *testing.F) {
	pool := oracletest.Pool(f, oracle.Options{Procs: 1})
	f.Add(`[{"role": "user", "content": "hi"}, {"role": "a", "content": "x. y"}]`, 12, 30)
	f.Add("{\"a\": 1}\n{\"b\": NaN}\n", 5, -1)
	f.Add("One. Two! Three? Four; five, six seven\n\neight", 7, -1)
	f.Fuzz(func(t *testing.T, text string, maxChars, structured int) {
		if !utf8.ValidString(text) {
			return
		}
		a := map[string]any{"text": text, "max_chars": maxChars % 500}
		if structured >= 0 {
			a["structured_chunk_size"] = structured % 500
		}
		raw, err := pool.Call(context.Background(), "retain.iter_chunks", a)
		if err != nil {
			t.Fatalf("oracle: %v", err)
		}
		if w, g := pythonCanon(t, raw), canon(t, targets[0].local(a)); w != g {
			t.Errorf("args %q %d %d\npython %s\n    go %s", text, maxChars, structured, w, g)
		}
	})
}
