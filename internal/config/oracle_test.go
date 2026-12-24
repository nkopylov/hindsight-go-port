//go:build oracle

package config

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

var (
	oracleN    = flag.Int("oracle.n", 2000, "random env cases in TestOracleRandomEnv")
	oracleSeed = flag.Uint64("oracle.seed", 0, "seed for TestOracleRandomEnv (0: fixed default)")
)

type pyConfig struct {
	Fields       map[string]Value            `json:"fields"`
	Sides        map[string]map[string]Value `json:"sides"`
	Configurable []string                    `json:"configurable"`
	Credential   []string                    `json:"credential"`

	DecisionModels map[string]*struct {
		Provider         string  `json:"provider"`
		APIKey           string  `json:"api_key"`
		Model            string  `json:"model"`
		BaseURL          string  `json:"base_url"`
		Timeout          float64 `json:"timeout"`
		MaxConcurrent    int     `json:"max_concurrent"`
		MaxRequestTokens *int    `json:"max_request_tokens"`
		MaxQuestions     *int    `json:"max_questions"`
		Tokenizer        *string `json:"tokenizer"`
		Vision           bool    `json:"vision"`
	} `json:"decision_models"`
}

func startOracle(t *testing.T) *oracle.Pool {
	t.Helper()
	p, err := oracle.Start(oracle.Options{Procs: 4})
	if err != nil {
		t.Fatalf("start oracle: %v", err)
	}
	t.Cleanup(p.Close)
	return p
}

func pyFromEnv(t *testing.T, o *oracle.Pool, env []string) (*pyConfig, error) {
	t.Helper()
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	var out pyConfig
	err := o.CallInto(context.Background(), "config.from_env", map[string]any{"env": m}, &out)
	var oe *oracle.Error
	if err != nil && !errors.As(err, &oe) {
		t.Fatalf("oracle: %v", err)
	}
	return &out, err
}

var profileVars = map[string]string{
	"HSRUN_PORT":            "18888",
	"HSRUN_DATABASE_URL":    "postgresql://hs:hs@127.0.0.1:15432/hindsight",
	"HSRUN_PROXY_URL":       "http://127.0.0.1:18999",
	"HSRUN_FLASHRANK_CACHE": "/tmp/flashrank",
}

func repoProfile(t *testing.T, name string) []string {
	t.Helper()
	p, err := proc.LoadProfile("../../harness/profiles", name)
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Expand(profileVars)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// prodEnv is the production env file (17 §1, 12 variables), key replaced by a dummy.
var prodEnv = []string{
	"HINDSIGHT_API_HOST=127.0.0.1",
	"HINDSIGHT_API_PORT=8888",
	"HINDSIGHT_API_LLM_PROVIDER=openrouter",
	"HINDSIGHT_API_LLM_API_KEY=dummy",
	"HINDSIGHT_API_LLM_MODEL=openai/gpt-6-luna",
	"HINDSIGHT_API_EMBEDDINGS_PROVIDER=openrouter",
	"HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL=openai/text-embedding-3-small",
	"HINDSIGHT_API_RERANKER_PROVIDER=flashrank",
	"HINDSIGHT_API_ENABLE_RERANKING=false",
	"HINDSIGHT_API_ENABLE_TEXT_SEARCH=false",
	"HF_HOME=/home/openclaw/.hindsight-server/hf-cache",
	"HINDSIGHT_API_QUERY_ANALYZER_LANGUAGES=en,ru,de",
}

// systestEnv is stub_environment of the system tests plus the server's own additions (13 §1.2).
func systestEnv() []string {
	const stub = "http://127.0.0.1:18777"
	vals := map[string]string{
		"LLM_PROVIDER": "openai", "LLM_MODEL": "stub-model", "LLM_API_KEY": "stub-key", "LLM_BASE_URL": stub + "/v1",
		"EMBEDDINGS_PROVIDER": "openai", "EMBEDDINGS_OPENAI_API_KEY": "stub-key", "EMBEDDINGS_OPENAI_BASE_URL": stub + "/v1",
		"EMBEDDINGS_OPENAI_MODEL": "stub-embed", "EMBEDDINGS_OPENAI_DIMENSIONS": "384",
		"RERANKER_PROVIDER": "siliconflow", "RERANKER_SILICONFLOW_API_KEY": "stub-key",
		"RERANKER_SILICONFLOW_BASE_URL": stub, "RERANKER_SILICONFLOW_MODEL": "stub-rerank",
		"RECENCY_ALPHA":                         "0.2",
		"CONSOLIDATION_DECISION_MODEL_PROVIDER": "typesafe", "CONSOLIDATION_DECISION_MODEL_API_KEY": "stub-key",
		"CONSOLIDATION_DECISION_MODEL_BASE_URL": stub, "CONSOLIDATION_USE_DECISION_MODEL": "false",
		"LLM_MAX_RETRIES": "0", "EMBEDDINGS_MAX_RETRIES": "0", "RERANKER_MAX_RETRIES": "0", "WORKER_MAX_RETRIES": "0",
		"WORKER_POLL_INTERVAL_MS": "500", "BANK_STATS_CACHE_TTL_SECONDS": "0", "MAINTENANCE_START_JITTER_SECONDS": "0",
		"CONSOLIDATION_RECONCILE_INTERVAL_SECONDS": "5", "WEBHOOK_ALLOWED_HOSTS": "127.0.0.1",
		"KB_EMBEDDINGS_PROVIDER": "text", "DATABASE_URL": "pg0://hindsight-systest:15499", "LOG_LEVEL": "info",
		"HOST": "127.0.0.1", "PORT": "18123",
	}
	var env []string
	for k, v := range vals {
		env = append(env, "HINDSIGHT_API_"+k+"="+v)
	}
	sort.Strings(env)
	return env
}

func with(base []string, extra ...string) []string {
	return append(slices.Clone(base), extra...)
}

// compareValues returns the field differences between the reference and Go.
func compareValues(py *pyConfig, c *Config) []string {
	var diffs []string
	got := c.Values()
	for _, f := range Fields {
		g := got[f.Name]
		w, ok := py.Fields[f.Name]
		if !ok {
			diffs = append(diffs, f.Name+": not a reference field")
			continue
		}
		if f.Name == "reranker_members" {
			w.V = carriedMemberKeys(w.V, reflect.TypeFor[RerankMember]())
		}
		if strings.HasSuffix(f.Name, "llm_members") {
			w.V = carriedMemberKeys(w.V, reflect.TypeFor[LLMMember]())
		}
		if w.T != g.T || !jsonEqual(w.V, g.V) {
			diffs = append(diffs, fmt.Sprintf("%s: python %s %s, go %s %s", f.Name, w.T, w.V, g.T, g.V))
		}
	}
	return diffs
}

// carriedMemberKeys drops the reference's member settings the port does not carry (providers it
// never calls, DV-19).
func carriedMemberKeys(raw json.RawMessage, t reflect.Type) json.RawMessage {
	var ms []map[string]json.RawMessage
	_ = json.Unmarshal(raw, &ms)
	for i, m := range ms {
		o := map[string]json.RawMessage{}
		for j := range t.NumField() {
			if k := t.Field(j).Tag.Get("json"); k != "-" {
				o[k] = m[k]
			}
		}
		ms[i] = o
	}
	b, _ := json.Marshal(ms)
	return b
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func TestOracleProfiles(t *testing.T) {
	o := startOracle(t)
	profiles := []struct {
		name string
		env  []string
	}{
		{"empty", nil},
		{"prod-17", prodEnv},
		{"systest-stub", systestEnv()},
		{"exact", repoProfile(t, "exact")},
		{"exact-mock", repoProfile(t, "exact-mock")},
		{"p1-ref", repoProfile(t, "p1-ref")},
		{"p1-ref-noindex", repoProfile(t, "p1-ref-noindex")},
		{"prod-flags-on", with(prodEnv, "HINDSIGHT_API_ENABLE_KB=true", "HINDSIGHT_API_MCP_ENABLED=true",
			"HINDSIGHT_API_ENABLE_FILE_UPLOAD_API=true", "HINDSIGHT_API_ENABLE_DOCUMENT_EXPORT_API=true",
			"HINDSIGHT_API_ENABLE_DOCUMENT_IMPORT_API=true")},
		{"memory-defense", with(prodEnv, "HINDSIGHT_API_MEMORY_DEFENSE_EXTENSION=hindsight_api.extensions.builtin.memory_defense_regex:MemoryDefenseRegexExtension")},
		{"api-key-tenant", with(prodEnv, "HINDSIGHT_API_TENANT_EXTENSION="+apiKeyTenantExtension, "HINDSIGHT_API_TENANT_API_KEY=k")},
		{"min-rows-ceiling", []string{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=5000000000"}},
	}
	var first *pyConfig
	for _, pr := range profiles {
		py, err := pyFromEnv(t, o, pr.env)
		if err != nil {
			t.Errorf("%s: reference rejects the profile: %v", pr.name, err)
			continue
		}
		if first == nil {
			first = py
		}
		c, err := Load(pr.env)
		if err != nil {
			t.Errorf("%s: Go refuses the profile: %v", pr.name, err)
			continue
		}
		diffs := compareValues(py, c)
		for _, d := range diffs {
			t.Errorf("%s: %s", pr.name, d)
		}
		t.Logf("profile %-16s fields %d, mismatches %d", pr.name, len(Fields), len(diffs))
	}
	if first == nil {
		return
	}
	var goNames []string
	for _, f := range Fields {
		goNames = append(goNames, f.Name)
	}
	pyNames := slices.Sorted(func(yield func(string) bool) {
		for k := range first.Fields {
			if !yield(k) {
				return
			}
		}
	})
	all := slices.Sorted(slices.Values(append(slices.Clone(goNames), Dropped...)))
	if !slices.Equal(all, pyNames) {
		t.Errorf("Fields+Dropped != reference fields:\n go %v\n py %v", all, pyNames)
	}
	var conf []string
	for _, f := range Fields {
		if f.Configurable {
			conf = append(conf, f.Name)
		}
	}
	slices.Sort(conf)
	if !slices.Equal(conf, first.Configurable) || len(conf) != 70 {
		t.Errorf("configurable fields: go %d %v, py %d %v", len(conf), conf, len(first.Configurable), first.Configurable)
	}
	if !slices.Equal(CredentialFields, first.Credential) {
		t.Errorf("credential fields differ:\n go %v\n py %v", CredentialFields, first.Credential)
	}
	t.Logf("fields: %d ported (%d configurable, all compared), %d dropped, %d hand-written", len(Fields), len(conf), len(Dropped), len(CustomFields))
}

// TestOracleRefusals: the reference starts, Go parses the same values but refuses (DV-09, DV-19).
func TestOracleRefusals(t *testing.T) {
	o := startOracle(t)
	for _, extra := range [][]string{
		{"HINDSIGHT_API_VECTOR_EXTENSION=vchord"},
		{"HINDSIGHT_API_VECTOR_EXTENSION=pgvectorscale"},
		{"HINDSIGHT_API_TEXT_SEARCH_EXTENSION=pg_search"},
		{"HINDSIGHT_API_TEXT_SEARCH_EXTENSION=vchord"},
		{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=1"},
		{"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=999999999"},
		{"HINDSIGHT_API_OPERATION_VALIDATOR_EXTENSION=mypkg.validators:MyValidator"},
		{"HINDSIGHT_API_TENANT_EXTENSION=mypkg.tenant:Custom"},
		{"HINDSIGHT_API_HTTP_EXTENSION=mypkg.http:Ext"},
		{"HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES=mental_models_with_cron"},
		{"HINDSIGHT_API_KB_STORE_EXTENSION=mypkg.kb:Store"},
		{`HINDSIGHT_API_KB_INGEST_STRATEGIES={"split": {".zip": "mypkg.kb:Split"}}`},
		{"HINDSIGHT_API_LLM_PROVIDER=anthropic", "HINDSIGHT_API_LLM_API_KEY=", "ANTHROPIC_FEDERATION_RULE_ID=fdrl_1"},
	} {
		env := with(prodEnv, extra...)
		py, err := pyFromEnv(t, o, env)
		if err != nil {
			t.Errorf("%v: reference rejects it: %v", extra, err)
			continue
		}
		c, err := Parse(env)
		if err != nil {
			t.Errorf("%v: Parse: %v", extra, err)
			continue
		}
		for _, d := range compareValues(py, c) {
			t.Errorf("%v: %s", extra, d)
		}
		_, err = Load(env)
		var ue *UnsupportedError
		if !errors.As(err, &ue) {
			t.Errorf("%v: Load = %v, want UnsupportedError", extra, err)
			continue
		}
		t.Logf("refused %v: %v", extra, err)
	}
}

// TestOracleStartupErrors: both sides refuse, with the same message.
func TestOracleStartupErrors(t *testing.T) {
	o := startOracle(t)
	for _, extra := range []string{
		"HINDSIGHT_API_LLM_MAX_RETRIES=abc",
		"HINDSIGHT_API_LLM_TIMEOUT=fast",
		"HINDSIGHT_API_ANN_ITERATIVE_SCAN=maybe",
		"HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=-1",
		"HINDSIGHT_API_DB_POOL_MIN_SIZE=",
		"HINDSIGHT_API_LLM_TEMPERATURE=3",
		"HINDSIGHT_API_LLM_TEMPERATURE=hot",
		"HINDSIGHT_API_RECENCY_ALPHA=1.5",
		"HINDSIGHT_API_VECTOR_EXTENSION=faiss",
		"HINDSIGHT_API_TEXT_SEARCH_EXTENSION=elastic",
		"HINDSIGHT_API_TEXT_SEARCH_EXTENSION_NATIVE_LANGUAGE=en glish",
		"HINDSIGHT_API_RETAIN_CHUNK_SIZE=0",
		"HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS=100",
		"HINDSIGHT_API_WORKER_CONSOLIDATION_RESERVED_SLOTS=-1",
		"HINDSIGHT_API_WORKER_MAX_SLOTS=1",
		"HINDSIGHT_API_OPERATION_RETENTION_DAYS=-2",
		"HINDSIGHT_API_LLM_BEDROCK_SERVICE_TIER=standard",
		"HINDSIGHT_API_MIGRATION_ISOLATION=maybe",
		"HINDSIGHT_API_DECISION_MODEL_PROVIDER=acme",
		"HINDSIGHT_API_REFLECT_DECISION_MODEL_PROVIDER=typesafe",
		"HINDSIGHT_API_DEFAULT_OBSERVATION_SCOPES=everything",
		"HINDSIGHT_API_WORKER_CONSOLIDATION_BANK_PRIORITY=family",
		"HINDSIGHT_API_EMBEDDINGS_ONNX_MAX_TOKENS=0",
		"HINDSIGHT_API_LLM_VISION=sometimes",
		"HINDSIGHT_API_EMBEDDINGS_COHERE_OUTPUT_DIMENSIONS=many",
		"HINDSIGHT_API_EMBEDDINGS_NVIDIA_DIMENSIONS=0",
		"HINDSIGHT_API_EMBEDDINGS_ZEROENTROPY_LATENCY=medium",
		"HINDSIGHT_API_EMBEDDINGS_LITELLM_DIMENSIONS=-1",
		"HINDSIGHT_API_EMBEDDINGS_GEMINI_BATCH_SIZE=x",
		"HINDSIGHT_API_QUERY_EMBEDDINGS_OPENAI_BATCH_SIZE=0",
		"HINDSIGHT_API_PASSAGE_EMBEDDINGS_MAX_RETRIES=x",
		"HINDSIGHT_API_QUERY_EMBEDDINGS_MODEL=m HINDSIGHT_API_QUERY_EMBEDDINGS_A=1 HINDSIGHT_API_PASSAGE_EMBEDDINGS_B=1",
		"HINDSIGHT_API_PASSAGE_EMBEDDINGS_QUERY_PREFIXX=",
		"HINDSIGHT_API_RERANKER_1_PROVIDER=nvidia HINDSIGHT_API_RERANKER_1_NVIDIA_BATCH_SIZE=x",
		"HINDSIGHT_API_RERANKER_1_PROVIDER=google HINDSIGHT_API_RERANKER_1_GOOGLE_TIMEOUT=x HINDSIGHT_API_RERANKER_1_LITELLM_TIMEOUT=y",
		"HINDSIGHT_API_RERANKER_1_PROVIDER=cohere HINDSIGHT_API_RERANKER_1_COHERE_MAX_CONCURRENT=many",
		"HINDSIGHT_API_RERANKER_1_PROVIDER=rrf HINDSIGHT_API_RERANKER_1_LITELLM_MAX_TOKENS_PER_DOC=x HINDSIGHT_API_RERANKER_1_MAX_TOKENS_PER_CANDIDATE=y",
		"HINDSIGHT_API_RERANKER_1_PROVIDER=siliconflow HINDSIGHT_API_RERANKER_1_SILICONFLOW_TIMEOUT=1m",
	} {
		env := with(prodEnv, strings.Split(extra, " HIND")[0])
		for _, kv := range strings.Split(extra, " HIND")[1:] {
			env = append(env, "HIND"+kv)
		}
		_, perr := pyFromEnv(t, o, env)
		_, gerr := Load(env)
		var oe *oracle.Error
		if perr == nil || !errors.As(perr, &oe) {
			t.Errorf("%s: reference accepts it", extra)
			continue
		}
		var ce *Error
		if !errors.As(gerr, &ce) {
			t.Errorf("%s: Go = %v, want a config error (python %s)", extra, gerr, oe.Msg)
			continue
		}
		if ce.Msg != oe.Msg {
			t.Errorf("%s: message differs\n python %q\n go     %q", extra, oe.Msg, ce.Msg)
		}
	}
}

var randomValues = []string{
	"", " ", "0", "1", "-1", "2", "10", " 7 ", "1_000", "1__0", "_1", "+3", "-0", "１２", "٣",
	"0.5", "1.0", "1e3", "1E-2", ".5", "5.", "inf", "-Infinity", "nan", "1_0.5", "0x10", "abc",
	"true", "false", "TRUE", "False", " true ", "yes", "no", "on", "off", "None", "null", "unset",
	"[]", "{}", "[1]", `{"a": 1}`, `[["topic:*"]]`, "shared", "per_tag", "en,ru", " a , ,b ", "x:1,y:2",
	"concise", "VERBOSE", "fixed", "adaptive", "Europe/Berlin", "Mars/Base", "openai", "gemini", "flex",
	"exponential", "linear", "image,pdf", "ngram(2,3)", "SIMPLE", "pgvector", "native",
	"\u00a01\u00a0", "\x1c5\x1f", "1\u2009", "TRUE\u0085", "İ", "1 2", "--1", "+", ".", "e5", "1e", "١٢٣",
	"𝟗", "-nan", "1_000.000_1", "1e1_0", "Infinity", `{"a": NaN}`, "[[\"x\"], []]", "[[1]]", "Etc/UTC", "UTC", "",
}

// TestOracleRerankerMembers sets random values on the settings of reranker members 1..3.
func TestOracleRerankerMembers(t *testing.T) {
	o := startOracle(t)
	r := rand.New(rand.NewPCG(20261212, 1))
	suffixes := []string{"MAX_TOKENS_PER_CANDIDATE", "LITELLM_MAX_TOKENS_PER_DOC", "COHERE_MAX_CONCURRENT",
		"TEI_URL", "TEI_BATCH_SIZE", "TEI_MAX_CONCURRENT", "TEI_HTTP_TIMEOUT", "OPENROUTER_EXTRA_BODY", "OPENROUTER_EXTRA_BODY",
		"NVIDIA_BATCH_SIZE", "NVIDIA_MAX_CONCURRENT", "ALIBABA_INSTRUCT", "GOOGLE_PROJECT_ID", "GOOGLE_SERVICE_ACCOUNT_KEY", "LITELLM_API_BASE",
		"TYPESAFE_MAX_CONCURRENT", "TYPESAFE_PRUNE_CANDIDATES"}
	for _, p := range []string{"COHERE", "OPENROUTER", "ZEROENTROPY", "SILICONFLOW", "NVIDIA", "ALIBABA", "GOOGLE", "LITELLM", "HINDSIGHT", "TYPESAFE"} {
		suffixes = append(suffixes, p+"_API_KEY", p+"_MODEL", p+"_BASE_URL", p+"_TIMEOUT")
	}
	accepted := 0
	for i := range 1500 {
		var extra []string
		for _, n := range []string{"1", "2", "3"} {
			if r.IntN(5) > 0 {
				extra = append(extra, "HINDSIGHT_API_RERANKER_"+n+"_PROVIDER="+[]string{"rrf", "cohere", "SiliconFlow", "", "x", "tei", "nvidia"}[r.IntN(7)])
			}
			for range r.IntN(3) {
				extra = append(extra, "HINDSIGHT_API_RERANKER_"+n+"_"+suffixes[r.IntN(len(suffixes))]+"="+randomValues[r.IntN(len(randomValues))])
			}
		}
		py, perr := pyFromEnv(t, o, extra)
		c, gerr := Parse(extra)
		var ue *UnsupportedError
		if errors.As(gerr, &ue) && strings.Contains(ue.Msg, "NaN/Infinity") {
			continue
		}
		var oe *oracle.Error
		if gerr != nil && strings.HasPrefix(gerr.Error(), "invalid JSON: ") && errors.As(perr, &oe) && oe.Class == "JSONDecodeError" {
			continue
		}
		if (perr == nil) != (gerr == nil) {
			t.Errorf("case %d %v: python err %v, go err %v", i, extra, perr, gerr)
			continue
		}
		if perr != nil {
			var oe *oracle.Error
			if errors.As(perr, &oe) && oe.Msg != gerr.Error() {
				t.Errorf("case %d %v: python %q, go %q", i, extra, oe.Msg, gerr)
			}
			continue
		}
		accepted++
		for _, d := range compareValues(py, c) {
			t.Errorf("case %d %v: %s", i, extra, d)
		}
	}
	t.Logf("reranker members: %d of 1500 environments accepted", accepted)
}

// TestOracleDecisionModels draws the decision settings, shared and per operation, and compares each operation's setup.
func TestOracleDecisionModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o := startOracle(t)
	r := rand.New(rand.NewPCG(20261224, 1))
	values := map[string][]string{
		"PROVIDER": {"typesafe", "hindsight", "cloudflare", "openai", "Gemini", "none", "", "acme"},
		"API_KEY":  {"k", "k2", "k3", ""}, "MODEL": {"m", ""},
		"BASE_URL": {"https://inference.hindsight.ai/", "http://127.0.0.1:1", ""},
		"TIMEOUT":  {"5", "0", "2.5", ""}, "MAX_CONCURRENT": {"1", "0", "8", ""}, "MAX_REQUEST_TOKENS": {"999", "0", "5000", ""},
		"MAX_QUESTIONS": {"0", "12", ""}, "TOKENIZER": {"jev", "qwen3.5", "hs-decide-1-flash", "nope", "o200k_harmony", ""}, "VISION": {"true", "no"},
	}
	own := []string{"PROVIDER", "API_KEY", "MODEL", "BASE_URL"}
	names := slices.Sorted(maps.Keys(values))
	set, refused := 0, 0
	for i := range 3000 {
		env := []string{"HINDSIGHT_API_LLM_API_KEY=llm-key", "HINDSIGHT_API_LLM_PROVIDER=" + []string{"openai", "gemini"}[r.IntN(2)],
			"HOME=" + os.Getenv("HOME")}
		add := func(prefix, name string) {
			env = append(env, "HINDSIGHT_API_"+prefix+"DECISION_MODEL_"+name+"="+values[name][r.IntN(len(values[name]))])
		}
		if r.IntN(4) > 0 {
			add("", "PROVIDER")
			add("", "API_KEY")
		}
		for range r.IntN(3) {
			add("", names[r.IntN(len(names))])
		}
		for range r.IntN(4) {
			add([]string{"RECALL_", "REFLECT_", "CONSOLIDATION_"}[r.IntN(3)], own[r.IntN(len(own))])
		}
		py, perr := pyFromEnv(t, o, env)
		c, gerr := Parse(env)
		if perr != nil || gerr != nil {
			refused++
			var oe *oracle.Error
			if perr == nil || gerr == nil || errors.As(perr, &oe) && oe.Msg != gerr.Error() {
				t.Errorf("case %d %v:\npython %v\ngo     %v", i, env, perr, gerr)
			}
			continue
		}
		for _, op := range pyDecisionModelOperations {
			g, err := c.Static.DecisionModel(op)
			if err != nil {
				t.Fatal(err)
			}
			w := py.DecisionModels[op]
			if w == nil || g == nil {
				if (w == nil) != (g == nil) {
					t.Errorf("case %d %v: %s: python %+v, go %+v", i, env, op, w, g)
				}
				continue
			}
			set++
			want := DecisionModel{Provider: w.Provider, APIKey: w.APIKey, Model: w.Model, BaseURL: w.BaseURL, Timeout: w.Timeout,
				MaxConcurrent: w.MaxConcurrent, MaxRequestTokens: w.MaxRequestTokens, MaxQuestions: w.MaxQuestions,
				Tokenizer: orStr(w.Tokenizer, ""), Vision: w.Vision}
			if !reflect.DeepEqual(*g, want) {
				t.Errorf("case %d %v: %s:\npython %+v\ngo     %+v", i, env, op, want, *g)
			}
		}
	}
	t.Logf("%d setups compared, %d environments refused", set, refused)
}

// TestOracleRandomEnv sets random values on random variables and compares accept/reject and values.
func TestOracleRandomEnv(t *testing.T) {
	o := startOracle(t)
	seed := *oracleSeed
	if seed == 0 {
		seed = 20261205
	}
	r := rand.New(rand.NewPCG(seed, 1))
	var envs []string
	for _, f := range Fields {
		if f.Env != "" && !slices.Contains(envs, f.Env) {
			envs = append(envs, f.Env)
		}
	}
	mismatch, refusedJSON := 0, 0
	for i := range *oracleN {
		env := slices.Clone(prodEnv)
		for range 1 + r.IntN(3) {
			env = append(env, envs[r.IntN(len(envs))]+"="+randomValues[r.IntN(len(randomValues))])
		}
		py, perr := pyFromEnv(t, o, env)
		c, gerr := Parse(env)
		var ue *UnsupportedError
		switch {
		case perr == nil && errors.As(gerr, &ue) && strings.Contains(ue.Msg, "NaN/Infinity"):
			refusedJSON++
		case (perr == nil) != (gerr == nil):
			mismatch++
			t.Errorf("case %d %v: python err %v, go err %v", i, env[len(prodEnv):], perr, gerr)
		case perr == nil:
			if d := compareValues(py, c); len(d) > 0 {
				mismatch++
				t.Errorf("case %d %v: %v", i, env[len(prodEnv):], d)
			}
		}
		if mismatch > 20 {
			t.Fatal("too many mismatches")
		}
	}
	t.Logf("random env: seed %d, cases %d, mismatches %d, NaN/Infinity JSON refused (DV-20) %d", seed, *oracleN, mismatch, refusedJSON)
}

// TestOracleEmbeddingsSides draws settings of the query, passage and knowledge text sides over the main embeddings ones.
func TestOracleEmbeddingsSides(t *testing.T) {
	o := startOracle(t)
	r := rand.New(rand.NewPCG(20261222, 1))
	var names []string
	for _, f := range Fields {
		if x, ok := strings.CutPrefix(f.Env, embeddingsPrefix); ok {
			names = append(names, x)
		}
	}
	names = append(names, "COHERE_OUTPUT_DIMENSIONS", "MAX_INPUT_TOKENS", "NOPE")
	values := append([]string{"cohere", "google", "8", "", "m"}, randomValues...)
	ok, refused := 0, 0
	for i := range 400 {
		env := slices.Clone(prodEnv)
		for range 1 + r.IntN(4) {
			x := names[r.IntN(len(names))]
			env = append(env, "HINDSIGHT_API_"+[]string{"", "QUERY_", "PASSAGE_", "KB_TEXT_"}[r.IntN(4)]+"EMBEDDINGS_"+x+"="+values[r.IntN(len(values))])
		}
		py, perr := pyFromEnv(t, o, env)
		_, gerr := Parse(env)
		if perr != nil || gerr != nil {
			refused++
			var oe *oracle.Error
			if perr == nil || gerr == nil || errors.As(perr, &oe) && !strings.Contains(oe.Msg, "(char ") && oe.Msg != strings.TrimPrefix(gerr.Error(), "invalid configuration: ") {
				t.Errorf("case %d %v:\npython %v\ngo     %v", i, env[len(prodEnv):], perr, gerr)
			}
			continue
		}
		ok++
		for _, side := range []string{QuerySide, PassageSide, KBTextSide} {
			s, err := EmbeddingsSide(env, side)
			if err != nil || (s != nil) != (py.Sides[side] != nil) {
				t.Errorf("case %d %v: %s side: go %v %v, python set %v", i, env[len(prodEnv):], side, s != nil, err, py.Sides[side] != nil)
				continue
			}
			if s == nil {
				continue
			}
			for name, g := range (&Config{Static: *s}).Values() {
				if w := py.Sides[side][name]; strings.HasPrefix(name, "embeddings_") && (w.T != g.T || !jsonEqual(w.V, g.V)) {
					t.Errorf("case %d %v: %s side %s: python %s %s, go %s %s", i, env[len(prodEnv):], side, name, w.T, w.V, g.T, g.V)
				}
			}
		}
	}
	t.Logf("%d accepted, %d refused", ok, refused)
}

// TestOracleReflectBudget draws the settings from_env sizes the reflect budget from (#7260).
func TestOracleReflectBudget(t *testing.T) {
	o := startOracle(t)
	r := rand.New(rand.NewPCG(20261219, 1))
	providers := []string{"ollama", "Ollama", "openai", ""}
	ints := []string{"", "0", "1", "4096", "8192", "32768", "131072", "1000000", "50000"}
	for i := range 600 {
		env := []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_LLM_PROVIDER=" + []string{"ollama", "Ollama", "openai"}[r.IntN(3)]}
		for _, k := range []string{"REFLECT_LLM_PROVIDER", "MENTAL_MODEL_REFRESH_LLM_PROVIDER"} {
			if v := providers[r.IntN(len(providers))]; v != "" || r.IntN(2) == 0 {
				env = append(env, "HINDSIGHT_API_"+k+"="+v)
			}
		}
		for _, prefix := range []string{"", "REFLECT_", "MENTAL_MODEL_REFRESH_", "RETAIN_"} {
			for n := range r.IntN(3) {
				base := fmt.Sprintf("HINDSIGHT_API_%sLLM_%d_", prefix, n+1)
				env = append(env, base+"PROVIDER="+providers[r.IntN(3)], base+"API_KEY=k")
			}
		}
		for _, k := range []string{"LLM_OLLAMA_NUM_CTX", "REFLECT_MAX_COMPLETION_TOKENS", "REFLECT_MAX_CONTEXT_TOKENS"} {
			if v := ints[r.IntN(len(ints))]; v != "" || r.IntN(2) == 0 {
				env = append(env, "HINDSIGHT_API_"+k+"="+v)
			}
		}
		py, perr := pyFromEnv(t, o, env)
		c, gerr := Parse(env)
		if (perr == nil) != (gerr == nil) {
			t.Errorf("case %d %v: python err %v, go err %v", i, env, perr, gerr)
			continue
		}
		if perr == nil {
			for _, d := range compareValues(py, c) {
				t.Errorf("case %d %v: %s", i, env, d)
			}
		}
	}
}
