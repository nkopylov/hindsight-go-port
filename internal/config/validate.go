package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
)

var pgIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func cfgErr(format string, args ...any) error { return &Error{Msg: fmt.Sprintf(format, args...)} }

// validate rejects invalid combinations and normalises a few fields in place.
func (c *Config) validate() error {
	s, b := &c.Static, &c.Bank
	for _, op := range pyDecisionModelOperations {
		if err := c.checkDecisionModel(op); err != nil {
			return err
		}
	}
	if s.KBRerankerURL != nil && *s.KBRerankerURL != "" && (s.KBRerankerModel == nil || *s.KBRerankerModel == "") {
		return cfgErr("%s is required when %s is set", envKBRerankerModel, envKBRerankerURL)
	}
	if !slices.Contains(pyConfigurableExtensions, pyLower(s.VectorExtension)) {
		return cfgErr("Invalid vector_extension: %s. Must be one of: %s", s.VectorExtension, strings.Join(pyConfigurableExtensions, ", "))
	}
	if s.AnnIterativeScan && s.AnnMaxScanTuples < 1 {
		return cfgErr("Invalid ann_max_scan_tuples: %d. Must be >= 1 when iterative ANN scans are enabled (set %s=false to disable them)", s.AnnMaxScanTuples, envAnnIterativeScan)
	}
	if !(s.EntityTrgmSimilarityThreshold > 0 && s.EntityTrgmSimilarityThreshold <= 1) {
		return cfgErr("Invalid entity_trgm_similarity_threshold: %s. Must be greater than 0 and at most 1.", pyFloatStr(s.EntityTrgmSimilarityThreshold))
	}
	if !(s.RecencyAlpha >= 0 && s.RecencyAlpha <= 1) {
		return cfgErr("Invalid recency_alpha: %s. Must be between 0 and 1.", pyFloatStr(s.RecencyAlpha))
	}
	if !(s.EntityIntrabatchMergeSimilarity > 0 && s.EntityIntrabatchMergeSimilarity <= 1) {
		return cfgErr("Invalid entity_intrabatch_merge_similarity: %s. Must be greater than 0 and at most 1.", pyFloatStr(s.EntityIntrabatchMergeSimilarity))
	}
	if !(s.EntityMergeMinSimilarity > 0 && s.EntityMergeMinSimilarity <= 1) {
		return cfgErr("Invalid entity_merge_min_similarity: %s. Must be greater than 0 and at most 1.", pyFloatStr(s.EntityMergeMinSimilarity))
	}
	if !slices.Contains(pyValidTextSearchExtensions, s.TextSearchExtension) {
		return cfgErr("Invalid text_search_extension: %s. Must be one of: %s", s.TextSearchExtension, strings.Join(pyValidTextSearchExtensions, ", "))
	}
	if !pgIdentRe.MatchString(s.TextSearchExtensionNativeLanguage) {
		return cfgErr("Invalid text_search_extension_native_language: %s. Must be a valid PostgreSQL identifier (letters, digits, underscores; not starting with a digit). Examples: 'english', 'french', 'simple', 'zhparser'.", pyRepr(s.TextSearchExtensionNativeLanguage))
	}
	switch schema := pyLower(pyStrip(s.TextSearchExtensionPgSearchFunctionSchema)); {
	case schema == "":
		s.TextSearchExtensionPgSearchFunctionSchema = pyDefaultTextSearchExtensionPgSearchFunctionSchema
	case !pgIdentRe.MatchString(schema):
		return cfgErr("Invalid text_search_extension_pg_search_function_schema: %s. Must be a valid PostgreSQL identifier (letters, digits, underscores; not starting with a digit). Examples: 'paradedb', 'pgsearch'.", pyRepr(s.TextSearchExtensionPgSearchFunctionSchema))
	default:
		s.TextSearchExtensionPgSearchFunctionSchema = schema
	}
	tok, err := normalizePgSearchTokenizer(s.TextSearchExtensionPgSearchTokenizer)
	if err != nil {
		return err
	}
	s.TextSearchExtensionPgSearchTokenizer = tok
	for _, f := range []struct {
		name string
		v    float64
	}{
		{"semantic_min_similarity", s.SemanticMinSimilarity},
		{"graph_seed_min_similarity", s.GraphSeedMinSimilarity},
		{"temporal_semantic_min_similarity", s.TemporalSemanticMinSimilarity},
		{"semantic_link_min_similarity", s.SemanticLinkMinSimilarity},
		{"text_search_extension_native_max_term_doc_freq", s.TextSearchExtensionNativeMaxTermDocFreq},
	} {
		if !(f.v >= 0 && f.v <= 1) {
			return cfgErr("Invalid %s: %s. Must be between 0.0 and 1.0", f.name, pyFloatStr(f.v))
		}
	}
	if s.Bm25MaxQueryTerms < 0 {
		return cfgErr("Invalid bm25_max_query_terms: %d. Must be >= 0", s.Bm25MaxQueryTerms)
	}
	if t := s.LLMBedrockServiceTier; t != nil && !slices.Contains([]string{"flex", "priority", "reserved"}, *t) {
		return cfgErr("Invalid HINDSIGHT_API_LLM_BEDROCK_SERVICE_TIER: %s. Must be one of: flex, priority, reserved. Note: 'standard' is not a valid Bedrock service tier -- use unset for default tier.", pyRepr(*t))
	}
	tier, err := parseGeminiServiceTier(s.LLMGeminiServiceTier)
	if err != nil {
		return err
	}
	s.LLMGeminiServiceTier = tier
	if s.LLMProvider == "none" {
		b.RetainExtractionMode = "chunks"
		b.EnableObservations = false
	}
	if b.RetainChunkSize < 1 {
		return cfgErr("HINDSIGHT_API_RETAIN_CHUNK_SIZE must be >= 1, got %d", b.RetainChunkSize)
	}
	if b.RetainStructuredChunkSize != nil && *b.RetainStructuredChunkSize < 1 {
		return cfgErr("HINDSIGHT_API_RETAIN_STRUCTURED_CHUNK_SIZE must be >= 1, got %d", *b.RetainStructuredChunkSize)
	}
	for _, f := range []struct {
		name string
		v    int
	}{
		{envRetainMaxAttachmentsPerChunk, b.RetainMaxAttachmentsPerChunk},
		{envRetainAttachmentMaxSizeMb, s.RetainAttachmentMaxSizeMb},
		{envRetainAttachmentMaxCount, s.RetainAttachmentMaxCount},
	} {
		if f.v < 1 {
			return cfgErr("%s must be >= 1, got %d", f.name, f.v)
		}
	}
	// Python's -(-size // 4): the char-sized chunk rounded up to tokens at ~4 chars per token.
	neg := -b.RetainChunkSize
	chunkTokens := neg / 4
	if neg%4 != 0 && neg < 0 {
		chunkTokens--
	}
	chunkTokens = -chunkTokens
	if s.LLMProvider != "none" && s.RetainMaxCompletionTokens <= chunkTokens {
		model := s.LLMModel
		if s.RetainLLMModel != nil && *s.RetainLLMModel != "" {
			model = *s.RetainLLMModel
		}
		provider := s.LLMProvider
		if s.RetainLLMProvider != nil && *s.RetainLLMProvider != "" {
			provider = *s.RetainLLMProvider
		}
		return cfgErr("Invalid configuration: HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS (%d) must be greater than HINDSIGHT_API_RETAIN_CHUNK_SIZE (%d chars ≈ %d tokens). \n\nYou have two options to fix this:\n  1. Increase HINDSIGHT_API_RETAIN_MAX_COMPLETION_TOKENS to a value > %d\n  2. Use a model that supports at least %d output tokens\n     (current model: %s, provider: %s)",
			s.RetainMaxCompletionTokens, b.RetainChunkSize, chunkTokens, chunkTokens, s.RetainMaxCompletionTokens, model, provider)
	}
	total := 0
	var details []string
	for _, d := range pyWorkerSlotTypeDefaults {
		if v, ok := s.WorkerSlotReservations[d.K]; ok {
			total += v
			details = append(details, d.K+"="+strconv.Itoa(v))
		}
	}
	if total > s.WorkerMaxSlots {
		return cfgErr("Sum of per-operation slot reservations (%d: %s) exceeds worker_max_slots (%d). Reduce reservations or increase HINDSIGHT_API_WORKER_MAX_SLOTS.", total, strings.Join(details, ", "), s.WorkerMaxSlots)
	}
	if s.OperationRetentionDays < 0 {
		return cfgErr("%s must be >= 0, got %d", envOperationRetentionDays, s.OperationRetentionDays)
	}
	if s.OperationCleanupBatchSize < 1 {
		return cfgErr("%s must be >= 1, got %d", envOperationCleanupBatchSize, s.OperationCleanupBatchSize)
	}
	return nil
}

func (c *Config) decisionSetting(op, name string) *string {
	s := &c.Static
	table := map[string]map[string]*string{
		"recall":        {"provider": s.RecallDecisionModelProvider, "api_key": s.RecallDecisionModelAPIKey, "model": s.RecallDecisionModelModel, "base_url": s.RecallDecisionModelBaseURL},
		"reflect":       {"provider": s.ReflectDecisionModelProvider, "api_key": s.ReflectDecisionModelAPIKey, "model": s.ReflectDecisionModelModel, "base_url": s.ReflectDecisionModelBaseURL},
		"consolidation": {"provider": s.ConsolidationDecisionModelProvider, "api_key": s.ConsolidationDecisionModelAPIKey, "model": s.ConsolidationDecisionModelModel, "base_url": s.ConsolidationDecisionModelBaseURL},
		"":              {"provider": &s.DecisionModelProvider, "api_key": s.DecisionModelAPIKey, "model": s.DecisionModelModel, "base_url": s.DecisionModelBaseURL},
	}
	return table[op][name]
}

// checkDecisionModel keeps the startup errors of a misconfigured decision model; the port never
// calls one (DV-19).
func (c *Config) checkDecisionModel(op string) error {
	s := &c.Static
	own := c.decisionSetting(op, "provider")
	provider := pyLower(orStr(own, orStr(&s.DecisionModelProvider, pyDefaultDecisionModelProvider)))
	if !slices.Contains(pyDecisionModelProviders, provider) {
		return cfgErr("Unknown decision model provider for %s: %s. Supported: %s", op, pyRepr(provider), strings.Join(pyDecisionModelProviders, ", "))
	}
	if provider == "none" || (provider == "hindsight" && op == "recall" && own == nil) {
		return nil
	}
	defaults := pyDecisionModelProviderDefaults[provider]
	inherits := provider == pyLower(s.DecisionModelProvider)
	setting := func(name string) *string {
		v := c.decisionSetting(op, name)
		if v != nil || !inherits {
			return v
		}
		return c.decisionSetting("", name)
	}
	baseURL := orOptStr(setting("base_url"), defaults.BaseURL)
	var maxReq *int
	switch {
	case s.DecisionModelMaxRequestTokens != nil && *s.DecisionModelMaxRequestTokens != 0:
		maxReq = s.DecisionModelMaxRequestTokens
	case defaults.DefaultURLFitsRequests && defaults.BaseURL != nil && strings.TrimRight(orStr(baseURL, ""), "/") == *defaults.BaseURL:
	default:
		if defaults.MaxRequestTokens != nil && *defaults.MaxRequestTokens != 0 {
			maxReq = defaults.MaxRequestTokens
		} else {
			maxReq = ptr(int(pyDefaultDecisionModelMaxRequestTokens))
		}
	}
	if s.DecisionModelTimeout <= 0 {
		return cfgErr("%s must be positive, not %s", envDecisionModelTimeout, pyFloatStr(s.DecisionModelTimeout))
	}
	if s.DecisionModelMaxConcurrent < 1 {
		return cfgErr("%s must be at least 1, not %d", envDecisionModelMaxConcurrent, s.DecisionModelMaxConcurrent)
	}
	if maxReq != nil && *maxReq < pyMinDecisionModelMaxRequestTokens {
		return cfgErr("%s must be at least %d, not %d", envDecisionModelMaxRequestTokens, pyMinDecisionModelMaxRequestTokens, *maxReq)
	}
	opEnv := func(setting string) string {
		return "HINDSIGHT_API_" + strings.ToUpper(op) + "_DECISION_MODEL_" + setting
	}
	if k := setting("api_key"); k == nil || *k == "" {
		if provider == "hindsight" {
			return cfgErr("The hindsight decision model needs a key: run `hindsight-admin cloud login`, or set HINDSIGHT_API_DECISION_MODEL_API_KEY (or %s)", opEnv("API_KEY"))
		}
		return cfgErr("HINDSIGHT_API_DECISION_MODEL_API_KEY (or %s) is required when the %s decision model provider is %s", opEnv("API_KEY"), op, pyRepr(provider))
	}
	if baseURL == nil || *baseURL == "" {
		return cfgErr("HINDSIGHT_API_DECISION_MODEL_BASE_URL (or %s) is required when the %s decision model provider is %s", opEnv("BASE_URL"), op, pyRepr(provider))
	}
	return nil
}

type decisionProviderDefaults struct {
	Model                  string
	BaseURL                *string
	Tokenizer              *string
	MaxRequestTokens       *int
	DefaultURLFitsRequests bool
}

var (
	pgSearchSimpleTokenizers = []string{"unicode_words", "simple", "whitespace", "literal", "literal_normalized", "chinese_compatible", "icu", "jieba", "source_code"}
	pgSearchTokenizerAliases = map[string]string{
		"chinese_lindera": "lindera(chinese)", "japanese_lindera": "lindera(japanese)", "korean_lindera": "lindera(korean)",
		"lindera_chinese": "lindera(chinese)", "lindera_japanese": "lindera(japanese)", "lindera_korean": "lindera(korean)",
	}
	linderaRe = regexp.MustCompile(`^lindera\((chinese|japanese|korean)\)$`)
	ngramRe   = regexp.MustCompile(`^(ngram|edge_ngram)\(([0-9]{1,3}),\s*([0-9]{1,3})\)$`)
)

const pgSearchTokenizerEnv = "HINDSIGHT_API_TEXT_SEARCH_EXTENSION_PG_SEARCH_TOKENIZER"

func normalizePgSearchTokenizer(value string) (string, error) {
	tok := pyLower(pyStrip(value))
	if tok == "" {
		return "", nil
	}
	if a, ok := pgSearchTokenizerAliases[tok]; ok {
		return a, nil
	}
	if slices.Contains(pgSearchSimpleTokenizers, tok) || linderaRe.MatchString(tok) {
		return tok, nil
	}
	if m := ngramRe.FindStringSubmatch(tok); m != nil {
		lo, _ := strconv.Atoi(m[2])
		hi, _ := strconv.Atoi(m[3])
		if lo <= 0 || lo > hi {
			return "", cfgErr("Invalid %s: %s. ngram and edge_ngram require positive min/max gram sizes with min <= max.", pgSearchTokenizerEnv, pyRepr(value))
		}
		return fmt.Sprintf("%s(%d,%d)", m[1], lo, hi), nil
	}
	return "", cfgErr("Invalid %s: %s. Supported values are: unicode_words, simple, whitespace, literal, literal_normalized, chinese_compatible, icu, jieba, source_code, chinese_lindera, japanese_lindera, korean_lindera, or lindera(chinese|japanese|korean), ngram(min,max), or edge_ngram(min,max).", pgSearchTokenizerEnv, pyRepr(value))
}

const (
	apiKeyTenantExtension  = "hindsight_api.extensions.builtin.tenant:ApiKeyTenantExtension"
	defaultTenantExtension = "hindsight_api.extensions.builtin.tenant:DefaultTenantExtension"
	vectorIndexLazyCeiling = 1_000_000_000
)

// builtInExtensions are the extensions of Hindsight that this server has itself, by the variable that names them.
var builtInExtensions = map[string][]string{
	"HINDSIGHT_API_TENANT_EXTENSION": {apiKeyTenantExtension, defaultTenantExtension,
		"hindsight_ext_supabase_tenant:SupabaseTenantExtension", "hindsight_ext_supabase_tenant.extension:SupabaseTenantExtension", "hindsight_go_port:KeyRights"},
	"HINDSIGHT_API_MEMORY_DEFENSE_EXTENSION": {"hindsight_api.extensions.builtin.memory_defense_regex:MemoryDefenseRegexExtension"},
	envLLMRequestExtension:                   bankLLMRouting,
}

// inertExtensions are *_EXTENSION variables that are config fields or are checked on their own.
var inertExtensions = []string{"HINDSIGHT_API_VECTOR_EXTENSION", "HINDSIGHT_API_TEXT_SEARCH_EXTENSION", "HINDSIGHT_API_FILE_STORAGE_EXTENSION", "HINDSIGHT_API_KB_STORE_EXTENSION"}

// checkSupported refuses settings that have no "off" equivalent the port can honour (DV-09, DV-19, DV-54, DV-55,
// P5-DV-22).
func checkSupported(c *Config, environ []string) error {
	s := &c.Static
	if s.VectorExtension != "pgvector" {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_VECTOR_EXTENSION=%s (only pgvector)", s.VectorExtension)}
	}
	if s.TextSearchExtension != "native" {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_TEXT_SEARCH_EXTENSION=%s (only native)", s.TextSearchExtension)}
	}
	if n := s.VectorIndexMinRows; n > 0 && n < vectorIndexLazyCeiling {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_VECTOR_INDEX_MIN_ROWS=%d (only 0 or >= %d)", n, vectorIndexLazyCeiling)}
	}
	if s.DatabaseBackend != "postgresql" {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_DATABASE_BACKEND=%s (only postgresql)", s.DatabaseBackend)}
	}
	if s.RetainEntityLookup != "trigram" {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_RETAIN_ENTITY_LOOKUP=%s (only trigram)", s.RetainEntityLookup)}
	}
	if n := s.RetainMaxConcurrent; n < 1 {
		return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_RETAIN_MAX_CONCURRENT=%d (no retain could write; at least 1)", n)}
	}
	p := newParser(environ)
	if s.EnableKB {
		if s.KBStoreExtension != nil {
			return &UnsupportedError{Msg: fmt.Sprintf("HINDSIGHT_API_KB_STORE_EXTENSION=%s (a Python class; knowledge banks are stored in Postgres only)", *s.KBStoreExtension)}
		}
		if raw := pyStrip(p.envOr(envKBIngestStrategies, "")); raw != "" && raw != "{}" {
			return &UnsupportedError{Msg: "HINDSIGHT_API_KB_INGEST_STRATEGIES (ingestion strategies are Python classes)"}
		}
	}
	if s.LLMProvider == "anthropic" && (s.LLMAPIKey == nil || *s.LLMAPIKey == "") && p.vars["ANTHROPIC_FEDERATION_RULE_ID"] != "" {
		return &UnsupportedError{Msg: "ANTHROPIC_FEDERATION_RULE_ID (Workload Identity Federation; set HINDSIGHT_API_LLM_API_KEY)"}
	}
	names := make([]string, 0, len(p.vars))
	for k := range p.vars {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		v := p.vars[k]
		if !strings.HasPrefix(k, "HINDSIGHT_API_") || !strings.HasSuffix(k, "_EXTENSION") || v == "" || slices.Contains(inertExtensions, k) {
			continue
		}
		slot := strings.TrimSuffix(strings.TrimPrefix(k, "HINDSIGHT_API_"), "_EXTENSION")
		if slices.Contains(builtInExtensions[k], v) || pluginreg.Get(slot, v) != nil {
			continue
		}
		known := append(slices.Clone(builtInExtensions[k]), pluginreg.Names(slot)...)
		if len(known) == 0 {
			return &UnsupportedError{Msg: fmt.Sprintf("%s=%s (no plugin of that name is compiled in; a Python class does not run here)", k, v)}
		}
		return &UnsupportedError{Msg: fmt.Sprintf("%s=%s (only %s)", k, v, strings.Join(known, ", "))}
	}
	if raw := pyStrip(p.envOr("HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES", "")); raw != "" && len(splitStrip(raw, ",")) > 0 {
		return &UnsupportedError{Msg: "HINDSIGHT_API_EXTERNALLY_OWNED_ROUTINES=" + raw}
	}
	return nil
}

// pluginSelected is whether environ names a compiled-in plugin for the slot.
func pluginSelected(environ []string, slot string) bool {
	name, _ := pluginreg.Settings(environ, slot)
	return pluginreg.Get(slot, name) != nil
}
