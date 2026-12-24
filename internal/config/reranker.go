package config

import (
	"fmt"
	"slices"
	"strconv"
)

// RerankMember is one reranker of the failover chain, with the settings of the providers the
// port calls. Member 0 is the unindexed HINDSIGHT_API_RERANKER_* configuration; members 1..N read
// HINDSIGHT_API_RERANKER_<n>_* alone and inherit nothing from the primary or the shared keys.
type RerankMember struct {
	Index                   int     `json:"index"`
	Provider                string  `json:"provider"`
	MaxTokensPerCandidate   *int    `json:"max_tokens_per_candidate"`
	LocalModel              string  `json:"local_model"`
	LocalMaxConcurrent      int     `json:"local_max_concurrent"`
	LocalTimeout            float64 `json:"local_timeout"`
	TeiURL                  *string `json:"tei_url"`
	TeiBatchSize            int     `json:"tei_batch_size"`
	TeiMaxConcurrent        int     `json:"tei_max_concurrent"`
	TeiHTTPTimeout          float64 `json:"tei_http_timeout"`
	CohereAPIKey            *string `json:"cohere_api_key"`
	CohereModel             string  `json:"cohere_model"`
	CohereBaseURL           *string `json:"cohere_base_url"`
	CohereTimeout           float64 `json:"cohere_timeout"`
	CohereMaxConcurrent     int     `json:"cohere_max_concurrent"`
	OpenrouterAPIKey        *string `json:"openrouter_api_key"`
	OpenrouterModel         string  `json:"openrouter_model"`
	OpenrouterBaseURL       string  `json:"openrouter_base_url"`
	OpenrouterTimeout       float64 `json:"openrouter_timeout"`
	OpenrouterExtraBody     JSON    `json:"openrouter_extra_body"`
	LitellmAPIBase          string  `json:"litellm_api_base"`
	LitellmAPIKey           *string `json:"litellm_api_key"`
	LitellmModel            string  `json:"litellm_model"`
	LitellmTimeout          float64 `json:"litellm_timeout"`
	ZeroentropyAPIKey       *string `json:"zeroentropy_api_key"`
	ZeroentropyModel        string  `json:"zeroentropy_model"`
	ZeroentropyBaseURL      *string `json:"zeroentropy_base_url"`
	ZeroentropyTimeout      float64 `json:"zeroentropy_timeout"`
	SiliconflowAPIKey       *string `json:"siliconflow_api_key"`
	SiliconflowModel        string  `json:"siliconflow_model"`
	SiliconflowBaseURL      string  `json:"siliconflow_base_url"`
	SiliconflowTimeout      float64 `json:"siliconflow_timeout"`
	NvidiaAPIKey            *string `json:"nvidia_api_key"`
	NvidiaModel             string  `json:"nvidia_model"`
	NvidiaBaseURL           string  `json:"nvidia_base_url"`
	NvidiaTimeout           float64 `json:"nvidia_timeout"`
	NvidiaBatchSize         int     `json:"nvidia_batch_size"`
	NvidiaMaxConcurrent     int     `json:"nvidia_max_concurrent"`
	HindsightAPIKey         *string `json:"hindsight_api_key"`
	AlibabaAPIKey           *string `json:"alibaba_api_key"`
	AlibabaModel            string  `json:"alibaba_model"`
	AlibabaTimeout          float64 `json:"alibaba_timeout"`
	AlibabaBaseURL          string  `json:"alibaba_base_url"`
	AlibabaInstruct         *string `json:"alibaba_instruct"`
	GoogleModel             string  `json:"google_model"`
	GoogleProjectID         *string `json:"google_project_id"`
	GoogleServiceAccountKey *string `json:"google_service_account_key"`
	GoogleTimeout           float64 `json:"google_timeout"`
	TypesafeAPIKey          *string `json:"typesafe_api_key"`
	TypesafeModel           string  `json:"typesafe_model"`
	TypesafeBaseURL         string  `json:"typesafe_base_url"`
	TypesafeTimeout         float64 `json:"typesafe_timeout"`
	TypesafeMaxConcurrent   int     `json:"typesafe_max_concurrent"`
	TypesafePruneCandidates bool    `json:"typesafe_prune_candidates"`
}

// EnvName is the variable the member reads suffix from.
func (m RerankMember) EnvName(suffix string) string {
	if m.Index == 0 {
		return "HINDSIGHT_API_RERANKER_" + suffix
	}
	return "HINDSIGHT_API_RERANKER_" + strconv.Itoa(m.Index) + "_" + suffix
}

// RerankerChain is the primary reranker followed by the indexed members.
func (s *StaticConfig) RerankerChain() []RerankMember {
	return append([]RerankMember{{
		Provider: s.RerankerProvider, MaxTokensPerCandidate: s.RerankerMaxTokensPerCandidate,
		LocalModel: s.RerankerLocalModel, LocalMaxConcurrent: s.RerankerLocalMaxConcurrent, LocalTimeout: s.RerankerLocalTimeout,
		TeiURL: s.RerankerTeiURL, TeiBatchSize: s.RerankerTeiBatchSize, TeiMaxConcurrent: s.RerankerTeiMaxConcurrent,
		TeiHTTPTimeout: s.RerankerTeiHTTPTimeout,
		CohereAPIKey:   s.RerankerCohereAPIKey, CohereModel: s.RerankerCohereModel, CohereBaseURL: s.RerankerCohereBaseURL,
		CohereTimeout: s.RerankerCohereTimeout, CohereMaxConcurrent: s.RerankerCohereMaxConcurrent,
		OpenrouterAPIKey: s.RerankerOpenrouterAPIKey, OpenrouterModel: s.RerankerOpenrouterModel,
		OpenrouterBaseURL: s.RerankerOpenrouterBaseURL, OpenrouterTimeout: s.RerankerOpenrouterTimeout,
		OpenrouterExtraBody: s.RerankerOpenrouterExtraBody,
		LitellmAPIBase:      s.RerankerLitellmAPIBase, LitellmAPIKey: s.RerankerLitellmAPIKey, LitellmModel: s.RerankerLitellmModel,
		LitellmTimeout:    s.RerankerLitellmTimeout,
		ZeroentropyAPIKey: s.RerankerZeroentropyAPIKey, ZeroentropyModel: s.RerankerZeroentropyModel,
		ZeroentropyBaseURL: s.RerankerZeroentropyBaseURL, ZeroentropyTimeout: s.RerankerZeroentropyTimeout,
		SiliconflowAPIKey: s.RerankerSiliconflowAPIKey, SiliconflowModel: s.RerankerSiliconflowModel,
		SiliconflowBaseURL: s.RerankerSiliconflowBaseURL, SiliconflowTimeout: s.RerankerSiliconflowTimeout,
		NvidiaAPIKey: s.RerankerNvidiaAPIKey, NvidiaModel: s.RerankerNvidiaModel, NvidiaBaseURL: s.RerankerNvidiaBaseURL,
		NvidiaTimeout: s.RerankerNvidiaTimeout, NvidiaBatchSize: s.RerankerNvidiaBatchSize, NvidiaMaxConcurrent: s.RerankerNvidiaMaxConcurrent,
		HindsightAPIKey: s.RerankerHindsightAPIKey,
		AlibabaAPIKey:   s.RerankerAlibabaAPIKey, AlibabaModel: s.RerankerAlibabaModel, AlibabaTimeout: s.RerankerAlibabaTimeout,
		AlibabaBaseURL: s.RerankerAlibabaBaseURL, AlibabaInstruct: s.RerankerAlibabaInstruct,
		GoogleModel: s.RerankerGoogleModel, GoogleProjectID: s.RerankerGoogleProjectID,
		GoogleServiceAccountKey: s.RerankerGoogleServiceAccountKey, GoogleTimeout: s.RerankerGoogleTimeout,
		TypesafeAPIKey: s.RerankerTypesafeAPIKey, TypesafeModel: s.RerankerTypesafeModel, TypesafeBaseURL: s.RerankerTypesafeBaseURL,
		TypesafeTimeout: s.RerankerTypesafeTimeout, TypesafeMaxConcurrent: s.RerankerTypesafeMaxConcurrent,
		TypesafePruneCandidates: s.RerankerTypesafePruneCandidates,
	}}, s.RerankerMembers...)
}

func (p *parser) memberOptInt(name string, def *int) *int {
	raw := p.env(name)
	if raw == nil || pyStrip(*raw) == "" {
		return def
	}
	n, err := parsePyInt(*raw)
	if err != nil {
		p.fail(fmt.Sprintf("Invalid %s: expected an integer, got %s", name, pyRepr(*raw)))
	}
	return &n
}

func (p *parser) memberFloat(name string, def float64) float64 {
	raw := p.env(name)
	if raw == nil || pyStrip(*raw) == "" {
		return def
	}
	f, err := parsePyFloat(*raw)
	if err != nil {
		p.fail(fmt.Sprintf("Invalid %s: expected a number, got %s", name, pyRepr(*raw)))
	}
	return f
}

// customRerankerMembers reads the members of index 1, 2, ... up to the first index without a
// provider.
func (p *parser) customRerankerMembers() []RerankMember {
	members := []RerankMember{}
	for index := 1; ; index++ {
		m := RerankMember{Index: index}
		env := func(suffix string) *string { return orNone(p.env(m.EnvName(suffix))) }
		str := func(suffix, def string) string { return orStr(env(suffix), def) }
		if m.Provider = str("PROVIDER", ""); m.Provider == "" {
			return members
		}
		const timeout = 60.0
		m.MaxTokensPerCandidate = p.memberOptInt(m.EnvName("MAX_TOKENS_PER_CANDIDATE"),
			p.memberOptInt(m.EnvName("LITELLM_MAX_TOKENS_PER_DOC"), nil))
		m.LocalModel = str("LOCAL_MODEL", "hindsight-ai/hs-rerank-1")
		m.LocalMaxConcurrent = *p.memberOptInt(m.EnvName("LOCAL_MAX_CONCURRENT"), ptr(4))
		m.LocalTimeout = p.memberFloat(m.EnvName("LOCAL_TIMEOUT"), 300.0)
		m.TeiURL = env("TEI_URL")
		m.TeiBatchSize = *p.memberOptInt(m.EnvName("TEI_BATCH_SIZE"), ptr(128))
		m.TeiMaxConcurrent = *p.memberOptInt(m.EnvName("TEI_MAX_CONCURRENT"), ptr(8))
		m.TeiHTTPTimeout = p.memberFloat(m.EnvName("TEI_HTTP_TIMEOUT"), 30.0)
		m.CohereAPIKey = env("COHERE_API_KEY")
		m.CohereModel = str("COHERE_MODEL", "rerank-english-v3.0")
		m.CohereBaseURL = env("COHERE_BASE_URL")
		m.CohereTimeout = p.memberFloat(m.EnvName("COHERE_TIMEOUT"), timeout)
		m.CohereMaxConcurrent = *p.memberOptInt(m.EnvName("COHERE_MAX_CONCURRENT"), ptr(16))
		m.OpenrouterAPIKey = env("OPENROUTER_API_KEY")
		m.OpenrouterModel = str("OPENROUTER_MODEL", "cohere/rerank-v3.5")
		m.OpenrouterBaseURL = str("OPENROUTER_BASE_URL", "https://openrouter.ai/api/v1/rerank")
		m.OpenrouterTimeout = p.memberFloat(m.EnvName("OPENROUTER_TIMEOUT"), timeout)
		m.OpenrouterExtraBody = p.jsonLoads(p.envOr(m.EnvName("OPENROUTER_EXTRA_BODY"), "null"))
		m.LitellmAPIBase = str("LITELLM_API_BASE", "http://localhost:4000")
		m.LitellmAPIKey = env("LITELLM_API_KEY")
		m.LitellmModel = str("LITELLM_MODEL", "cohere/rerank-english-v3.0")
		m.LitellmTimeout = p.memberFloat(m.EnvName("LITELLM_TIMEOUT"), timeout)
		m.ZeroentropyAPIKey = env("ZEROENTROPY_API_KEY")
		m.ZeroentropyModel = str("ZEROENTROPY_MODEL", "zerank-2")
		m.ZeroentropyBaseURL = env("ZEROENTROPY_BASE_URL")
		m.ZeroentropyTimeout = p.memberFloat(m.EnvName("ZEROENTROPY_TIMEOUT"), timeout)
		m.SiliconflowAPIKey = env("SILICONFLOW_API_KEY")
		m.SiliconflowModel = str("SILICONFLOW_MODEL", "BAAI/bge-reranker-v2-m3")
		m.SiliconflowBaseURL = str("SILICONFLOW_BASE_URL", "https://api.siliconflow.cn/v1")
		m.SiliconflowTimeout = p.memberFloat(m.EnvName("SILICONFLOW_TIMEOUT"), timeout)
		m.NvidiaAPIKey = env("NVIDIA_API_KEY")
		m.NvidiaModel = str("NVIDIA_MODEL", "nvidia/llama-nemotron-rerank-vl-1b-v2")
		m.NvidiaBaseURL = str("NVIDIA_BASE_URL", "https://ai.api.nvidia.com/v1")
		m.NvidiaTimeout = p.memberFloat(m.EnvName("NVIDIA_TIMEOUT"), timeout)
		m.NvidiaBatchSize = *p.memberOptInt(m.EnvName("NVIDIA_BATCH_SIZE"), ptr(512))
		m.NvidiaMaxConcurrent = *p.memberOptInt(m.EnvName("NVIDIA_MAX_CONCURRENT"), ptr(8))
		m.TypesafeAPIKey = env("TYPESAFE_API_KEY")
		m.TypesafeModel = str("TYPESAFE_MODEL", "jev-latest")
		m.TypesafeBaseURL = str("TYPESAFE_BASE_URL", "https://api.typesafe.ai")
		m.TypesafeTimeout = p.memberFloat(m.EnvName("TYPESAFE_TIMEOUT"), timeout)
		m.TypesafeMaxConcurrent = *p.memberOptInt(m.EnvName("TYPESAFE_MAX_CONCURRENT"), ptr(24))
		m.TypesafePruneCandidates = slices.Contains([]string{"true", "1", "yes"}, pyLower(pyStrip(p.envOr(m.EnvName("TYPESAFE_PRUNE_CANDIDATES"), ""))))
		m.HindsightAPIKey = env("HINDSIGHT_API_KEY")
		m.AlibabaAPIKey = env("ALIBABA_API_KEY")
		m.AlibabaModel = str("ALIBABA_MODEL", "qwen3-rerank")
		m.AlibabaTimeout = p.memberFloat(m.EnvName("ALIBABA_TIMEOUT"), timeout)
		m.AlibabaBaseURL = str("ALIBABA_BASE_URL", "https://dashscope.aliyuncs.com/compatible-api/v1/reranks")
		m.AlibabaInstruct = env("ALIBABA_INSTRUCT")
		m.GoogleModel = str("GOOGLE_MODEL", "semantic-ranker-default-004")
		m.GoogleProjectID = env("GOOGLE_PROJECT_ID")
		m.GoogleServiceAccountKey = env("GOOGLE_SERVICE_ACCOUNT_KEY")
		m.GoogleTimeout = p.memberFloat(m.EnvName("GOOGLE_TIMEOUT"), timeout)
		members = append(members, m)
		if p.failed() {
			return members
		}
	}
}
