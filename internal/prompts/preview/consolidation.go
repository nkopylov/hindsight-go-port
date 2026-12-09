package preview

import (
	"context"

	"github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
)

const (
	placeholderConsolidationFacts        = "«the batch of new facts being consolidated»"
	placeholderConsolidationObservations = "«the observations this bank already holds»"
)

func init() {
	Register("consolidation", func(_ context.Context, req Request) (*Preview, error) {
		return renderConsolidation(req.Config.Static.LLMOutputLanguage, optString(req.Config.Get("observations_mission")),
			optString(req.Config.Get("default_timezone")))
	})
}

func optString(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// renderConsolidation is the system prompt and the user message of a batch with placeholder
// facts and observations, the language, mission and timezone blocks named after their settings.
func renderConsolidation(language, mission, timezone *string) (*Preview, error) {
	lang := deref(language)
	system, err := consolidation.SystemPrompt(lang)
	if err != nil {
		return nil, err
	}
	user, err := consolidation.Input(placeholderConsolidationFacts, placeholderConsolidationObservations, deref(mission), "",
		deref(timezone))
	if err != nil {
		return nil, err
	}
	langBlock := Setting("llm_output_language", consolidation.DefaultLanguageRule(), nil, "text", nil)
	if lang != "" {
		langBlock = Setting("llm_output_language", pyfmt.Strip(retain.OutputLanguageDirective(lang)), language, "text", nil)
	}
	userPieces := []Block{
		Setting("observations_mission", consolidation.MissionSection(deref(mission)), mission, "text", nil),
		Setting("default_timezone", consolidation.TimezoneSection(deref(timezone)), timezone, "text", nil),
	}
	return &Preview{Messages: []Message{
		{Role: "system", Blocks: Partition(system, []Block{langBlock})},
		{Role: "user", Blocks: Partition(user, userPieces)},
	}}, nil
}
