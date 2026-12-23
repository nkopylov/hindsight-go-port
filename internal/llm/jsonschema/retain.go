package jsonschema

import (
	"errors"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	moduleFacts  = "hindsight_api.engine.retain.fact_extraction"
	moduleLabels = "hindsight_api.engine.retain.entity_labels"
)

// ISOTimestampPattern constrains occurred_start/occurred_end when the backend accepts "pattern".
const ISOTimestampPattern = `^[0-9]{4}-[0-9]{2}-[0-9]{2}` +
	`([T ][0-9]{2}:[0-9]{2}(:[0-9]{2})?(\.[0-9]+)?(Z|[+-][0-9]{2}:?[0-9]{2})?)?$`

// RetainConfig is the bank configuration the extraction response model depends on.
type RetainConfig struct {
	// Mode is retain_extraction_mode; any value but "verbose" and "verbatim" selects the concise model.
	Mode                  string
	CausalLinks           bool
	StringPattern         bool
	OptionalDimensions    bool
	EntityLabels          *entitylabels.Config
	EntitiesAllowFreeForm bool
}

var factCausalRelation = &model{
	name:   "FactCausalRelation",
	module: moduleFacts,
	doc: "Causal relationship from this fact to a PREVIOUS fact (embedded in each fact).\n\n" +
		"Uses index-based references but ONLY allows referencing facts that appear\n" +
		"BEFORE this fact in the list. This prevents hallucination of invalid indices.",
	fields: []*field{
		{name: "target_index", typ: intType{}, description: str("Index of the PREVIOUS fact this relates to (0-based). " +
			"MUST be less than this fact's position in the list. " +
			"Example: if this is fact #5, target_index can only be 0, 1, 2, 3, or 4.")},
		{name: "relation_type", typ: literal([]string{"caused_by"}),
			description: str("How this fact relates to the target fact: 'caused_by' = this fact was caused by the target fact")},
	},
}

var (
	requiredFact     = []string{"what", "when", "where", "who", "why", "fact_type"}
	requiredVerbatim = []string{"when", "where", "who", "fact_type"}
	fromAttachments  = &field{name: "from_attachments", typ: optType{listType{intType{}}}, hasDefault: true,
		description: str("Numbers of the attachments this fact's information came from, as listed under " +
			"ATTACHMENTS. Leave empty for facts drawn from the surrounding text. Only list an " +
			"attachment when the fact could not be stated without looking at it.")}
	causalRelations = func(desc string) *field {
		return &field{name: "causal_relations", typ: optType{listType{refType{factCausalRelation}}}, hasDefault: true,
			description: str(desc)}
	}
)

func textField(name, desc string) *field {
	return &field{name: name, typ: strType{}, description: str(desc)}
}

func optStr(name, desc string) *field {
	return &field{name: name, typ: optType{strType{}}, hasDefault: true, description: str(desc)}
}

func factKind(desc string) *field {
	return &field{name: "fact_kind", typ: strType{}, hasDefault: true, defaultVal: "conversation", description: str(desc)}
}

func factType(desc string) *field {
	return &field{name: "fact_type", typ: literal([]string{"world", "assistant"}), description: str(desc)}
}

func entitiesField(desc string) *field {
	return &field{name: "entities", typ: listType{strType{}}, factory: true, description: str(desc)}
}

var extractedFact = &model{
	name: "ExtractedFact", module: moduleFacts, doc: "A single extracted fact.", required: requiredFact,
	fields: []*field{
		textField("what", "Core fact - concise but complete (1-2 sentences)"),
		textField("when", "When it happened. 'N/A' if unknown."),
		textField("where", "Location if relevant. 'N/A' if none."),
		textField("who", "People involved with relationships. 'N/A' if general."),
		textField("why", "Context/significance if important. 'N/A' if obvious."),
		factKind("'event' or 'conversation'"),
		optStr("occurred_start", "ISO timestamp for events"),
		optStr("occurred_end", "ISO timestamp for event end"),
		factType("'world' = objective/external facts, including user preferences, rules, corrections, and constraints even when stated during a conversation. 'assistant' = actions, experiences, or observations the assistant/agent actually performed."),
		entitiesField(`People, places, concepts - plain strings, e.g. ["Alice", "Kubernetes"]`),
		causalRelations("Links to previous facts (target_index < this fact's index)"),
		fromAttachments,
	},
}

var extractedFactVerbose = &model{
	name: "ExtractedFactVerbose", module: moduleFacts,
	doc: "A single extracted fact with verbose field descriptions for detailed extraction.", required: requiredFact,
	fields: []*field{
		textField("what", "WHAT happened - COMPLETE, DETAILED description with ALL specifics. "+
			"NEVER summarize or omit details. Include: exact actions, objects, quantities, specifics. "+
			"BE VERBOSE - capture every detail that was mentioned. "+
			"Example: 'Emily got married to Sarah at a rooftop garden ceremony with 50 guests attending and a live jazz band playing' "+
			"NOT: 'A wedding happened' or 'Emily got married'"),
		textField("when", "WHEN it happened - ALWAYS include temporal information if mentioned. "+
			"Include: specific dates, times, durations, relative time references. "+
			"Examples: 'on June 15th, 2024 at 3pm', 'last weekend', 'for the past 3 years', 'every morning at 6am'. "+
			"Write 'N/A' ONLY if absolutely no temporal context exists. Prefer converting to absolute dates when possible."),
		textField("where", "WHERE it happened or is about - SPECIFIC locations, places, areas, regions if applicable. "+
			"Include: cities, neighborhoods, venues, buildings, countries, specific addresses when mentioned. "+
			"Examples: 'downtown San Francisco at a rooftop garden venue', 'at the user's home in Brooklyn', 'online via Zoom', 'Paris, France'. "+
			"Write 'N/A' ONLY if absolutely no location context exists or if the fact is completely location-agnostic."),
		textField("who", "WHO is involved - ALL people/entities with FULL context and relationships. "+
			"Include: names, roles, relationships to user, background details. "+
			"Resolve coreferences (if 'my roommate' is later named 'Emily', write 'Emily, the user's college roommate'). "+
			"BE DETAILED about relationships and roles. "+
			"Example: 'Emily (user's college roommate from Stanford, now works at Google), Sarah (Emily's partner of 5 years, software engineer)' "+
			"NOT: 'my friend' or 'Emily and Sarah'"),
		textField("why", "WHY it matters - ALL emotional, contextual, and motivational details. "+
			"Include EVERYTHING: feelings, preferences, motivations, observations, context, background, significance. "+
			"BE VERBOSE - capture all the nuance and meaning. "+
			"FOR ASSISTANT FACTS: MUST include what the user asked/requested that led to this interaction! "+
			"Example (world): 'The user felt thrilled and inspired, has always dreamed of an outdoor ceremony, mentioned wanting a similar garden venue, was particularly moved by the intimate atmosphere and personal vows' "+
			"Example (assistant): 'User asked how to fix slow API performance with 1000+ concurrent users, expected 70-80% reduction in database load' "+
			"NOT: 'User liked it' or 'To help user'"),
		factKind("'event' = specific datable occurrence (set occurred dates), 'conversation' = general info (no occurred dates)"),
		optStr("occurred_start", "WHEN the event happened (ISO timestamp). Only for fact_kind='event'. Leave null for conversations."),
		optStr("occurred_end", "WHEN the event ended (ISO timestamp). Only for events with duration. Leave null for conversations."),
		factType("'world' = objective/external facts about the user, other people, events, general knowledge, preferences, rules, corrections, or constraints. 'assistant' = actions, experiences, or observations the assistant/agent actually performed (e.g., 'I changed X', 'I discovered Y')."),
		entitiesField(`Named entities, objects, AND abstract concepts from the fact, as plain strings (e.g. ["Alice", "friendship"]). Include: people names, organizations, places, significant objects (e.g., 'coffee maker', 'car'), AND abstract concepts/themes (e.g., 'friendship', 'career growth', 'loss', 'celebration'). Extract anything that could help link related facts together.`),
		causalRelations("Causal links to PREVIOUS facts only. target_index MUST be less than this fact's position. " +
			"Example: fact #3 can only reference facts 0, 1, or 2. Max 2 relations per fact."),
		fromAttachments,
	},
}

var extractedFactNoCausal = &model{
	name: "ExtractedFactNoCausal", module: moduleFacts,
	doc: "A single extracted fact WITHOUT causal relations (for when causal extraction is disabled).", required: requiredFact,
	fields: []*field{
		textField("what", "WHAT happened - COMPLETE, DETAILED description with ALL specifics."),
		textField("when", "WHEN it happened - include temporal information if mentioned."),
		textField("where", "WHERE it happened - SPECIFIC locations if applicable."),
		textField("who", "WHO is involved - ALL people/entities with relationships."),
		textField("why", "WHY it matters - emotional, contextual, and motivational details."),
		factKind("'event' = specific datable occurrence, 'conversation' = general info"),
		optStr("occurred_start", "WHEN the event happened (ISO timestamp)."),
		optStr("occurred_end", "WHEN the event ended (ISO timestamp)."),
		factType("'world' = about the user/others, including user preferences, rules, corrections, and constraints. 'assistant' = actions or experiences the assistant/agent actually performed."),
		entitiesField(`Named entities, objects, and concepts from the fact, as plain strings (e.g. ["Alice", "Kubernetes"]).`),
		fromAttachments,
	},
}

var verbatimExtractedFact = &model{
	name: "VerbatimExtractedFact", module: moduleFacts,
	doc: "Schema for verbatim extraction mode.\n\n" +
		"Omits 'what' entirely — the original chunk text is used as fact_text in code.\n" +
		"The LLM only extracts metadata: entities, temporal info, location, people.",
	required: requiredVerbatim,
	fields: []*field{
		textField("when", "When it happened. 'N/A' if unknown."),
		textField("where", "Location if relevant. 'N/A' if none."),
		textField("who", "People involved with relationships. 'N/A' if general."),
		factKind("'event' or 'conversation'"),
		optStr("occurred_start", "ISO timestamp for events"),
		optStr("occurred_end", "ISO timestamp for event end"),
		factType("'world' = objective/external facts. 'assistant' = first-person actions, experiences, or observations by the speaker."),
		entitiesField(`People, places, concepts - plain strings, e.g. ["Alice", "Kubernetes"]`),
	},
}

func response(name, doc string, fact *model, desc string) *model {
	return &model{name: name, module: moduleFacts, doc: doc,
		fields: []*field{{name: "facts", typ: listType{refType{fact}}, description: str(desc)}}}
}

const factsDesc = "List of extracted factual statements"

var (
	factExtractionResponse = response("FactExtractionResponse",
		"Response containing all extracted facts (causal relations are embedded in each fact).", extractedFact, factsDesc)
	factExtractionResponseVerbose = response("FactExtractionResponseVerbose",
		"Response for verbose fact extraction.", extractedFactVerbose, factsDesc)
	factExtractionResponseNoCausal = response("FactExtractionResponseNoCausal",
		"Response for fact extraction without causal relations.", extractedFactNoCausal, factsDesc)
	verbatimFactExtractionResponse = response("VerbatimFactExtractionResponse",
		"Response for verbatim extraction mode (one entry per chunk, no fact text).", verbatimExtractedFact,
		"List of metadata entries (one per chunk)")
)

func nullInsteadOfNA(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "'N/A'", "null"), `"N/A"`, "null")
}

// Retain is the fact extraction response model for a bank configuration.
func Retain(c RetainConfig) (*Schema, error) {
	m, err := retainModel(c)
	if err != nil {
		return nil, err
	}
	return fromModel(m), nil
}

func retainModel(c RetainConfig) (*model, error) {
	var fact, resp *model
	switch {
	case c.Mode == "verbatim":
		fact, resp = verbatimExtractedFact, verbatimFactExtractionResponse
	case c.CausalLinks && c.Mode == "verbose":
		fact, resp = extractedFactVerbose, factExtractionResponseVerbose
	case c.CausalLinks:
		fact, resp = extractedFact, factExtractionResponse
	default:
		fact, resp = extractedFactNoCausal, factExtractionResponseNoCausal
	}
	factsDescription := *resp.fields[0].description
	if c.StringPattern {
		fact = fact.clone(fact.name + "IsoTimestamps")
		for _, name := range []string{"occurred_start", "occurred_end"} {
			fact.set(&field{name: name, typ: optType{strType{pattern: ISOTimestampPattern}}, hasDefault: true,
				description: fact.lookup(name).description})
		}
		resp = response(resp.name+"IsoTimestamps", "", fact, factsDescription)
	}
	if c.OptionalDimensions {
		fact = fact.clone(fact.name + "OptionalDimensions")
		for _, name := range []string{"when", "where", "who", "why"} {
			old := fact.lookup(name)
			if old == nil {
				continue
			}
			desc := old.description
			if desc != nil && *desc != "" {
				desc = str(nullInsteadOfNA(*desc))
			}
			fact.set(&field{name: name, typ: optType{strType{}}, hasDefault: true, description: desc})
		}
		resp = response(resp.name+"OptionalDimensions", "", fact, factsDescription)
	}
	if c.EntityLabels == nil || len(c.EntityLabels.Attributes) == 0 {
		return resp, nil
	}
	labels, err := (&labelsBuilder{}).labels(c.EntityLabels)
	if err != nil || labels == nil {
		return resp, err
	}
	dyn := fact.clone("LabelsFact")
	dyn.required = append(append([]string{}, fact.required...), "labels")
	dyn.set(&field{name: "labels", typ: refType{labels},
		description: str("Classification labels for this fact. Fill each applicable field; leave others null/empty.")})
	if !c.EntitiesAllowFreeForm {
		dyn.set(entitiesField("Leave empty — labels-only mode"))
	}
	return &model{name: "LabelsResponse", module: moduleFacts,
		fields: []*field{{name: "facts", typ: listType{refType{dyn}}}}}, nil
}

// labelsBuilder builds the "labels" model of one bank configuration.
type labelsBuilder struct {
	// optional holds the first order each value set took as an optional literal: typing caches
	// Optional[Literal[...]] under the Literal, whose equality ignores order.
	optional map[string]literalType
}

func (b *labelsBuilder) optionalLiteral(values []string) optType {
	lit := literal(values)
	k := strings.Join(slices.Sorted(slices.Values(lit.values)), "\x00")
	if first, ok := b.optional[k]; ok {
		return optType{first}
	}
	if b.optional == nil {
		b.optional = map[string]literalType{}
	}
	b.optional[k] = lit
	return optType{lit}
}

// labels is the "labels" field's model: one field per label group, nil when no group yields one.
func (b *labelsBuilder) labels(cfg *entitylabels.Config) (*model, error) {
	m := &model{name: "Labels", module: moduleLabels}
	for _, g := range cfg.Attributes {
		if g.Key == "" {
			continue
		}
		desc := g.Description
		if desc == "" {
			desc = g.Key
		}
		var f *field
		switch g.Type {
		case "map":
			sub, err := b.mapModel(g.Fields, pyfmt.Capitalize(g.Key)+"Entity")
			if err != nil {
				return nil, err
			}
			if sub == nil {
				continue
			}
			f = &field{typ: listType{refType{sub}}, factory: true}
		case "text":
			f = &field{typ: optType{strType{}}, hasDefault: true}
		case "multi-text":
			f = &field{typ: listType{strType{}}, factory: true}
		default:
			values := nonEmpty(g.Values)
			if len(values) == 0 {
				continue
			}
			lit := literal(values)
			switch {
			case g.Type == "multi-values":
				f = &field{typ: listType{lit}, factory: true}
			case g.Optional:
				f = &field{typ: b.optionalLiteral(values), hasDefault: true}
			default:
				f = &field{typ: lit}
			}
		}
		f.name, f.description = g.Key, str(desc)
		m.set(f)
	}
	if len(m.fields) == 0 {
		return nil, nil
	}
	return m, nil
}

func (b *labelsBuilder) mapModel(fields []entitylabels.Field, name string) (*model, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	m := &model{name: name, module: moduleLabels}
	for _, mf := range fields {
		desc := mf.Description
		if desc == "" {
			desc = mf.Name
		}
		var f *field
		switch mf.Type {
		case "map":
			sub, err := b.mapModel(mf.Fields, name+pyfmt.Capitalize(mf.Name))
			if err != nil {
				return nil, err
			}
			if sub == nil {
				continue
			}
			f = &field{typ: listType{refType{sub}}, factory: true}
		case "text":
			f = &field{typ: optType{strType{}}, hasDefault: true}
		case "multi-text":
			f = &field{typ: listType{strType{}}, factory: true}
		default:
			values := nonEmpty(mf.Values)
			switch {
			case len(values) == 0:
				f = &field{typ: optType{strType{}}, hasDefault: true}
			case mf.Type == "multi-values":
				f = &field{typ: listType{literal(values)}, factory: true}
			default:
				f = &field{typ: b.optionalLiteral(values), hasDefault: true}
			}
		}
		f.name, f.description = mf.Name, str(desc)
		m.set(f)
	}
	if len(m.fields) == 0 {
		return nil, nil
	}
	if strings.Contains(name, "\x00") {
		return nil, errors.New("ValueError: type name must not contain null characters")
	}
	return m, nil
}

func nonEmpty(values []string) []string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}
