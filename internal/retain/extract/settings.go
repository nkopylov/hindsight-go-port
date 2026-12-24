package extract

import (
	"fmt"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	prompts "github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

func resolvedInt(get func(string) any, name string) (*int, error) {
	switch v := get(name).(type) {
	case nil:
		return nil, nil
	case int64:
		n := int(v)
		return &n, nil
	default:
		return nil, fmt.Errorf("config %s: want an int, got %T", name, v)
	}
}

func resolvedStr(get func(string) any, name string) string {
	s, _ := get(name).(string)
	return s
}

func orFloat(v *float64, def float64) float64 {
	if v != nil {
		return *v
	}
	return def
}

// SettingsFrom reads the extraction settings of a resolved bank configuration: the static
// settings and get, the JSON-decoded value of a bank-configurable field.
func SettingsFrom(s *config.StaticConfig, get func(name string) any) (Settings, error) {
	chunkSize, err := resolvedInt(get, "retain_chunk_size")
	if err != nil {
		return Settings{}, err
	}
	structured, err := resolvedInt(get, "retain_structured_chunk_size")
	if err != nil {
		return Settings{}, err
	}
	maxAttachments, err := resolvedInt(get, "retain_max_attachments_per_chunk")
	if err != nil {
		return Settings{}, err
	}
	if chunkSize == nil || maxAttachments == nil {
		return Settings{}, fmt.Errorf("config: retain_chunk_size and retain_max_attachments_per_chunk must be set")
	}
	freeForm, _ := get("entities_allow_free_form").(bool)
	mode := resolvedStr(get, "retain_extraction_mode")
	labels := get("entity_labels")
	outputLanguage := ""
	if s.LLMOutputLanguage != nil {
		outputLanguage = *s.LLMOutputLanguage
	}
	chunkingMode := resolvedStr(get, "retain_chunking")
	var enc *tokenizer.Encoding
	if s.RetainChunkContextTokens > 0 || chunkingMode == "scan" {
		if enc, err = tokenizer.Get(s.TokenizerEncoding); err != nil {
			return Settings{}, err
		}
	}
	retries := s.LLMMaxRetries
	if s.RetainLLMMaxRetries != nil {
		retries = *s.RetainLLMMaxRetries
	}
	return Settings{
		Config: Config{
			Mode:                     mode,
			CausalLinks:              s.RetainExtractCausalLinks,
			EntityLabels:             labels,
			EntitiesAllowFreeForm:    freeForm,
			DefaultObservationScopes: get("default_observation_scopes"),
			DefaultTimezone:          resolvedStr(get, "default_timezone"),
		},
		Prompt: prompts.Config{
			ExtractionMode:         mode,
			ExtractCausalLinks:     s.RetainExtractCausalLinks,
			SupportsStringPattern:  s.LLMSupportsStringPattern,
			OptionalFactDimensions: s.RetainOptionalFactDimensions,
			EntityLabels:           labels,
			EntitiesAllowFreeForm:  freeForm,
			OutputLanguage:         outputLanguage,
			CustomInstructions:     resolvedStr(get, "retain_custom_instructions"),
			Mission:                resolvedStr(get, "retain_mission"),
		},
		ChunkSize:              *chunkSize,
		StructuredChunkSize:    structured,
		MaxAttachmentsPerChunk: *maxAttachments,
		MaxRetries:             retries,
		InitialBackoff:         orFloat(s.RetainLLMInitialBackoff, s.LLMInitialBackoff),
		MaxBackoff:             orFloat(s.RetainLLMMaxBackoff, s.LLMMaxBackoff),
		Temperature:            s.LLMTemperatureRetain,
		StrictSchema:           s.LLMStrictSchemaRetain,
		MaxCompletionTokens:    s.RetainMaxCompletionTokens,
		BatchEnabled:           s.RetainBatchEnabled,
		BatchPollInterval:      time.Duration(s.RetainBatchPollIntervalSeconds) * time.Second,
		Chunking:               chunkingMode,
		ChunkContextTokens:     s.RetainChunkContextTokens,
		Tokens:                 enc,
	}, nil
}
