// Package retain builds the fact-extraction prompts: the system prompt and the response-schema
// variant it goes with, the per-chunk user message, and the two re-ask corrections.
package retain

import (
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

// Config is the bank-resolved configuration the extraction prompts read. Python's None and ""
// are the same here: every string field is only tested for truthiness.
type Config struct {
	ExtractionMode         string
	ExtractCausalLinks     bool
	SupportsStringPattern  bool
	OptionalFactDimensions bool
	EntityLabels           any // raw stored value: nil, []any or *pyjson.OrderedMap
	EntitiesAllowFreeForm  bool
	OutputLanguage         string
	CustomInstructions     string
	Mission                string
}

// FactClass is the response model one extracted fact is validated against.
type FactClass int

const (
	FactConcise FactClass = iota
	FactVerbose
	FactNoCausal
	FactVerbatim
)

var factKeys = map[FactClass][]string{
	FactConcise:  {"what", "when", "where", "who", "why", "fact_kind", "occurred_start", "occurred_end", "fact_type", "entities", "causal_relations", "from_attachments"},
	FactVerbose:  {"what", "when", "where", "who", "why", "fact_kind", "occurred_start", "occurred_end", "fact_type", "entities", "causal_relations", "from_attachments"},
	FactNoCausal: {"what", "when", "where", "who", "why", "fact_kind", "occurred_start", "occurred_end", "fact_type", "entities", "from_attachments"},
	FactVerbatim: {"when", "where", "who", "fact_kind", "occurred_start", "occurred_end", "fact_type", "entities"},
}

var responseNames = map[FactClass]string{
	FactConcise:  "FactExtractionResponse",
	FactVerbose:  "FactExtractionResponseVerbose",
	FactNoCausal: "FactExtractionResponseNoCausal",
	FactVerbatim: "VerbatimFactExtractionResponse",
}

// Schema identifies the response-schema variant of an extraction call.
type Schema struct {
	Fact               FactClass
	IsoTimestamps      bool
	OptionalDimensions bool
	// Labels is the parsed labels config; LabelsModel reports whether it adds a "labels" field
	// (and, with FreeFormEntities false, the labels-only "entities" override).
	Labels           *EntityLabels
	LabelsModel      bool
	FreeFormEntities bool
}

// Name is the response model's class name.
func (s Schema) Name() string {
	if s.LabelsModel {
		return "LabelsResponse"
	}
	n := responseNames[s.Fact]
	if s.IsoTimestamps {
		n += "IsoTimestamps"
	}
	if s.OptionalDimensions {
		n += "OptionalDimensions"
	}
	return n
}

// FactKeys are the per-fact field names in schema order.
func (s Schema) FactKeys() []string {
	keys := append([]string(nil), factKeys[s.Fact]...)
	if s.LabelsModel {
		keys = append(keys, "labels")
	}
	return keys
}

// ExtractionPrompt is the system prompt and the schema variant of a config.
type ExtractionPrompt struct {
	SystemPrompt string
	Schema       Schema
}

var (
	defaultLanguageRule        = prompts.Text("retain/default_language_rule")
	languageReminder           = prompts.Text("retain/language_reminder")
	customInstructionsReminder = prompts.Text("retain/custom_instructions_reminder")
	conciseTemplate            = prompts.Text("retain/concise")
	customTemplate             = prompts.Text("retain/custom")
	verbatimTemplate           = prompts.Text("retain/verbatim")
	verboseTemplate            = prompts.Text("retain/verbose")
	causalSection              = prompts.Text("retain/causal_relationships_section")
	entitiesSection            = prompts.Text("retain/entities_section")
	verboseEntitiesSection     = prompts.Text("retain/verbose_entities_section")
	verbatimEntitiesRule       = prompts.Text("retain/verbatim_entities_rule")
	examplesEntitiesRE         = regexp.MustCompile(`, entities=\[[^\]]*\]`)
	optionalDimensionsSection  = prompts.Text("retain/optional_dimensions_section")
	// EnvelopeCorrection is the re-ask turn for a reply without a top-level "facts" list.
	EnvelopeCorrection = prompts.Text("retain/envelope_correction")
)

// DefaultLanguageSection is the source-language rule plus a blank line, or "" when an output
// language is configured.
func DefaultLanguageSection(rule, language string) string {
	if language != "" {
		return ""
	}
	return rule + "\n\n"
}

// OutputLanguageDirective forces all output into language; "" when unset.
func OutputLanguageDirective(language string) string {
	if language == "" {
		return ""
	}
	return "\n\nIMPORTANT: Respond exclusively in " + language + ". " +
		"Translate any source content into " + language + ". " +
		"All output text — including fact text, observations, entity names, " +
		"and the final response — must be in " + language + "."
}

func usesCustomInstructions(c Config) bool {
	return c.ExtractionMode == "custom" && c.CustomInstructions != ""
}

func nullInsteadOfNA(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "'N/A'", "null"), `"N/A"`, "null")
}

// BuildExtractionPrompt builds the bank-agnostic system prompt and picks the schema variant. The
// retain mission is not part of it (it rides in the user message).
func BuildExtractionPrompt(c Config) (ExtractionPrompt, error) {
	custom := ""
	tmpl := conciseTemplate
	switch {
	case usesCustomInstructions(c):
		tmpl = customTemplate
		custom = c.CustomInstructions
	case c.ExtractionMode == "verbose":
		tmpl = verboseTemplate
	case c.ExtractionMode == "verbatim":
		tmpl = verbatimTemplate
	}
	prompt, err := pyfmt.Format(tmpl, nil, map[string]any{
		"language_section":       DefaultLanguageSection(defaultLanguageRule, c.OutputLanguage),
		"retain_mission_section": "",
		"custom_instructions":    custom,
	})
	if err != nil {
		return ExtractionPrompt{}, err
	}
	var s Schema
	switch {
	case c.ExtractionMode == "verbatim":
		s.Fact = FactVerbatim
	case c.ExtractCausalLinks:
		prompt += causalSection
		s.Fact = FactConcise
		if c.ExtractionMode == "verbose" {
			s.Fact = FactVerbose
		}
	default:
		s.Fact = FactNoCausal
	}
	s.IsoTimestamps = c.SupportsStringPattern
	if c.OptionalFactDimensions {
		s.OptionalDimensions = true
		prompt = nullInsteadOfNA(prompt) + optionalDimensionsSection
	}
	labels, err := ParseEntityLabels(c.EntityLabels)
	if err != nil {
		return ExtractionPrompt{}, err
	}
	if section := labelsSection(labels, c.EntitiesAllowFreeForm); section != "" {
		if !c.EntitiesAllowFreeForm {
			prompt = withoutFreeFormEntityRules(prompt)
		}
		prompt += section
	}
	prompt += OutputLanguageDirective(c.OutputLanguage)
	s.Labels = labels
	s.FreeFormEntities = c.EntitiesAllowFreeForm
	if labels != nil && len(labels.Attributes) > 0 {
		if s.LabelsModel, err = labelsModel(labels); err != nil {
			return ExtractionPrompt{}, err
		}
	}
	return ExtractionPrompt{SystemPrompt: prompt, Schema: s}, nil
}

// withoutFreeFormEntityRules drops the free-form entity rules and the examples' entities for a
// labels-only bank.
func withoutFreeFormEntityRules(prompt string) string {
	for _, block := range []string{entitiesSection, verboseEntitiesSection, verbatimEntitiesRule} {
		prompt = strings.ReplaceAll(prompt, block, "")
	}
	return examplesEntitiesRE.ReplaceAllString(prompt, "")
}
