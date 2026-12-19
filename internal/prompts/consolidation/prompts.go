// Package consolidation builds the consolidation requests: the cacheable system prompt, the
// per-batch user message with its F/O aliases, the dedup prompt, and the schema re-ask with its
// pydantic-shaped error list.
package consolidation

import (
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/consolidation/core"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	defaultMission      = prompts.Text("consolidation/default_mission")
	defaultLanguageRule = prompts.Text("consolidation/default_language_rule")
	splitInputSection   = prompts.Text("consolidation/split_input_section")
	rules               = prompts.Text("consolidation/rules")
	timeRule            = prompts.Text("consolidation/time_rule")
	outputSection       = prompts.Text("consolidation/output_section")
	inputFormat         = prompts.Text("consolidation/input_format")
	dedupTemplate       = prompts.Text("consolidation/dedup")
	reaskTemplate       = prompts.Text("consolidation/reask")
	systemHead, _, _    = strings.Cut(prompts.Text("consolidation/system_head"), "{language_section}")
)

// DefaultLanguageRule is the keep-the-source-language section the system prompt carries when no
// output language is configured.
func DefaultLanguageRule() string { return defaultLanguageRule }

// SystemPrompt is the bank-agnostic system instruction; language "" means unset. A language
// that is not a valid format literal in the language section fails as str.format does
// (*pyfmt.Error); the output-language directive is joined on after formatting.
func SystemPrompt(language string) (string, error) {
	template := systemHead + retain.DefaultLanguageSection(defaultLanguageRule, language) + timeRule + "\n\n" +
		rules + "\n\n" + inputFormat + "\n\n" + outputSection
	s, err := pyfmt.Format(template, nil, nil)
	if err != nil {
		return "", err
	}
	return s + retain.OutputLanguageDirective(language), nil
}

// MissionSection is the MISSION section of the user message; mission "" means the default.
func MissionSection(mission string) string {
	if mission == "" {
		mission = defaultMission
	}
	return "## MISSION\n\n" + mission
}

// TimezoneSection names the zone the input's times are shown in; "" reads as UTC.
func TimezoneSection(timezone string) string {
	if timezone == "" {
		timezone = "UTC"
	}
	return "## TIMEZONE\n\nEvery time below is local time in " + timezone + ", offset included. " +
		"When the text states a date or a time of day, write that local one as shown."
}

// Input is the per-batch user message. An empty capacity note is left out. Only the fixed input
// section is a template: the bank's text is joined on as written.
func Input(factsText, observationsText, mission, capacityNote, timezone string) (string, error) {
	input, err := pyfmt.Format(splitInputSection, nil, map[string]any{"facts_text": factsText, "observations_text": observationsText})
	if err != nil {
		return "", err
	}
	head := MissionSection(mission) + "\n\n"
	if capacityNote != "" {
		head += "## CAPACITY CONSTRAINT\n\n" + capacityNote + "\n\n"
	}
	return head + TimezoneSection(timezone) + "\n\n" + input, nil
}

// DedupPrompt asks whether the new observation restates the existing one.
func DedupPrompt(newText, existing string) (string, error) {
	return pyfmt.Format(dedupTemplate, nil, map[string]any{"new": newText, "existing": existing})
}

// BankTimezone is the zone a bank's prompts show times in: default_timezone, or UTC when unset.
func BankTimezone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	return time.LoadLocation(name)
}

// PromptTime shows a stored time in tz at minute precision, "+00:00" written as "Z"; "" for a
// missing or placeholder time. v is what core.AsDT accepts.
func PromptTime(v any, tz *time.Location) (string, error) {
	d, err := core.AsDT(v)
	if err != nil || d == nil {
		return "", err
	}
	s := pyfmt.IsoformatSpec(d.Time().In(tz), 'T', pyfmt.TimespecMinutes)
	return strings.ReplaceAll(s, "+00:00", "Z"), nil
}
