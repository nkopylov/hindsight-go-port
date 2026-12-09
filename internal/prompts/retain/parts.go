package retain

// DefaultLanguageRule is the keep-the-source-language rule of the system prompt.
func DefaultLanguageRule() string { return defaultLanguageRule }

// CausalSection is the system-prompt section retain_extract_causal_links appends.
func CausalSection() string { return causalSection }

// OptionalDimensionsSection is the system-prompt section retain_optional_fact_dimensions appends.
func OptionalDimensionsSection() string { return optionalDimensionsSection }

// LabelsSection is the system-prompt section the entity labels add, "" without labels.
func LabelsSection(cfg *EntityLabels, freeForm bool) string { return labelsSection(cfg, freeForm) }
