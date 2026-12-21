package retain

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	userMessageTemplate       = prompts.Text("retain/user_message")
	missionPreambleTemplate   = prompts.Text("retain/mission_preamble")
	narratorTemplate          = prompts.Text("retain/narrator")
	narratorContextPrecedence = prompts.Text("retain/narrator_context_precedence")
	attachmentsTemplate       = prompts.Text("retain/attachments")
	shapeRepairTemplate       = prompts.Text("retain/shape_repair")
	neighbourBeforeHeader     = prompts.Text("retain/neighbour_before_header")
	neighbourAfterHeader      = prompts.Text("retain/neighbour_after_header")
	neighbourReminder         = prompts.Text("retain/neighbour_reminder")

	placeholderRE = regexp.MustCompile(`⟦hs-att:[0-9a-f]{12}⟧`)
)

// MetadataItem is one metadata entry, in the caller's order.
type MetadataItem struct {
	Key, Value string
}

// Chunk is what one extraction call knows about its chunk.
type Chunk struct {
	Text  string
	Index int
	// Total is the document's chunk count; 0 when it is not known (a slice of an oversized document).
	Total     int
	EventDate *pyiso.DateTime
	Context   string
	Metadata  []MetadataItem
	AgentName string
	// ContextBefore and ContextAfter are the neighbouring text shown as CONTEXT ONLY; "" shows none.
	ContextBefore, ContextAfter string
}

// ChunkPromptParts is exactly what one extraction call sends.
type ChunkPromptParts struct {
	SystemPrompt string
	UserMessage  string
	Schema       Schema
}

// BuildChunkPromptParts renders both messages for one chunk. ep, when not nil, is the extraction
// prompt already built for c.
func BuildChunkPromptParts(c Config, ch Chunk, ep *ExtractionPrompt) (ChunkPromptParts, error) {
	if ep == nil {
		built, err := BuildExtractionPrompt(c)
		if err != nil {
			return ChunkPromptParts{}, err
		}
		ep = &built
	}
	user, err := BuildUserMessage(ch, MissionPreamble(c.Mission), c.OutputLanguage, usesCustomInstructions(c))
	if err != nil {
		return ChunkPromptParts{}, err
	}
	return ChunkPromptParts{SystemPrompt: ep.SystemPrompt, UserMessage: user, Schema: ep.Schema}, nil
}

// MissionPreamble is the bank's retain mission as the user-message prefix, "" when unset. The
// mission is inserted raw: the user message never goes through str.format.
func MissionPreamble(mission string) string {
	if mission == "" {
		return ""
	}
	return mustFormat(missionPreambleTemplate, map[string]any{"retain_mission": mission})
}

// NumberingPhrase names the attachments: "1" for one, "1 to N" beyond.
func NumberingPhrase(count int) string {
	if count <= 1 {
		return "1"
	}
	return "1 to " + strconv.Itoa(count)
}

// FormatEventDate renders an event date as "Weekday, Month DD, YYYY (isoformat)"; a naive value is
// read as UTC, and a year-1/9999 placeholder is a ValueError.
func FormatEventDate(d pyiso.DateTime) (string, error) {
	if pyiso.IsPlaceholderDate(d) {
		return "", pyval.ValueError(fmt.Sprintf("Date year %d is a placeholder, not a date.", d.Year))
	}
	if !d.Aware {
		d.Aware, d.OffsetUS = true, 0
	}
	wall := time.Date(d.Year, time.Month(d.Month), d.Day, 0, 0, 0, 0, time.UTC)
	return fmt.Sprintf("%s, %s %02d, %d (%s)", wall.Weekday(), wall.Month(), d.Day, d.Year, d.Isoformat()), nil
}

// BuildUserMessage renders the extraction user message for one chunk.
func BuildUserMessage(ch Chunk, missionPreamble, outputLanguage string, customInstructions bool) (string, error) {
	chunk := llm.SanitizeText(ch.Text)
	context := "none"
	if ch.Context != "" {
		context = llm.SanitizeText(ch.Context)
	}
	eventDate := "Unknown"
	if ch.EventDate != nil {
		s, err := FormatEventDate(*ch.EventDate)
		if err != nil {
			return "", err
		}
		eventDate = s
	}
	metadata := ""
	if len(ch.Metadata) > 0 {
		lines := make([]string, len(ch.Metadata))
		for i, m := range ch.Metadata {
			lines[i] = "  " + m.Key + ": " + m.Value
		}
		metadata = "\nMetadata:\n" + strings.Join(lines, "\n")
	}
	narrator := ""
	if ch.AgentName != "" {
		narrator = mustFormat(narratorTemplate, map[string]any{"agent_name": ch.AgentName})
		if ch.Context != "" {
			narrator += narratorContextPrecedence
		}
	}
	attachments := ""
	if n := len(placeholderRE.FindAllStringIndex(chunk, -1)); n > 0 {
		attachments = mustFormat(attachmentsTemplate, map[string]any{"numbering": NumberingPhrase(n)})
	}
	var reminders strings.Builder
	if r := pyfmt.RStrip(DefaultLanguageSection(languageReminder, outputLanguage)); r != "" {
		reminders.WriteString("\n\n" + r)
	}
	if customInstructions {
		reminders.WriteString("\n\n" + customInstructionsReminder)
	}
	before, after, neighbours := "", "", ""
	if ch.ContextBefore != "" {
		before = "\n\n" + neighbourBeforeHeader + "\n<<<\n" + llm.SanitizeText(ch.ContextBefore) + "\n>>>"
	}
	if ch.ContextAfter != "" {
		after = "\n\n" + neighbourAfterHeader + "\n<<<\n" + llm.SanitizeText(ch.ContextAfter) + "\n>>>"
	}
	if ch.ContextBefore != "" || ch.ContextAfter != "" {
		neighbours = neighbourReminder
	}
	return mustFormat(userMessageTemplate, map[string]any{
		"mission_preamble":   missionPreamble,
		"chunk_place":        ChunkPlace(ch.Index, ch.Total),
		"event_date":         eventDate,
		"context":            context,
		"metadata_section":   metadata,
		"narrator_section":   narrator,
		"attachment_section": attachments,
		"before_section":     before,
		"chunk":              chunk,
		"after_section":      after,
		"reminder_section":   neighbours,
		"reminders_section":  reminders.String(),
	}), nil
}

// ChunkPlace is the chunk's place as the prompt shows it: "3/5", or "3 of a longer document" when
// total is 0 (unknown).
func ChunkPlace(index, total int) string {
	if total == 0 {
		return strconv.Itoa(index+1) + " of a longer document"
	}
	return strconv.Itoa(index+1) + "/" + strconv.Itoa(total)
}

// ShapeRepairMessage is the re-ask turn for unreadable of total facts that had no text key;
// foreignKeys are the keys they used outside the schema. False when no fact was unreadable or
// expectedKeys is empty.
func ShapeRepairMessage(unreadable, total int, foreignKeys, expectedKeys []string) (string, bool) {
	if unreadable == 0 || len(expectedKeys) == 0 {
		return "", false
	}
	which := strconv.Itoa(unreadable) + " of the " + strconv.Itoa(total)
	if unreadable == total {
		which = "All " + strconv.Itoa(total)
	}
	foreign := ""
	if len(foreignKeys) > 0 {
		sorted := append([]string(nil), foreignKeys...)
		sort.Strings(sorted)
		foreign = "Keys you used that are not in the schema: " + strings.Join(sorted, ", ") + "\n"
	}
	return mustFormat(shapeRepairTemplate, map[string]any{
		"which":         which,
		"foreign":       foreign,
		"expected_keys": strings.Join(expectedKeys, ", "),
	}), true
}

// mustFormat fills an extracted fragment whose slots are all given as strings: that cannot fail.
func mustFormat(tmpl string, kwargs map[string]any) string {
	s, err := pyfmt.Format(tmpl, nil, kwargs)
	if err != nil {
		panic(fmt.Sprintf("retain prompts: fragment format: %v", err))
	}
	return s
}
