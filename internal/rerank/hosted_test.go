package rerank

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

// rankingAPI is one API with a format of its own: its settings and what one ranked document looks like.
type rankingAPI struct {
	name   string
	env    []string
	before string
	item   string // %i the index, %s the score
	after  string
}

var rankingAPIs = []rankingAPI{
	{"nvidia", []string{"NVIDIA_API_KEY", "k", "NVIDIA_BASE_URL", "{url}/v1/", "NVIDIA_MAX_CONCURRENT", "1"}, `{"rankings": [`, `{"index": %i, "logit": %s}`, `]}`},
	{"alibaba", []string{"ALIBABA_API_KEY", "k", "ALIBABA_INSTRUCT", "rank é"}, `{"results": [`, `{"index": %i, "relevance_score": %s}`, `]}`},
	{"alibaba", []string{"ALIBABA_API_KEY", "k", "ALIBABA_BASE_URL", "{url}/api/v1/services/rerank/text-rerank/text-rerank", "ALIBABA_MODEL", "gte-rerank-v2"},
		`{"output": {"results": [`, `{"index": %i, "relevance_score": %s}`, `]}}`},
	{"litellm", []string{"LITELLM_API_BASE", "{url}/", "LITELLM_API_KEY", "k"}, `{"results": [`, `{"index": %i, "relevance_score": %s}`, `]}`},
	{"google", []string{"GOOGLE_PROJECT_ID", "p", "GOOGLE_SERVICE_ACCOUNT_KEY", "{service_account}"}, `{"records": [`, `{"id": "%i", "score": %s}`, `]}`},
	{"hindsight", []string{"HINDSIGHT_API_KEY", "k"}, `{"results": [`, `{"index": %i, "relevance_score": %s}`, `]}`},
}

func (p rankingAPI) envs(extra ...string) map[string]string {
	env := map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": p.name}
	kv := append(append([]string{}, p.env...), extra...)
	for i := 0; i < len(kv); i += 2 {
		k := kv[i]
		if !strings.HasPrefix(k, "GOOGLE_APPLICATION") && !strings.HasPrefix(k, "HINDSIGHT_API_LLM") {
			k = "HINDSIGHT_API_RERANKER_" + k
		}
		env[k] = kv[i+1]
	}
	return env
}

func (p rankingAPI) answer(scores map[int]string, order ...int) remoteReply {
	items := make([]string, len(order))
	for i, at := range order {
		items[i] = strings.NewReplacer("%i", strconv.Itoa(at), "%s", scores[at]).Replace(p.item)
	}
	return remoteReply{Body: p.before + strings.Join(items, ", ") + p.after}
}

func hostedGoldenArgs() map[string]remoteArgs {
	two := []remoteCall{{Pairs: pairs("Where does \"Alice\" live?", "Berlin", "Привет 🧠\n")}}
	mixed := []remoteCall{{Pairs: append(append(pairs("a", "1", "2", "3"), pairs("b", "4")...), pairs("a", "5")...)}, {Pairs: [][2]string{}}}
	bank := "family"
	out := map[string]remoteArgs{}
	for i, p := range rankingAPIs {
		id := p.name + "_api" + strconv.Itoa(i)
		both := map[int]string{0: "0.75", 1: "-2", -1: "3", 5: "1"}
		ok := p.answer(both, 1, 0)
		status := func(code int) remoteReply { return remoteReply{Status: code, Body: `{"message": "busy"}`} }
		maps.Copy(out, map[string]remoteArgs{
			id:                  {Env: p.envs(), Replies: []remoteReply{ok}, Calls: two},
			id + "_bank":        {Env: p.envs("SEND_BANK_AS_HEADER", "true"), Replies: []remoteReply{ok}, Calls: two, BankID: &bank},
			id + "_two_queries": {Env: p.envs(), Replies: []remoteReply{p.answer(both, 0)}, Calls: mixed},
			id + "_retries":     {Env: p.envs(), Replies: []remoteReply{status(429), status(503), {Close: true}, ok}, Calls: two},
			id + "_exhausted":   {Env: p.envs("MAX_RETRIES", "1"), Replies: []remoteReply{status(500)}, Calls: two},
			id + "_400":         {Env: p.envs(), Replies: []remoteReply{status(400), ok}, Calls: two},
			id + "_partial":     {Env: p.envs(), Replies: []remoteReply{p.answer(both, -1)}, Calls: two},
			id + "_too_big":     {Env: p.envs(), Replies: []remoteReply{p.answer(both, 5)}, Calls: two},
			id + "_empty":       {Env: p.envs(), Replies: []remoteReply{p.answer(both)}, Calls: two},
			id + "_no_list":     {Env: p.envs(), Replies: []remoteReply{{Body: `{}`}}, Calls: two},
			id + "_not_object":  {Env: p.envs(), Replies: []remoteReply{{Body: `[1]`}}, Calls: two},
			id + "_not_json":    {Env: p.envs(), Replies: []remoteReply{{Body: `<html>`}}, Calls: two},
			id + "_no_score":    {Env: p.envs(), Replies: []remoteReply{{Body: p.before + `{"index": 1, "id": "1"}` + p.after}}, Calls: two},
			id + "_no_key":      {Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": p.name}, Replies: []remoteReply{status(400)}, Calls: two},
			id + "_member": {Env: siliconflowEnv("MAX_RETRIES", "0", "1_PROVIDER", p.name), Replies: []remoteReply{status(400)},
				Calls: two},
		})
		member := siliconflowEnv("MAX_RETRIES", "0", "1_PROVIDER", p.name)
		for j := 0; j < len(p.env); j += 2 {
			member["HINDSIGHT_API_RERANKER_1_"+p.env[j]] = p.env[j+1]
		}
		out[id+"_failover"] = remoteArgs{Env: member, Replies: []remoteReply{status(500), ok}, Calls: two}
	}
	nvidia, google := rankingAPIs[0], rankingAPIs[4]
	many := make([]string, 201)
	for i := range many {
		many[i] = strconv.Itoa(i)
	}
	out["nvidia_batches"] = remoteArgs{Env: nvidia.envs("NVIDIA_BATCH_SIZE", "2", "NVIDIA_MODEL", "/a/b/"), Replies: []remoteReply{nvidia.answer(map[int]string{0: "1.5"}, 0)}, Calls: mixed}
	out["google_batches"] = remoteArgs{Env: google.envs(), Replies: []remoteReply{google.answer(map[int]string{0: "0.5"}, 0)}, Calls: []remoteCall{{Pairs: pairs("q", many...)}}}
	out["google_shared_project_adc"] = remoteArgs{Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "google", "HINDSIGHT_API_LLM_VERTEXAI_PROJECT_ID": "shared",
		"GOOGLE_APPLICATION_CREDENTIALS": "{adc}"}, Replies: []remoteReply{google.answer(map[int]string{0: "0.5"}, 0)}, Calls: two}
	out["litellm_score"] = remoteArgs{Env: map[string]string{"HINDSIGHT_API_RERANKER_PROVIDER": "litellm", "HINDSIGHT_API_RERANKER_LITELLM_API_BASE": "{url}"},
		Replies: []remoteReply{{Body: `{"results": [{"index": 1, "score": 0.5}]}`}}, Calls: two}
	for name, a := range out {
		a.Hosted = true
		out[name] = a
	}
	return out
}

// genHosted draws one API, a fallback at times, answers and calls.
func genHosted(r *rand.Rand) remoteArgs {
	p := rankingAPIs[r.IntN(len(rankingAPIs))]
	a := remoteArgs{Hosted: true, Env: p.envs("MAX_RETRIES", strconv.Itoa(r.IntN(3)))}
	if r.IntN(3) == 0 {
		a.Env["HINDSIGHT_API_RERANKER_1_PROVIDER"] = "rrf"
	}
	// Requests of one call that run at once are compared only when all succeed: which of the others
	// still goes out after a failure is a matter of timing.
	several := r.IntN(2) == 0
	if p.name == "nvidia" && several {
		a.Env["HINDSIGHT_API_RERANKER_NVIDIA_BATCH_SIZE"] = strconv.Itoa(1 + r.IntN(3))
	}
	if r.IntN(4) == 0 {
		a.Env["HINDSIGHT_API_RERANKER_MAX_TOKENS_PER_CANDIDATE"] = strconv.Itoa(r.IntN(5))
	}
	queries := []string{"q", "où 🧠", ""}
	if p.name == "hindsight" || p.name == "nvidia" && !several {
		queries = queries[:1]
	}
	for range 1 + r.IntN(3) {
		var ps [][2]string
		for range 1 + r.IntN(4) {
			ps = append(ps, [2]string{queries[r.IntN(len(queries))], genText(r)})
		}
		a.Calls = append(a.Calls, remoteCall{Pairs: ps, Advance: []float64{0, 10, 31}[r.IntN(3)]})
	}
	for range 1 + r.IntN(8) {
		if p.name == "nvidia" && several {
			a.Replies = append(a.Replies, p.answer(map[int]string{0: strconv.Itoa(r.IntN(9))}, 0))
			continue
		}
		switch r.IntN(6) {
		case 0:
			a.Replies = append(a.Replies, remoteReply{Status: []int{400, 408, 409, 422, 425, 429, 500, 503}[r.IntN(8)], Body: genText(r)})
		case 1:
			a.Replies = append(a.Replies, remoteReply{Close: true})
		default:
			scores, order := map[int]string{}, []int{}
			for range r.IntN(3) {
				at := r.IntN(4) - 1
				scores[at] = strconv.FormatFloat((r.Float64()-0.5)*8, 'g', -1, 64)
				order = append(order, at)
			}
			a.Replies = append(a.Replies, p.answer(scores, order...))
		}
	}
	return a
}

// TestOracleHosted plays random settings, answers and calls of the APIs with formats of their own.
func TestOracleHosted(t *testing.T) {
	n := min(oracletest.Cases(t), 400)
	r := oracletest.Rand(t)
	pool := oracletest.Pool(t, oracle.Options{})
	cases := make([]oracletest.Case, n)
	for i := range cases {
		a := genHosted(r)
		cases[i] = oracletest.Case{Fn: "recall.rerank_remote", Args: a, Want: func() any { return a.run(t) }}
	}
	for part := range slices.Chunk(cases, 50) {
		oracletest.Run(t, pool, part)
	}
}
