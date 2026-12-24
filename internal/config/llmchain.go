package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// LLMMember is one extra model of an operation's chain, read from HINDSIGHT_API_[<OP>_]LLM_<n>_*; the
// unindexed settings are member 0. A nil Timeout or MaxRetries inherits the operation's.
type LLMMember struct {
	Env               string   `json:"-"` // the variables' common prefix, ending in "_"
	Provider          string   `json:"provider"`
	APIKey            *string  `json:"api_key"`
	Model             string   `json:"model"`
	BaseURL           *string  `json:"base_url"`
	ReasoningEffort   *string  `json:"reasoning_effort"`
	ExtraBody         JSON     `json:"extra_body"`
	DefaultHeaders    JSON     `json:"default_headers"`
	GeminiServiceTier *string  `json:"gemini_service_tier"`
	CacheAffinity     *string  `json:"cache_affinity"`
	BedrockTier       *string  `json:"bedrock_service_tier"`
	VertexaiProject   *string  `json:"vertexai_project_id"`
	VertexaiRegion    *string  `json:"vertexai_region"`
	VertexaiKeyFile   *string  `json:"vertexai_service_account_key"`
	CodexHome         *string  `json:"codex_home"`
	Timeout           *float64 `json:"timeout"`
	MaxRetries        *int     `json:"max_retries"`
}

// Strategy modes.
const (
	LLMFailover   = "failover"
	LLMRoundRobin = "round-robin"
	LLMMetadata   = "metadata"
)

// LLMRoute sends a retained item whose metadata has Key with the text Value to member Member.
type LLMRoute struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Member int    `json:"member"`
}

// LLMStrategy is how a request goes across the members of a chain. Weights belong to round-robin,
// Routes to metadata.
type LLMStrategy struct {
	Mode            string     `json:"mode"`
	Weights         []int      `json:"weights"`
	Routes          []LLMRoute `json:"routes"`
	CooldownSeconds int        `json:"cooldown_seconds"`
}

func (p *parser) customLLMMembers() []LLMMember              { return p.llmMembers("") }
func (p *parser) customRetainLLMMembers() []LLMMember        { return p.llmMembers("RETAIN_") }
func (p *parser) customReflectLLMMembers() []LLMMember       { return p.llmMembers("REFLECT_") }
func (p *parser) customConsolidationLLMMembers() []LLMMember { return p.llmMembers("CONSOLIDATION_") }
func (p *parser) customMentalModelRefreshLLMMembers() []LLMMember {
	return p.llmMembers("MENTAL_MODEL_REFRESH_")
}

func (p *parser) customLLMStrategy() *LLMStrategy        { return p.llmStrategy(envLLMStrategy) }
func (p *parser) customRetainLLMStrategy() *LLMStrategy  { return p.llmStrategy(envRetainLLMStrategy) }
func (p *parser) customReflectLLMStrategy() *LLMStrategy { return p.llmStrategy(envReflectLLMStrategy) }
func (p *parser) customConsolidationLLMStrategy() *LLMStrategy {
	return p.llmStrategy(envConsolidationLLMStrategy)
}
func (p *parser) customMentalModelRefreshLLMStrategy() *LLMStrategy {
	return p.llmStrategy(envMentalModelRefreshLLMStrategy)
}

var providersWithoutAPIKey = []string{"ollama", "lmstudio", "llamacpp", "openai-codex", "chatgpt", "claude-code", "cursor",
	"antigravity", "github-copilot", "mock", "none", "vertexai", "litellm", "litellmrouter", "bedrock", "nous", "xai-oauth"}

func (p *parser) requiresAPIKey(provider string) bool {
	if strings.Contains(provider, ":") {
		return false
	}
	provider = pyLower(provider)
	if provider == "anthropic" && orNone(p.env("ANTHROPIC_FEDERATION_RULE_ID")) != nil {
		return false
	}
	return !slices.Contains(providersWithoutAPIKey, provider)
}

// llmMembers reads the members of index 1, 2, ... up to the first index without a provider.
func (p *parser) llmMembers(prefix string) []LLMMember {
	members := []LLMMember{}
	for index := 1; !p.failed(); index++ {
		m := LLMMember{Env: "HINDSIGHT_API_" + prefix + "LLM_" + strconv.Itoa(index) + "_"}
		env := func(suffix string) *string { return orNone(p.env(m.Env + suffix)) }
		if m.Provider = orStr(env("PROVIDER"), ""); m.Provider == "" {
			break
		}
		if m.APIKey = env("API_KEY"); m.APIKey == nil && p.requiresAPIKey(m.Provider) {
			p.fail(fmt.Sprintf("%sAPI_KEY is required for provider '%s' (member %d of the multi-LLM chain).", m.Env, m.Provider, index))
			break
		}
		m.Model = orStr(env("MODEL"), defaultModelForProvider(m.Provider))
		m.BaseURL = env("BASE_URL")
		m.ReasoningEffort = env("REASONING_EFFORT")
		m.ExtraBody = p.jsonLoads(p.envOr(m.Env+"EXTRA_BODY", "null"))
		m.DefaultHeaders = p.jsonLoads(p.envOr(m.Env+"DEFAULT_HEADERS", "null"))
		m.CacheAffinity = env("CACHE_AFFINITY")
		m.BedrockTier = env("BEDROCK_SERVICE_TIER")
		m.VertexaiProject = env("VERTEXAI_PROJECT_ID")
		m.VertexaiRegion = env("VERTEXAI_REGION")
		m.VertexaiKeyFile = env("VERTEXAI_SERVICE_ACCOUNT_KEY")
		m.CodexHome = env("CODEX_HOME")
		if pyLower(m.Provider) == "gemini" {
			tier, err := parseGeminiServiceTier(env("GEMINI_SERVICE_TIER"))
			if err != nil {
				p.failErr(err)
			}
			m.GeminiServiceTier = tier
		}
		if raw := p.env(m.Env + "TIMEOUT"); raw != nil && pyStrip(*raw) != "" {
			m.Timeout = ptr(p.memberFloat(m.Env+"TIMEOUT", 0))
		}
		m.MaxRetries = p.memberOptInt(m.Env+"MAX_RETRIES", nil)
		members = append(members, m)
	}
	return members
}

// llmStrategy parses a strategy. Its errors name the global variable for every operation, as the
// original's do.
func (p *parser) llmStrategy(name string) *LLMStrategy {
	text := pyStrip(p.envOr(name, ""))
	if text == "" || p.failed() {
		return nil
	}
	v, err := pyjson.LoadsString(text)
	var de *pyjson.DecodeError
	switch {
	case errors.As(err, &de):
		p.fail("Invalid " + envLLMStrategy + ": invalid JSON: " + de.Error())
		return nil
	case err != nil:
		p.failErr(err)
		return nil
	}
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		p.fail("Invalid LLM strategy: expected a JSON object, got " + pyval.TypeName(v))
		return nil
	}
	c := &strategyCheck{}
	s := c.strategy(m)
	if len(c.errs) > 0 {
		p.fail("Invalid " + envLLMStrategy + ": " + strings.Join(c.errs, "; "))
		return nil
	}
	return s
}

// strategyCheck reads the strategy object and collects what pydantic says about it.
type strategyCheck struct{ errs []string }

func (c *strategyCheck) bad(path, msg string) {
	if path != "" {
		msg = path + ": " + msg
	}
	c.errs = append(c.errs, msg)
}

func (c *strategyCheck) str(m *pyjson.OrderedMap, path, key string) string {
	v, ok := m.Get(key)
	if !ok {
		c.bad(path+key, "Field required")
		return ""
	}
	s, ok := v.(string)
	if !ok {
		c.bad(path+key, "Input should be a valid string")
	}
	return s
}

func (c *strategyCheck) integer(v any, path string) int {
	if !pyval.IsInt(v) {
		c.bad(path, "Input should be a valid integer")
		return 0
	}
	n, _ := pyval.BigInt(v)
	if !n.IsInt64() || n.Int64() > math.MaxInt32 || n.Int64() < math.MinInt32 {
		return math.MaxInt32 * n.Sign()
	}
	return int(n.Int64())
}

func (c *strategyCheck) natural(v any, path string) int {
	before := len(c.errs)
	n := c.integer(v, path)
	if len(c.errs) == before && n < 0 {
		c.bad(path, "Input should be greater than or equal to 0")
	}
	return n
}

func (c *strategyCheck) list(m *pyjson.OrderedMap, key string) ([]any, bool) {
	v, _ := m.Get(key)
	if v == nil {
		return nil, false
	}
	l, ok := v.([]any)
	if !ok {
		c.bad(key, "Input should be a valid list")
	}
	return l, ok
}

func (c *strategyCheck) extras(m *pyjson.OrderedMap, path string, known ...string) {
	for _, k := range m.Keys() {
		if !slices.Contains(known, k) {
			c.bad(path+k, "Extra inputs are not permitted")
		}
	}
}

func (c *strategyCheck) strategy(m *pyjson.OrderedMap) *LLMStrategy {
	s := &LLMStrategy{CooldownSeconds: 60}
	s.Mode = c.str(m, "", "mode")
	if len(c.errs) == 0 && !slices.Contains([]string{LLMFailover, LLMRoundRobin, LLMMetadata}, s.Mode) {
		c.bad("mode", "Invalid LLM strategy mode "+pyRepr(s.Mode)+". Must be one of: failover, round-robin, metadata.")
	}
	if l, ok := c.list(m, "weights"); ok {
		s.Weights = []int{}
		for i, v := range l {
			s.Weights = append(s.Weights, c.integer(v, "weights."+strconv.Itoa(i)))
		}
	}
	if l, ok := c.list(m, "routes"); ok {
		s.Routes = []LLMRoute{}
		for i, v := range l {
			s.Routes = append(s.Routes, c.route(v, "routes."+strconv.Itoa(i)))
		}
	}
	if v, ok := m.Get("cooldown_seconds"); ok {
		s.CooldownSeconds = c.natural(v, "cooldown_seconds")
	}
	c.extras(m, "", "mode", "weights", "routes", "cooldown_seconds")
	if len(c.errs) > 0 {
		return nil
	}
	switch {
	case s.Weights != nil && s.Mode != LLMRoundRobin:
		c.bad("", "LLM strategy 'weights' is only valid with mode 'round-robin'.")
	case s.Weights != nil && (len(s.Weights) == 0 || slices.Min(s.Weights) <= 0):
		c.bad("", "LLM strategy 'weights' must be a non-empty list of positive integers.")
	case s.Mode == LLMMetadata && len(s.Routes) == 0:
		c.bad("", "LLM strategy 'routes' must be a non-empty list with mode 'metadata'.")
	case s.Mode != LLMMetadata && s.Routes != nil:
		c.bad("", "LLM strategy 'routes' is only valid with mode 'metadata'.")
	}
	return s
}

func (c *strategyCheck) route(v any, path string) LLMRoute {
	m, ok := v.(*pyjson.OrderedMap)
	if !ok {
		c.bad(path, "Input should be a valid dictionary or instance of LLMMetadataRoute")
		return LLMRoute{}
	}
	path += "."
	before := len(c.errs)
	r := LLMRoute{Key: c.str(m, path, "key")}
	if len(c.errs) == before && r.Key == "" {
		c.bad(path+"key", "String should have at least 1 character")
	}
	r.Value = c.str(m, path, "value")
	if member, ok := m.Get("member"); ok {
		r.Member = c.natural(member, path+"member")
	} else {
		c.bad(path+"member", "Field required")
	}
	c.extras(m, path, "key", "value", "member")
	return r
}
