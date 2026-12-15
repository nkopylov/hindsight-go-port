//go:build oracle

package fold

import (
	"bufio"
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"testing"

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
	return int(v.(int64))
}

func optStr(m *pyjson.OrderedMap, k string) *string {
	v, _ := m.Get(k)
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func oracleMember(m *pyjson.OrderedMap) Member {
	out := Member{OperationID: *optStr(m, "operation_id"), TenantID: optStr(m, "tenant_id"), APIKeyID: optStr(m, "api_key_id"), Strategy: optStr(m, "strategy")}
	c, _ := m.Get("contents")
	for _, x := range c.([]any) {
		out.Contents = append(out.Contents, x.(*pyjson.OrderedMap))
	}
	if tags, _ := m.Get("document_tags"); tags != nil {
		out.DocumentTags = []string{}
		for _, x := range tags.([]any) {
			out.DocumentTags = append(out.DocumentTags, x.(string))
		}
	}
	if v, _ := m.Get("has_file_metadata"); v == true {
		out.HasFileMetadata = true
	}
	return out
}

func members(a *pyjson.OrderedMap, k string) []Member {
	v, _ := a.Get(k)
	var out []Member
	for _, x := range v.([]any) {
		out = append(out, oracleMember(x.(*pyjson.OrderedMap)))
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

type target struct {
	fn    string
	gen   func(r *rand.Rand) *pyjson.OrderedMap
	local func(a *pyjson.OrderedMap) any
}

var targets = []target{
	{
		fn:  "retain.plan_retain_fold",
		gen: genFoldArgs,
		local: func(a *pyjson.OrderedMap) any {
			p, _ := a.Get("primary")
			plan := PlanRetainFold(oracleMember(p.(*pyjson.OrderedMap)), members(a, "peers"), getInt(a, "max_peers", 0), getInt(a, "token_budget", 0), count)
			out := pyjson.NewOrderedMap()
			out.Set("members", strsJSON(ids(plan.Members)))
			out.Set("deferred", strsJSON(plan.Deferred))
			out.Set("peer_ids", strsJSON(plan.PeerIDs()))
			return out
		},
	},
	{
		fn: "retain.max_fold_peers_for_retry",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			a := pyjson.NewOrderedMap()
			a.Set("retry_count", r.IntN(80)-5)
			if r.IntN(2) == 0 {
				a.Set("base", []int{0, 1, 16, 17, -16, -1, 1 << 40}[r.IntN(7)])
			}
			return a
		},
		local: func(a *pyjson.OrderedMap) any {
			return MaxFoldPeersForRetry(getInt(a, "retry_count", 0), getInt(a, "base", DefaultMaxFoldPeers))
		},
	},
	{
		fn: "retain.merge_fold_contents",
		gen: func(r *rand.Rand) *pyjson.OrderedMap {
			ms := make([]any, r.IntN(5))
			for i := range ms {
				ms[i] = genMember(r, "m", pyjson.NewOrderedMap())
			}
			a := pyjson.NewOrderedMap()
			a.Set("members", ms)
			return a
		},
		local: func(a *pyjson.OrderedMap) any {
			out := []any{}
			for _, it := range MergeFoldContents(members(a, "members")) {
				out = append(out, it)
			}
			return out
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

func compare(t testing.TB, tg target, raw json.RawMessage, res oracle.Result) bool {
	v, err := pyjson.Loads(raw)
	if err != nil {
		t.Fatal(err)
	}
	w, g := pythonCanon(t, res), canon(t, tg.local(v.(*pyjson.OrderedMap)))
	if w != g {
		t.Errorf("args %.1500s\npython %.1500s\n    go %.1500s", raw, w, g)
		return false
	}
	return true
}

func TestOracle(t *testing.T) {
	pool := oracletest.Pool(t, oracle.Options{})
	for _, tg := range targets {
		t.Run(tg.fn, func(t *testing.T) {
			r, n := oracletest.Rand(t), oracletest.N()
			seeds := seedArgs(t, tg.fn)
			total, mismatches := 0, 0
			const batch = 20000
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
					total++
					if !compare(t, tg, args[i], res[i]) {
						mismatches++
						if mismatches >= 10 {
							t.Fatal("stopping after 10 mismatches")
						}
					}
				}
			}
			t.Logf("target %s: %d cases (%d seeds), %d mismatches", tg.fn, total, len(seeds), mismatches)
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
		compare(t, tg, raw, res[0])
	})
}

func FuzzDiffPlanRetainFold(f *testing.F)       { fuzzBySeed(f, "retain.plan_retain_fold") }
func FuzzDiffMaxFoldPeersForRetry(f *testing.F) { fuzzBySeed(f, "retain.max_fold_peers_for_retry") }
func FuzzDiffMergeFoldContents(f *testing.F)    { fuzzBySeed(f, "retain.merge_fold_contents") }
