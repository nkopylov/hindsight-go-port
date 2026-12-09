// Package promptpreview renders the retain prompt preview: the extraction messages for a
// placeholder chunk, cut into blocks that each name the setting behind them.
package promptpreview

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/entitylabels"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/preview"
	prompts "github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/extract"
)

const (
	placeholderContent = "«the text being retained»"
	placeholderContext = "«context supplied with the document»"
	chunksExplanation  = "Chunks mode stores each chunk verbatim as its own memory and never calls an LLM, " +
		"so retain sends no prompt at all. Entity labels, the mission and the custom " +
		"instructions have no effect in this mode. Switch to concise, verbose, verbatim or " +
		"custom to see a prompt."
)

var extractionModes = []string{"concise", "verbose", "custom", "verbatim", "chunks"}

var (
	headingRE  = regexp.MustCompile(`(?m)^(?:═+[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]*\n([^\n═][^\n]*)\n═+[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]*|#{2,3} +([^\n]+))$`)
	headingCut = regexp.MustCompile(`[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}][-–(]`)
)

// Renderer is the retain renderer; clk dates the placeholder chunk.
func Renderer(clk clock.Clock) preview.Renderer {
	return func(_ context.Context, req preview.Request) (*preview.Preview, error) {
		return render(req, clk)
	}
}

func optStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func asText(v any) *string {
	var s string
	switch x := v.(type) {
	case nil:
		return nil
	case int64:
		s = strconv.FormatInt(x, 10)
	case string:
		s = x
	default:
		s = pyval.Repr(v)
	}
	return &s
}

func boolText(b bool) *string {
	s := strconv.FormatBool(b)
	return &s
}

func setting(field, text string, value *string, kind string, choices []string) preview.Block {
	return preview.Block{Text: text, Source: "config", Field: field, Active: text != "", Value: value, Kind: kind, Choices: choices}
}

func runSettings(get func(string) any) []preview.RunSetting {
	return []preview.RunSetting{
		{Field: "retain_chunk_size", Value: asText(get("retain_chunk_size")), Kind: "text"},
		{Field: "retain_structured_chunk_size", Value: asText(get("retain_structured_chunk_size")), Kind: "text"},
	}
}

func render(req preview.Request, clk clock.Clock) (*preview.Preview, error) {
	get := req.Config.Get
	mode, _ := get("retain_extraction_mode").(string)
	if mode == "" {
		mode = "concise"
	}
	modeBlock := setting("retain_extraction_mode", "", &mode, "choice", extractionModes)
	if mode == "chunks" {
		reason := chunksExplanation
		return &preview.Preview{
			Messages:      []preview.Message{{Role: "system", Blocks: []preview.Block{modeBlock}}},
			SkippedReason: &reason,
			RunSettings:   runSettings(get),
		}, nil
	}
	xs, err := extract.SettingsFrom(req.Config.Static, get)
	if err != nil {
		return nil, err
	}
	pc := xs.Prompt
	now := clk.Now().UTC()
	eventDate := pyiso.DateTime{Year: now.Year(), Month: int(now.Month()), Day: now.Day(), Hour: now.Hour(),
		Minute: now.Minute(), Second: now.Second(), Microsecond: now.Nanosecond() / 1000, Aware: true}
	parts, err := prompts.BuildChunkPromptParts(pc, prompts.Chunk{Text: placeholderContent, Index: 0, Total: 1,
		EventDate: &eventDate, Context: placeholderContext}, nil)
	if err != nil {
		return nil, err
	}
	labels, err := prompts.ParseEntityLabels(pc.EntityLabels)
	if err != nil {
		return nil, err
	}
	labelsSection := prompts.LabelsSection(labels, pc.EntitiesAllowFreeForm)

	var system []preview.Block
	if lang := pc.OutputLanguage; lang != "" {
		system = append(system, setting("llm_output_language", pyfmt.Strip(prompts.OutputLanguageDirective(lang)), &lang, "text", nil))
	} else {
		system = append(system, setting("llm_output_language", prompts.DefaultLanguageRule(), nil, "text", nil))
	}
	if mode == "custom" {
		ci := optStr(get("retain_custom_instructions"))
		text := ""
		if ci != nil {
			text = *ci
		}
		system = append(system, setting("retain_custom_instructions", text, ci, "text", nil))
	}
	causal := ""
	if pc.ExtractCausalLinks {
		causal = pyfmt.Strip(prompts.CausalSection())
	}
	system = append(system, setting("retain_extract_causal_links", causal, boolText(pc.ExtractCausalLinks), "boolean", nil))
	dims := ""
	if pc.OptionalFactDimensions {
		dims = pyfmt.Strip(prompts.OptionalDimensionsSection())
	}
	system = append(system, setting("retain_optional_fact_dimensions", dims, boolText(pc.OptionalFactDimensions), "boolean", nil))
	var labelsValue *string
	if raw := get("entity_labels"); pyval.Truthy(raw) {
		s, err := pyjson.Dumps(raw, pyjson.Options{EnsureASCII: true})
		if err != nil {
			return nil, err
		}
		labelsValue = &s
	}
	system = append(system, labelsPieces(pyfmt.Strip(labelsSection), labelsValue, pc.EntitiesAllowFreeForm,
		prompts.FreeFormEntitiesInstruction(pc.EntitiesAllowFreeForm))...)

	mission := optStr(get("retain_mission"))
	missionText := ""
	if mission != nil && pyfmt.Strip(*mission) != "" {
		missionText = pyfmt.Strip(prompts.MissionPreamble(*mission))
	}
	user := []preview.Block{setting("retain_mission", missionText, mission, "text", nil)}

	systemBlocks := partition(parts.SystemPrompt, system)
	for i := range systemBlocks {
		if b := &systemBlocks[i]; b.Source == "builtin" {
			b.Field, b.Value, b.Kind, b.Choices = modeBlock.Field, modeBlock.Value, modeBlock.Kind, modeBlock.Choices
		}
	}
	parsedLabels, err := entitylabels.Parse(pc.EntityLabels)
	if err != nil {
		return nil, err
	}
	schema, err := jsonschema.RetainModelSchema(jsonschema.RetainConfig{Mode: pc.ExtractionMode, CausalLinks: pc.ExtractCausalLinks,
		StringPattern: pc.SupportsStringPattern, OptionalDimensions: pc.OptionalFactDimensions, EntityLabels: parsedLabels,
		EntitiesAllowFreeForm: pc.EntitiesAllowFreeForm})
	if err != nil {
		return nil, err
	}
	return &preview.Preview{
		Messages: []preview.Message{
			{Role: "system", Blocks: systemBlocks},
			{Role: "user", Blocks: partition(parts.UserMessage, user)},
		},
		ResponseSchema: schema,
		RunSettings:    runSettings(get),
	}, nil
}

// labelsPieces splits the labels section around the line the free-form flag decides.
func labelsPieces(section string, value *string, freeForm bool, line string) []preview.Block {
	labels := setting("entity_labels", "", value, "complex", nil)
	if section == "" {
		return []preview.Block{labels}
	}
	head, tail, found := strings.Cut(section, line)
	if !found {
		labels.Text, labels.Active = section, true
		return []preview.Block{labels}
	}
	h, t := labels, labels
	h.Text, h.Active = head, head != ""
	t.Text, t.Active = tail, tail != ""
	return []preview.Block{h, setting("entities_allow_free_form", line, boolText(freeForm), "boolean", nil), t}
}

type match struct {
	start, end int
	piece      preview.Block
}

type anchored struct {
	anchor int
	piece  preview.Block
}

// partition cuts text into one block per piece found in it, the gaps kept as built-in blocks;
// a piece without text that names a setting is listed, inactive, after the last piece found
// before it.
func partition(text string, pieces []preview.Block) []preview.Block {
	var matches []match
	var pending []anchored
	cursor := 0
	for _, p := range pieces {
		if p.Text == "" {
			if p.Field != "" || p.Section != "" {
				pending = append(pending, anchored{len(matches), p})
			}
			continue
		}
		idx := strings.Index(text[cursor:], p.Text)
		if idx >= 0 {
			idx += cursor
		} else {
			idx = strings.Index(text, p.Text)
			if idx == -1 || slices.ContainsFunc(matches, func(m match) bool { return idx < m.end && m.start < idx+len(p.Text) }) {
				continue
			}
		}
		matches = append(matches, match{idx, idx + len(p.Text), p})
		cursor = idx + len(p.Text)
	}
	var blocks []preview.Block
	addGap := func(gap string) {
		if gap == "" {
			return
		}
		if pyfmt.Strip(gap) == "" && len(blocks) > 0 {
			blocks[len(blocks)-1].Text += gap
			return
		}
		blocks = append(blocks, preview.Block{Text: gap, Source: "builtin", Heading: heading(gap), Active: true, Kind: "text"})
	}
	slices.SortStableFunc(matches, func(a, b match) int { return a.start - b.start })
	cursor = 0
	for i, m := range matches {
		addGap(text[cursor:m.start])
		blocks = append(blocks, m.piece)
		cursor = m.end
		for _, p := range pending {
			if p.anchor == i+1 {
				blocks = append(blocks, p.piece)
			}
		}
	}
	addGap(text[cursor:])
	var out []preview.Block
	for _, p := range pending {
		if p.anchor == 0 {
			out = append(out, p.piece)
		}
	}
	return append(out, blocks...)
}

// heading is the section heading a block of prompt text carries, cut at the first dash or
// bracket and capitalized, or "".
func heading(text string) string {
	sm := headingRE.FindStringSubmatch(text)
	if sm == nil {
		return ""
	}
	raw := sm[1]
	if raw == "" {
		raw = sm[2]
	}
	h := pyfmt.Strip(raw)
	if loc := headingCut.FindStringIndex(h); loc != nil {
		h = h[:loc[0]]
	}
	h = pyfmt.Strip(h)
	if h == "" {
		return ""
	}
	_, n := utf8.DecodeRuneInString(h)
	return pyfmt.Upper(h[:n]) + pyfmt.Lower(h[n:])
}
