package preview

import (
	"context"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/directives"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/consolidation"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

const placeholderReflectQuery = "«the question being asked»"

const reflectDirectivesLimit int64 = 100

// reflectInput is everything the reflect preview depends on: the bank profile (reflect_mission
// already applied to its mission), the active untagged directives in list order and the
// settings that shape the prompt.
type reflectInput struct {
	Profile              reflectp.BankProfile
	Directives           []reflectp.Directive
	ReflectMission       *string
	Language             *string
	DecisionOrchestrated bool
	TZ                   *time.Location
	StoreDocumentText    bool
}

// Reflect renders the reflect agent's opening request for the bank: its profile and the active
// directives an untagged reflect loads, every tool offered.
func Reflect(clk clock.Clock, b *banks.Service, d *directives.Service) Renderer {
	return func(ctx context.Context, req Request) (*Preview, error) {
		in, err := loadReflectInput(ctx, req, b, d)
		if err != nil {
			return nil, err
		}
		return renderReflect(in, clk)
	}
}

func loadReflectInput(ctx context.Context, req Request, b *banks.Service, d *directives.Service) (reflectInput, error) {
	cfg := req.Config
	in := reflectInput{
		ReflectMission:       optString(cfg.Get("reflect_mission")),
		Language:             cfg.Static.LLMOutputLanguage,
		DecisionOrchestrated: decisionOrchestrated(cfg.Get("reflect_use_decision_model"), cfg.Static),
		StoreDocumentText:    pyval.Truthy(cfg.Get("store_document_text")),
	}
	tzName, _ := cfg.Get("default_timezone").(string)
	tz, err := consolidation.BankTimezone(tzName)
	if err != nil {
		return in, err
	}
	in.TZ = tz
	p, err := b.GetProfile(ctx, req.RC, req.BankID)
	if err != nil {
		return in, err
	}
	if p != nil {
		name := "None"
		if p.Name != nil {
			name = *p.Name
		}
		in.Profile = reflectp.BankProfile{Name: &name, Mission: p.Mission, Disposition: map[string]int{
			"skepticism": p.Disposition.Skepticism, "literalism": p.Disposition.Literalism, "empathy": p.Disposition.Empathy}}
	}
	if m := deref(in.ReflectMission); m != "" {
		in.Profile.Mission = m
	}
	limit := reflectDirectivesLimit
	page, err := d.List(ctx, req.RC, req.BankID, directives.ListOptions{ActiveOnly: true, Limit: &limit, IsolationMode: true})
	if err != nil {
		return in, err
	}
	for _, dir := range page.Items {
		in.Directives = append(in.Directives, reflectp.Directive{Name: dir.Name, Content: dir.Content})
	}
	return in, nil
}

// decisionOrchestrated is whether a decision model the bank keeps on, on a provider reflect runs on,
// would take the answer, so the prompt has no answer_ready step.
func decisionOrchestrated(useDecisionModel any, st *config.StaticConfig) bool {
	if !pyval.Truthy(useDecisionModel) {
		return false
	}
	provider := st.DecisionModelProvider
	if own := st.ReflectDecisionModelProvider; own != nil && *own != "" {
		provider = *own
	}
	switch pyfmt.Lower(provider) {
	case "hindsight", "typesafe", "cloudflare", "gemini", "openai":
		return true
	}
	return false
}

func languageBlocks(language *string, defaultRule string) []Block {
	if v := deref(language); v != "" {
		return []Block{Setting("llm_output_language", pyfmt.Strip(retain.OutputLanguageDirective(v)), language, "text", nil)}
	}
	if defaultRule == "" {
		return nil
	}
	return []Block{Setting("llm_output_language", defaultRule, nil, "text", nil)}
}

func named(section, text string, active bool) Block {
	return Block{Text: text, Source: "builtin", Section: section, Active: active, Kind: "text"}
}

func renderReflect(in reflectInput, clk clock.Clock) (*Preview, error) {
	lang := deref(in.Language)
	system, err := reflectp.SystemPromptForTools(reflectp.ToolsPrompt{
		Profile: in.Profile, Directives: in.Directives, HasMentalModels: true, IncludeObservations: true,
		OutputLanguage: lang, AnswerReady: !in.DecisionOrchestrated, IncludeRecall: true, IncludeExpand: in.StoreDocumentText,
	})
	if err != nil {
		return nil, err
	}
	mission := pyfmt.Strip(in.Profile.Mission)
	user := reflectp.AgentUserPrompt(placeholderReflectQuery, lang, mission, clk.Now(), in.TZ)
	disposition, err := reflectp.BankDispositionLine(in.Profile)
	if err != nil {
		return nil, err
	}
	directivesText := ""
	if len(in.Directives) > 0 {
		directivesText = pyfmt.Strip(reflectp.DirectivesSection(in.Directives))
	}
	systemPieces := append([]Block{
		named("bank_identity", reflectp.BankNameLine(in.Profile), true),
		named("disposition", disposition, disposition != ""),
		named("directives", directivesText, len(in.Directives) > 0),
		Setting("reflect_mission", mission, in.ReflectMission, "text", nil),
	}, languageBlocks(in.Language, reflectp.ToolsLanguageRule(len(in.Directives) > 0))...)
	userPieces := append([]Block{Setting("reflect_mission", mission, in.ReflectMission, "text", nil)},
		languageBlocks(in.Language, "")...)
	return &Preview{Messages: []Message{
		{Role: "system", Blocks: Partition(system, systemPieces)},
		{Role: "user", Blocks: Partition(user, userPieces)},
	}}, nil
}
