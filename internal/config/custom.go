package config

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyre"
)

// prelude holds the values resolved before the field list; their errors come first.
type prelude struct {
	llmProvider                 string
	llmModel                    string
	workerSlotReservations      map[string]int
	llmTemperatureConsolidation *float64
}

func (p *parser) readPrelude() {
	p.pre.llmProvider = p.envOr(envLLMProvider, pyDefaultLLMProvider)
	if m := p.env(envLLMModel); m != nil && *m != "" {
		p.pre.llmModel = *m
	} else {
		p.pre.llmModel = defaultModelForProvider(p.pre.llmProvider)
	}
	p.pre.workerSlotReservations = p.parseWorkerSlotReservations()
	p.pre.llmTemperatureConsolidation = p.resolveOperationTemperature(envLLMTemperatureConsolidation, pyDefaultLLMTemperatureConsolidation)
}

func (p *parser) parseWorkerSlotReservations() map[string]int {
	out := map[string]int{}
	for _, d := range pyWorkerSlotTypeDefaults {
		reservedEnv := "HINDSIGHT_API_WORKER_" + strings.ToUpper(d.K) + "_RESERVED_SLOTS"
		legacyEnv := "HINDSIGHT_API_WORKER_" + strings.ToUpper(d.K) + "_MAX_SLOTS"
		rawReserved, rawLegacy := p.env(reservedEnv), p.env(legacyEnv)
		if rawReserved != nil && rawLegacy != nil {
			p.fail(fmt.Sprintf("Both %s and the deprecated %s are set; they configure the same value. Keep only %s.", reservedEnv, legacyEnv, reservedEnv))
			return out
		}
		if rawLegacy != nil {
			slog.Warn(fmt.Sprintf("%s is deprecated and will be removed in a future release. Despite its name it "+
				"reserves a *minimum* (floor), not a maximum. Rename it to %s.", legacyEnv, reservedEnv))
		}
		src := rawReserved
		if src == nil {
			src = rawLegacy
		}
		reserved := d.V
		if src != nil {
			reserved = p.pyInt(*src)
		}
		if p.failed() {
			return out
		}
		if reserved < 0 {
			p.fail(fmt.Sprintf("%s must be >= 0, got %d", reservedEnv, reserved))
			return out
		}
		if reserved > 0 {
			out[d.K] = reserved
		}
	}
	return out
}

func (p *parser) customLLMProvider() string { return p.pre.llmProvider }

func (p *parser) customLLMModel() string { return p.pre.llmModel }

func (p *parser) customWorkerSlotReservations() map[string]int { return p.pre.workerSlotReservations }

func (p *parser) customLLMTemperatureConsolidation() *float64 {
	return p.pre.llmTemperatureConsolidation
}

func (p *parser) customLLMTemperatureMentalModelRefresh() *float64 {
	raw := p.env(envLLMTemperatureMentalModelRefresh)
	if raw == nil {
		return p.pre.llmTemperatureConsolidation
	}
	return p.parseTemperature(*raw)
}

func (p *parser) customQueryAnalyzerLanguages() *[]string {
	raw := pyStrip(p.envOr(envQueryAnalyzerLanguages, ""))
	if raw == "" {
		return nil
	}
	return orNoneList(splitStripLower(raw, ","))
}

func parseGeminiServiceTier(v *string) (*string, error) {
	tier := orNone(v)
	if tier != nil && *tier != "flex" {
		return nil, cfgErr("Invalid HINDSIGHT_API_LLM_GEMINI_SERVICE_TIER: %s. Must be one of: flex.", pyRepr(*tier))
	}
	return tier, nil
}

func (p *parser) customLLMGeminiServiceTier() *string {
	if pyLower(p.pre.llmProvider) != "gemini" {
		return nil
	}
	tier, err := parseGeminiServiceTier(orNone(p.env(envLLMGeminiServiceTier)))
	if err != nil {
		p.fail(err.Error())
	}
	return tier
}

func (p *parser) customReflectLLMTimeout() *float64 {
	if v := p.env(envReflectLLMTimeout); v != nil && *v != "" {
		return ptr(p.pyFloat(*v))
	}
	if v := p.env(envLLMTimeout); v != nil && *v != "" {
		return nil
	}
	return ptr(float64(pyDefaultReflectLLMTimeout))
}

func (p *parser) customEmbeddingsCohereOutputDimensions() *int {
	if v := p.env(envEmbeddingsCohereOutputDimensions); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return nil
}

func (p *parser) customEmbeddingsMaxInputTokens() *int {
	v := orOptStr(orNone(p.env(envEmbeddingsMaxInputTokens)), p.env(envEmbeddingsLitellmSdkMaxInputTokens))
	if v == nil || *v == "" {
		return ptr(int(pyDefaultEmbeddingsMaxInputTokens))
	}
	n := p.pyInt(*v)
	if n > 0 {
		return &n
	}
	return nil
}

func (p *parser) customRerankerMaxTokensPerCandidate() *int {
	v := orOptStr(orNone(p.env(envRerankerMaxTokensPerCandidate)), p.env(envRerankerLitellmMaxTokensPerDoc))
	if v == nil || *v == "" {
		return nil
	}
	return ptr(p.pyInt(*v))
}

func (p *parser) customRecallStrategyBoosts() JSON {
	raw := p.envOr(envRecallStrategyBoosts, pyDefaultRecallStrategyBoosts)
	var keys []string
	boosts := map[string]string{}
	if pyStrip(raw) != "" {
		for _, entry := range strings.Split(raw, ",") {
			entry = pyStrip(entry)
			if entry == "" {
				continue
			}
			name, level, _ := strings.Cut(entry, ":")
			name = pyLower(pyStrip(name))
			level = pyLower(pyStrip(level))
			if level == "" {
				level = pyDefaultRecallBoostLevel
			}
			if !slices.Contains(pyRecallStrategyNames, name) || !slices.Contains(pyRecallBoostLevels, level) {
				continue
			}
			if _, seen := boosts[name]; !seen {
				keys = append(keys, name)
			}
			boosts[name] = level
		}
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:%q", k, boosts[k])
	}
	b.WriteByte('}')
	return JSON(b.String())
}

func (p *parser) customDecisionModelTimeout() float64 {
	if v := p.env(envDecisionModelTimeout); v != nil && *v != "" {
		return p.pyFloat(*v)
	}
	return pyDefaultDecisionModelTimeout
}

func (p *parser) customDecisionModelMaxConcurrent() int {
	if v := p.env(envDecisionModelMaxConcurrent); v != nil && *v != "" {
		return p.pyInt(*v)
	}
	return pyDefaultDecisionModelMaxConcurrent
}

func (p *parser) customDecisionModelMaxRequestTokens() *int {
	if v := p.env(envDecisionModelMaxRequestTokens); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return nil
}

func (p *parser) customRerankerTypesafeMaxConcurrent() int {
	if v := pyStrip(p.envOr(envRerankerTypesafeMaxConcurrent, "")); v != "" {
		return p.pyInt(v)
	}
	return 24
}

func (p *parser) customMCPEnabledTools() *[]string {
	if v := p.env(envMCPEnabledTools); v != nil && *v != "" {
		l := splitStrip(*v, ",")
		return &l
	}
	return nil
}

func (p *parser) customKBMaxFileMbByMediaType() map[string]int {
	limits := map[string]int{}
	for _, part := range strings.Split(p.envOr(envKBMaxFileMbByMediaType, ""), ",") {
		part = pyStrip(part)
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, "=")
		name, value = pyLower(pyStrip(name)), pyStrip(value)
		mb := 0
		if value != "" && strings.Trim(value, "0123456789") == "" {
			mb = p.pyInt(value)
		}
		if !slices.Contains(pyKBMediaTypes, name) || mb < 1 {
			p.fail(fmt.Sprintf("%s: expected <media type>=<MB> pairs with media types among %s, got %s",
				envKBMaxFileMbByMediaType, strings.Join(pyKBMediaTypes, ", "), pyRepr(part)))
			return nil
		}
		limits[name] = mb
	}
	return limits
}

func (p *parser) customReflectKBSearchBudget() string {
	budget := "mid"
	raw := p.env(envReflectKBSearchBudget)
	if raw != nil && *raw != "" {
		budget = *raw
	}
	budget = pyLower(pyStrip(budget))
	if !slices.Contains([]string{"low", "mid", "high"}, budget) {
		p.fail(fmt.Sprintf("%s: expected low, mid or high, got %s", envReflectKBSearchBudget, pyRepr(*raw)))
	}
	return budget
}

func (p *parser) customKBEmbedExcludeTags() *string {
	raw := orNone(p.env(envKBEmbedExcludeTags))
	if raw != nil {
		if _, err := pyre.Compile(*raw); err != nil {
			p.fail(fmt.Sprintf("%s is not a valid regular expression: %v", envKBEmbedExcludeTags, err))
			return nil
		}
	}
	return raw
}

// parseKBMediaTypes is _parse_kb_media_types, sorted.
func (p *parser) parseKBMediaTypes(env string) []string {
	names := splitStripLower(p.envOr(env, ""), ",")
	slices.Sort(names)
	names = slices.Compact(names)
	unknown := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(pyKBMediaTypes, n) })
	if len(unknown) > 0 {
		p.fail(fmt.Sprintf("%s: unknown media types %s (expected some of %s)", env,
			strings.Join(unknown, ", "), strings.Join(pyKBMediaTypes, ", ")))
	}
	return names
}

func (p *parser) customReflectKBSearchMediaTypes() *[]string {
	return orNoneList(p.parseKBMediaTypes(envReflectKBSearchMediaTypes))
}

func (p *parser) customKBDisabledMediaTypes() []string {
	return p.parseKBMediaTypes(envKBDisabledMediaTypes)
}

func (p *parser) customKBEmbeddingsDimensions() *int {
	if v := p.env(envKBEmbeddingsDimensions); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return nil
}

func (p *parser) customMentalModelMinRefreshIntervalSeconds() int {
	raw := pyStrip(p.envOr(envMentalModelMinRefreshIntervalSeconds, ""))
	if raw == "" {
		return max(0, pyDefaultMentalModelMinRefreshIntervalSeconds)
	}
	return max(0, p.pyInt(raw))
}

func (p *parser) customMigrationIsolation() string {
	raw := pyLower(pyStrip(p.envOr(envMigrationIsolation, pyDefaultMigrationIsolation)))
	if !slices.Contains(pyMigrationIsolationChoices, raw) {
		p.fail(fmt.Sprintf("%s must be one of %s, got %s", envMigrationIsolation, strings.Join(pyMigrationIsolationChoices, ", "), pyRepr(raw)))
	}
	return raw
}

// WorkerSlotTypes is the order of the per-type reserved pools, the order the claim visits them in.
func WorkerSlotTypes() []string {
	out := make([]string, len(pyWorkerSlotTypeDefaults))
	for i, d := range pyWorkerSlotTypeDefaults {
		out[i] = d.K
	}
	return out
}

func (p *parser) customQueryAnalyzer() string {
	raw := p.envOr(envQueryAnalyzer, "text2date")
	v := pyLower(pyStrip(raw))
	if v != "text2date" && v != "dateparser" {
		slog.Warn("Invalid query analyzer '" + raw + "', must be one of ('text2date', 'dateparser'). Defaulting to 'text2date'.")
		return "text2date"
	}
	return v
}

func (p *parser) customDecisionModelMaxQuestions() *int {
	if v := p.env(envDecisionModelMaxQuestions); v != nil && *v != "" {
		return ptr(p.pyInt(*v))
	}
	return nil
}

func (p *parser) customRetainChunking() string {
	v := pyStrip(pyLower(p.envOr(envRetainChunking, "fixed")))
	if v != "fixed" && v != "scan" {
		p.fail(fmt.Sprintf("Invalid retain chunking '%s', must be one of ('fixed', 'scan')", v))
	}
	return v
}

func (p *parser) customReflectMaxContextTokens() int {
	if v := p.env(envReflectMaxContextTokens); v != nil && *v != "" {
		return p.pyInt(*v)
	}
	return 100000
}

// sizeReflectBudget is from_env's Ollama step (#7260): with no explicit budget and a num_ctx, the
// budget fits the window when reflect, a page refresh or any of their chain members runs on Ollama.
func (p *parser) sizeReflectBudget(c *Config) {
	s := &c.Static
	if v := p.env(envReflectMaxContextTokens); (v != nil && *v != "") || s.LLMOllamaNumCtx == nil {
		return
	}
	reflect := s.LLMProvider
	if s.ReflectLLMProvider != nil && *s.ReflectLLMProvider != "" {
		reflect = *s.ReflectLLMProvider
	}
	refresh := reflect
	if s.MentalModelRefreshLLMProvider != nil && *s.MentalModelRefreshLLMProvider != "" {
		refresh = *s.MentalModelRefreshLLMProvider
	}
	providers := []string{reflect, refresh}
	for _, m := range slices.Concat(s.LLMMembers, s.ReflectLLMMembers, s.MentalModelRefreshLLMMembers) {
		providers = append(providers, m.Provider)
	}
	if slices.ContainsFunc(providers, func(v string) bool { return pyLower(v) == "ollama" }) {
		s.ReflectMaxContextTokens = reflectContextBudgetFor(*s.LLMOllamaNumCtx, s.ReflectMaxCompletionTokens)
	}
}

// reflectContextBudgetFor is _reflect_context_budget_for.
func reflectContextBudgetFor(numCtx int, completionCap *int) int {
	reply := numCtx / 4
	if completionCap != nil && *completionCap != 0 {
		reply = *completionCap
	}
	if reply >= numCtx {
		slog.Warn(fmt.Sprintf("%s=%d leaves no room in %s=%d: reflect will synthesize without gathering evidence. "+
			"Raise the context or lower the cap.", envReflectMaxCompletionTokens, reply, envLLMOllamaNumCtx, numCtx))
	}
	return max(1, min(100000, int(float64(numCtx-reply)*0.9)))
}
