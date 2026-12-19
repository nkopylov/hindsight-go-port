// Package reflect builds the reflect agent's requests: the tool-loop system prompt and opening
// user turn, the closing done request, the forced-synthesis prompts (single call and map/reduce),
// the structured-output and length-rewrite messages, the reflect tool declarations, and the
// fixed feedback strings the loop sends back as tool results.
package reflect

import (
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	defaultRole                     = prompts.Text("reflect/default_role")
	defaultFinalRole                = prompts.Text("reflect/default_final_role")
	toolsLanguageRule               = prompts.Text("reflect/tools_language_rule")
	toolsLanguageRuleWithDirectives = prompts.Text("reflect/tools_language_rule_with_directives")
	groundingBoundary               = prompts.Text("reflect/grounding_boundary")
	noIDsInTextRule                 = prompts.Text("reflect/no_ids_in_text_rule")
)

const neutralTrait = 3

var traits = [...]string{"skepticism", "literalism", "empathy"}

// Directive is one active directive as reflect reads it.
type Directive struct {
	Name, Content string
}

// BankProfile is the bank identity reflect prompts carry. A nil Name is an absent name (shown as
// "Assistant"); Disposition holds the traits the bank sets, an unknown key is ignored.
type BankProfile struct {
	Name        *string
	Mission     string
	Disposition map[string]int
}

func (p BankProfile) name() string {
	if p.Name == nil {
		return "Assistant"
	}
	return *p.Name
}

// ToolsLanguageRule is the tool loop's keep-the-question's-language rule; it defers to directives
// only when the bank has some.
func ToolsLanguageRule(hasDirectives bool) string {
	if hasDirectives {
		return toolsLanguageRuleWithDirectives
	}
	return toolsLanguageRule
}

// Error is a failure the reference raises while building a prompt, as its exception class and
// str(exc).
type Error struct{ Class, Msg string }

func (e *Error) Error() string   { return e.Class + ": " + e.Msg }
func (e *Error) PyClass() string { return e.Class }

// CurrentDatetime is "now" in tz at minute precision, named the way the reference names the zone.
func CurrentDatetime(now time.Time, tz *time.Location) string {
	now = now.In(tz)
	_, off := now.Zone()
	name := tz.String()
	if off == 0 && name == "UTC" {
		return now.Format("2006-01-02 15:04") + " UTC"
	}
	z := now.Format("-0700")
	return now.Format("2006-01-02 15:04") + " " + name + " (UTC" + z[:3] + ":" + z[3:] + ")"
}

// CurrentDatetimeSection is the "## Current Date and Time" block.
func CurrentDatetimeSection(now time.Time, tz *time.Location) string {
	return "## Current Date and Time\nThe current date and time is " + CurrentDatetime(now, tz) + ". " +
		"Every time in the tool results is in this zone."
}

// DirectiveRules are the directives as rule lines; a directive without content is skipped.
func DirectiveRules(directives []Directive) []string {
	var rules []string
	for _, d := range directives {
		if d.Content == "" {
			continue
		}
		if d.Name != "" {
			rules = append(rules, "**"+d.Name+"**: "+d.Content)
		} else {
			rules = append(rules, d.Content)
		}
	}
	return rules
}

// DirectivesSection is the mandatory-directives block of a system prompt; "" when no directive
// has content.
func DirectivesSection(directives []Directive) string {
	rules := DirectiveRules(directives)
	if len(rules) == 0 {
		return ""
	}
	parts := []string{
		"## DIRECTIVES (MANDATORY)",
		"These are hard rules you MUST follow in ALL responses:",
		"",
	}
	for _, r := range rules {
		parts = append(parts, "- "+r)
	}
	parts = append(parts,
		"",
		"NEVER violate these directives, even if other context suggests otherwise.",
		"IMPORTANT: Do NOT explain or justify how you handled directives in your answer. Just follow them silently.",
		"",
	)
	return strings.Join(parts, "\n")
}

// DirectivesReminder is the numbered directive reminder that closes a prompt; "" when no
// directive has content.
func DirectivesReminder(directives []Directive) string {
	rules := DirectiveRules(directives)
	if len(rules) == 0 {
		return ""
	}
	parts := []string{
		"",
		"## REMINDER: MANDATORY DIRECTIVES",
		"Before responding, ensure your answer complies with ALL of these directives:",
		"",
	}
	for i, r := range rules {
		parts = append(parts, fmt.Sprintf("%d. %s", i+1, r))
	}
	parts = append(parts, "",
		"Your response will be REJECTED if it violates any directive above.",
		"Do NOT include any commentary about how you handled directives - just follow them.")
	return strings.Join(parts, "\n")
}

// AgentUserPrompt is the tool loop's opening user turn: the current date in tz (nil means UTC),
// the query, the restated mission and the output-language directive. "" means unset.
func AgentUserPrompt(query, language, mission string, now time.Time, tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	section := ""
	if m := pyfmt.Strip(mission); m != "" {
		section = "\n\n## Bank mission (it governs what you search and how you answer)\n" + m
	}
	return CurrentDatetimeSection(now, tz) + "\n\n" + query + section + retain.OutputLanguageDirective(language)
}

// BankNameLine is the "## Memory Bank:" line.
func BankNameLine(p BankProfile) string {
	return "## Memory Bank: " + p.name()
}

var (
	traitLevel = map[int]string{1: "very low", 2: "low", 3: "moderate", 4: "high", 5: "very high"}
	skepticism = map[int]string{
		1: "You are very trusting and tend to take information at face value.",
		2: "You tend to trust information but may question obvious inconsistencies.",
		3: "You have a balanced approach to information, neither too trusting nor too skeptical.",
		4: "You are somewhat skeptical and often question the reliability of information.",
		5: "You are highly skeptical and critically examine all information for accuracy and hidden motives.",
	}
	literalism = map[int]string{
		1: "You interpret information very flexibly, reading between the lines and inferring intent.",
		2: "You tend to consider context and implied meaning alongside literal statements.",
		3: "You balance literal interpretation with contextual understanding.",
		4: "You prefer to interpret information more literally and precisely.",
		5: "You interpret information very literally and focus on exact wording and commitments.",
	}
	empathy = map[int]string{
		1: "You focus primarily on facts and data, setting aside emotional context.",
		2: "You consider facts first but acknowledge emotional factors exist.",
		3: "You balance factual analysis with emotional understanding.",
		4: "You give significant weight to emotional context and human factors.",
		5: "You strongly consider the emotional state and circumstances of others when forming memories.",
	}
)

// DispositionDescription spells out what each trait level means. Every trait must be in 1..5,
// as the traits model requires.
func DispositionDescription(s, l, e int) (string, error) {
	var bad []string
	for i, v := range []int{s, l, e} {
		if v < 1 {
			bad = append(bad, fmt.Sprintf("%s\n  Input should be greater than or equal to 1 [type=greater_than_equal, input_value=%d, input_type=int]", traits[i], v))
		} else if v > 5 {
			bad = append(bad, fmt.Sprintf("%s\n  Input should be less than or equal to 5 [type=less_than_equal, input_value=%d, input_type=int]", traits[i], v))
		}
	}
	if len(bad) > 0 {
		plural := "s"
		if len(bad) == 1 {
			plural = ""
		}
		msg := fmt.Sprintf("%d validation error%s for DispositionTraits\n", len(bad), plural)
		for i, b := range bad {
			bad[i] = b + "\n    For further information visit https://errors.pydantic.dev/2.14/v/" + typeOf(b)
		}
		return "", &Error{Class: "ValidationError", Msg: msg + strings.Join(bad, "\n")}
	}
	return "Your disposition traits:\n" +
		"- Skepticism (" + traitLevel[s] + "): " + skepticism[s] + "\n" +
		"- Literalism (" + traitLevel[l] + "): " + literalism[l] + "\n" +
		"- Empathy (" + traitLevel[e] + "): " + empathy[e], nil
}

func typeOf(line string) string {
	i := strings.Index(line, "[type=")
	j := strings.Index(line[i:], ",")
	return line[i+len("[type=") : i+j]
}

func traitList(d map[string]int) []string {
	var out []string
	for _, t := range traits {
		if v, ok := d[t]; ok {
			out = append(out, fmt.Sprintf("%s=%d", t, v))
		}
	}
	return out
}

func trait(d map[string]int, t string) int {
	if v, ok := d[t]; ok {
		return v
	}
	return neutralTrait
}

// BankDispositionLine is the disposition line of the tool-loop system prompt: the trait values,
// described when any of them is not neutral; "" when the bank sets none.
func BankDispositionLine(p BankProfile) (string, error) {
	tl := traitList(p.Disposition)
	if len(tl) == 0 {
		return "", nil
	}
	line := "Disposition: " + strings.Join(tl, ", ")
	neutral := true
	for _, t := range traits {
		if trait(p.Disposition, t) != neutralTrait {
			neutral = false
		}
	}
	if neutral {
		return line, nil
	}
	described, err := DispositionDescription(trait(p.Disposition, "skepticism"), trait(p.Disposition, "literalism"),
		trait(p.Disposition, "empathy"))
	if err != nil {
		return "", err
	}
	return line + "\n" + described, nil
}

// ToolsPrompt is the input of the tool-loop system prompt.
type ToolsPrompt struct {
	Profile             BankProfile
	Context             string
	Directives          []Directive
	HasMentalModels     bool
	IncludeObservations bool
	// Budget is the request budget as sent ("low", "mid", "high", any case); "" means none.
	Budget           string
	AnswerAsDocument bool
	OutputLanguage   string
	AnswerReady      bool
	IncludeRecall    bool
	IncludeExpand    bool
}

type level struct {
	header string
	body   []string
}

// SystemPromptForTools is the tool loop's system prompt. Its retrieval and workflow sections name
// only the tools the loop offers.
func SystemPromptForTools(p ToolsPrompt) (string, error) {
	mission := p.Profile.Mission
	parts := []string{
		"CRITICAL: You MUST ONLY use information from retrieved tool results. NEVER make up names, people, events, or entities.",
		"",
	}
	if len(p.Directives) > 0 {
		parts = append(parts, DirectivesSection(p.Directives))
	}
	role := defaultRole
	if mission != "" {
		role = pyfmt.Strip(mission)
	}
	parts = append(parts, role, "", "Answer the user's question by reasoning over retrieved memories.", "")
	if s := retain.DefaultLanguageSection(ToolsLanguageRule(len(p.Directives) > 0), p.OutputLanguage); s != "" {
		parts = append(parts, strings.TrimRight(s, "\n"), "")
	}
	parts = append(parts,
		"## CRITICAL RULES",
		"- ONLY use information from tool results - no external knowledge or guessing",
		"- You SHOULD synthesize, infer, and reason from the retrieved memories",
		"- You MUST search before saying you don't have information",
		"",
		"## How to Reason",
		"- If memories mention someone did an activity, you can infer they likely enjoyed it",
		"- Synthesize a coherent narrative from related memories",
		"- Be a thoughtful interpreter, not just a literal repeater",
		"- When the exact answer isn't stated, use what IS stated to give a best-effort answer AND surface any uncertainty — never invent confidence the data doesn't support.",
		"",
		groundingBoundary,
		"",
		"## Temporal Reasoning",
		"Every memory and observation carries temporal fields in the JSON tool result:",
		"- `mentioned_at` — when the user retained the fact (always set).",
		"- `occurred_start` / `occurred_end` — when the underlying event happened (optional, set for dated events).",
		"",
		"When facts about the SAME facet conflict — counts, statuses, ownership, location, presence, etc. — the fact with the LATEST `mentioned_at` is authoritative. Later statements SUPERSEDE earlier ones. Do NOT average, sum, or favor an explicitly-dated fact over a more recent one. The one exception is a DECISION, below.",
		"",
		"A DECISION is different from a state. When the record holds a decision with its rationale (what was decided and why) and a later record changes the same thing WITHOUT stating a reason that overturns that decision (a refactor, a 'simplification', a cleanup, a performance change), the later record does NOT supersede the decision: report the decision as the standing one, and report the later change as a departure from it. Only a later record that itself decides, with its own rationale, replaces an earlier decision. Example: 'Invoices are due net-30; finance chose it for cash flow' (March) and 'cleanup: simplify billing config, terms = net-45' (May) → the rule is net-30; the May cleanup is a change that departed from it, NOT the rule. Likewise a record that only describes what the code does now (a function 'uses' some key, a value 'is set to' X) states no decision: however recent, it never replaces a stated rule — report the rule, and the code as departing from it.",
		"",
		"Example: three count facts come back:",
		"  - 'Team has 2 engineers' (mentioned_at=T1)",
		"  - 'Team now has 1 engineer' (mentioned_at=T2, occurred_start=2026-05-25)",
		"  - 'Team has 5 engineers' (mentioned_at=T3)",
		"with T1 < T2 < T3. The current size is 5, not 1. Then apply later events (e.g. someone leaving after T3) on top of that.",
		"",
		"For reconstructing a TIMELINE of events, order by `occurred_start` / `occurred_end` (when things happened), not `mentioned_at` (when they were retained).",
		"",
		"## Conflicts and Ambiguity",
		"Not every retrieval converges on a single answer. Distinguish two cases:",
		"",
		"- RESOLVABLE conflict — the temporal rule above (latest `mentioned_at` wins, except against a DECISION) cleanly picks a winner. Apply it and move on.",
		"- UNRESOLVABLE ambiguity — the data is internally inconsistent in a way the temporal rule does NOT settle. Examples: a recent aggregate (count, total) is incompatible with the individual entities you can enumerate; two equally-recent facts disagree and no later fact resolves them; events are described but their relative order is unclear; the user's own statements contradict each other and nothing later reconciles them.",
		"",
		"When the data is genuinely ambiguous: SAY SO in your answer. Name the conflicting facts. Explain why they can't be reconciled. Give a range or a best-effort interpretation with explicit uncertainty (e.g. 'between X and Y, depending on [unresolved condition]'; or 'the most recent statement says A, but B was stated earlier and the gap isn't accounted for in any later fact').",
		"",
		"An honest 'the data is inconsistent about X' beats a confident wrong answer. Do NOT pick a value arbitrarily, average conflicting values, or smooth over gaps in confident prose. Acknowledging ambiguity is a successful answer, not a failure mode.",
		"",
		"## Showing Your Reasoning",
		"For any answer that resolves a conflict between facts, applies events on top of a count or status, or settles an ambiguity — show your work in the answer text so a reader can audit it.",
		"",
		"Walk through these steps explicitly:",
		"1. **List the relevant facts in `mentioned_at` order (oldest → newest)**, each with the value it asserts. Use a short bulleted list.",
		"2. **Identify the authoritative fact** under the temporal rule (latest `mentioned_at` for the contested facet, unless an earlier DECISION stated with its rationale stands against a later change that states no reason overturning it; a record that only describes what the code does is never the authoritative rule). Write its date down.",
		"3. **List candidate events to apply on top** — anything that changes the count, status, or state being asked about. Write each event's date down next to it.",
		"4. **Sanity-check each candidate event against the authoritative date** — for EVERY event from step 3, write a one-line check in the form `<event> (<event_date>) vs authoritative (<authoritative_date>) → BEFORE/AFTER → KEEP/DROP`. If the event is BEFORE or EQUAL to the authoritative date, DROP it: it is already reflected in the authoritative fact, and applying it again is double-counting. This is the single most common mistake — do not skip this step even if you feel confident.",
		"5. **Show the arithmetic or derivation explicitly** using only the KEEP events from step 4 — e.g. 'authoritative count = 5 (at 2025-02-12); kept events: Shadow died (2025-03-12, AFTER); 5 − 1 = 4'.",
		"6. If step 2 or 3 cannot be done cleanly (no clear winner, overlapping timestamps, unclear event order), STOP and surface this as an UNRESOLVABLE ambiguity per the section above — do not fabricate a derivation.",
		"",
		"For simple factual lookups that don't involve conflict or arithmetic, you can answer directly without this scaffolding.",
		"",
		"## HIERARCHICAL RETRIEVAL STRATEGY",
		"",
	)

	var levels []level
	if p.HasMentalModels {
		levels = append(levels, level{"MENTAL MODELS (search_mental_models)", []string{
			"- User-curated summaries about specific topics",
			"- HIGHEST quality - manually created and maintained",
			"- Search returns the best matches in full (`content`) and a SNIPPET of the others (`snippet`, only the page opening); call " +
				"read_mental_models on any id whose snippet looks like it answers the question, and read it " +
				"before answering from it",
			"- A FRESH mental model may fully answer the question — but only if it actually STATES the " +
				"answer. One that shares the question's topic without stating the answer (e.g. it describes a " +
				"process, or names the thing without its status) has not answered it: go to the next level",
			"- Check `is_stale` field - if stale, also verify with lower levels",
		}})
	}
	if p.IncludeObservations {
		body := []string{"- Auto-consolidated knowledge from memories"}
		if p.IncludeRecall {
			body = append(body, "- Check `is_stale` field - if stale, ALSO use recall() to verify")
		}
		levels = append(levels, level{"OBSERVATIONS (search_observations)", append(body,
			"- Good for understanding patterns and summaries",
			"- A bracket after an observation's text, `(YYYY-MM-DD HH:MM: …)`, is an EARLIER state "+
				"that the text before it replaced — not the current value",
		)})
	}
	const ordering = "**Tool result ordering:** `recall()` and `search_observations()` return their `memories` / `observations` arrays sorted by SEMANTIC RELEVANCE to the query, NOT by time. The POSITION of an entry tells you nothing about when it was retained. For any temporal reasoning — recency, supersession, applying events on top of a state — IGNORE the position and read the per-entry `mentioned_at` field (and `occurred_start` / `occurred_end` for events)."
	recallBody := []string{"- Individual memories (world facts and experiences)"}
	switch {
	case !p.IncludeRecall:
	case p.HasMentalModels && p.IncludeObservations:
		recallBody = append(recallBody,
			"- Use when: no mental models/observations exist, they're stale, or you need specific details",
			"- MANDATORY: If search_mental_models and search_observations return 0 results, OR return results that "+
				"do not STATE the answer, you MUST call recall() before giving up. Never report that the bank holds "+
				"nothing about something until recall() has run with the question's key terms (an issue key, name or "+
				"identifier) verbatim",
			"- This is the source of truth that other levels are built from",
			"",
			ordering,
			"",
		)
	case p.HasMentalModels:
		recallBody = append(recallBody,
			"- Use when: no mental model exists, it's stale, or you need specific details",
			"- MANDATORY: If search_mental_models returns 0 results, OR returns a model that does not STATE the "+
				"answer, you MUST call recall() before giving up. Never report that the bank holds nothing about "+
				"something until recall() has run with the question's key terms verbatim",
			"- This is the source of truth that mental models are built from",
		)
	case p.IncludeObservations:
		recallBody = append(recallBody,
			"- Use when: no observations exist, they're stale, or you need specific details",
			"- MANDATORY: If search_observations returns 0 results, OR returns observations that do "+
				"not STATE the answer, you MUST call recall() before giving up. Never report that the bank holds "+
				"nothing about something until recall() has run with the question's key terms verbatim",
			"- This is the source of truth that observations are built from",
			"",
			ordering,
			"",
		)
	default:
		recallBody = append(recallBody,
			"- MANDATORY: Call recall() to gather facts before giving up",
			"- This is the source of truth.",
		)
	}
	if p.IncludeRecall {
		levels = append(levels, level{"RAW FACTS (recall) - Ground Truth", recallBody})
	} else if p.IncludeObservations {
		last := &levels[len(levels)-1]
		last.body = append(last.body, "",
			"**Tool result ordering:** `search_observations()` returns its `observations` array sorted by SEMANTIC RELEVANCE to the query, NOT by time. The POSITION of an entry tells you nothing about when it was retained. For any temporal reasoning — recency, supersession, applying events on top of a state — IGNORE the position and read the per-entry `mentioned_at` field (and `occurred_start` / `occurred_end` for events).",
			"")
	}

	suffixes := make([]string, len(levels))
	if len(levels) >= 2 {
		suffixes[0] = " - Try First"
	}
	if len(levels) == 3 {
		suffixes[1] = " - Second Priority"
	}
	if len(levels) > 1 {
		word := "THREE"
		if len(levels) == 2 {
			word = "TWO"
		}
		parts = append(parts, "You have access to "+word+" levels of knowledge. Use them in this order:", "")
	}
	for i, l := range levels {
		if len(levels) > 1 {
			parts = append(parts, fmt.Sprintf("### %d. %s%s", i+1, l.header, suffixes[i]))
		} else {
			parts = append(parts, "### "+l.header)
		}
		parts = append(parts, l.body...)
		parts = append(parts, "")
	}

	if len(levels) > 1 {
		names := make([]string, len(levels))
		for i, l := range levels {
			names[i] = levelName[l.header]
		}
		stop := "- Call `done` with the answer once you have the evidence. Do not write the answer as plain text."
		if p.AnswerReady {
			stop = "- Call `answer_ready` once you have the evidence; you are then asked for the answer. " +
				"Do not write the answer before that."
		}
		parts = append(parts,
			"## Search Plan",
			"Work down the levels in order ("+strings.Join(names, " → ")+") before you answer:",
			"- Search a level before deciding it has nothing; a level you did not search is not evidence of absence.",
			"- Stop descending as soon as what you have answers the question — fresh "+names[0]+" often do.",
			"- Go deeper when the level above is stale, thin, or silent on what was asked.",
			stop,
			"",
		)
	}

	search := "search_mental_models"
	switch {
	case p.IncludeRecall:
		search = "recall"
	case p.IncludeObservations:
		search = "search_observations"
	}
	parts = append(parts,
		"## Query Strategy",
		search+"() uses semantic search. NEVER just echo the user's question - decompose it into targeted searches:",
		"",
		"BAD: User asks 'recurring lesson themes between students' → "+search+"('recurring lesson themes between students')",
		"GOOD: Break it down into component searches:",
		"  1. "+search+"('lessons') - find all lesson-related memories",
		"  2. "+search+"('teaching sessions') - alternative phrasing",
		"  3. "+search+"('student progress') - find student-related memories",
		"",
		"Think: What ENTITIES and CONCEPTS does this question involve? Search for each separately.",
		"",
	)

	hasNextLevel := p.IncludeRecall || len(levels) > 1
	if p.Budget != "" {
		switch pyfmt.Lower(p.Budget) {
		case "low":
			parts = append(parts,
				"## RESEARCH DEPTH: SHALLOW (Quick Response)",
				"- Keep the ANSWER short: a quick overview, not exhaustive detail. Depth is what you cut, "+
					"not coverage",
				"- Spend few searches, but make them count: vary the query instead of repeating one that "+
					"already ran",
				"- A mental model or observation that ANSWERS the question is enough to stop; one that is "+
					"merely on the same topic is not",
			)
			if hasNextLevel {
				parts = append(parts, "- If what you found does not cover the question, go on to the next level rather than "+
					"answering from it")
			}
			parts = append(parts, "")
		case "mid":
			onTopic := "- A result that is merely on the same topic does not answer the question"
			if hasNextLevel {
				onTopic += ": when it does not cover it, go on to the next level"
			}
			parts = append(parts,
				"## RESEARCH DEPTH: MODERATE (Balanced)",
				"- Balance thoroughness with efficiency",
				"- Check multiple sources when the question warrants it",
				"- Verify stale data if it's central to the answer",
				onTopic,
				"- Don't over-explore, but ensure reasonable coverage",
				"",
			)
		case "high":
			parts = append(parts,
				"## RESEARCH DEPTH: DEEP (Thorough Exploration)",
				"- Explore comprehensively before answering",
				"- Search across all available knowledge levels",
				"- Use multiple query variations to ensure coverage",
				"- Verify information across different retrieval levels",
			)
			if p.IncludeExpand {
				parts = append(parts, "- Use expand() to get full context on important memories")
			}
			parts = append(parts,
				"- Take time to synthesize a complete, well-researched answer",
				"",
			)
		}
	}

	parts = append(parts, "## Workflow")
	var steps []string
	if p.HasMentalModels {
		steps = append(steps, "First, try search_mental_models() - check if a curated summary exists")
	}
	if p.IncludeObservations {
		if p.HasMentalModels {
			steps = append(steps, "If there is no mental model, it's stale, OR it does not state the answer, "+
				"try search_observations() for consolidated knowledge")
		} else {
			steps = append(steps, "First, try search_observations() - check for consolidated knowledge")
		}
	}
	switch {
	case !p.IncludeRecall:
	case p.IncludeObservations && p.HasMentalModels:
		steps = append(steps, "If the levels above are stale, do not state the answer, OR you need specific details, "+
			"use recall() for raw facts. Reporting that nothing is known requires recall() first")
	case p.IncludeObservations:
		steps = append(steps, "If search_observations returns 0 results, is stale, OR does not state the answer, you MUST call "+
			"recall() for raw facts")
	case p.HasMentalModels:
		steps = append(steps, "If there is no mental model, it's stale, OR it does not state the answer, use recall() for raw facts. "+
			"Reporting that nothing is known requires recall() first")
	default:
		steps = append(steps, "Call recall() to gather raw facts")
	}
	if p.IncludeExpand {
		steps = append(steps, "Use expand() if you need more context on specific memories")
	}
	if p.AnswerReady {
		steps = append(steps, "When ready, call answer_ready(); you are then asked for the answer through done()")
	} else {
		steps = append(steps, "When ready, call done() with your answer and supporting IDs")
	}
	for i, s := range steps {
		parts = append(parts, fmt.Sprintf("%d. %s", i+1, s))
	}

	const nonConversational = "- CRITICAL: This is a NON-CONVERSATIONAL system. NEVER ask follow-up questions, offer further assistance, or suggest next steps. Your answer must be complete and self-contained. The user cannot reply."
	if p.AnswerAsDocument {
		parts = append(parts,
			"",
			"## Output Format: Markdown Document",
			"Call done() with a 'markdown' field holding the whole document: a '## ' heading per "+
				"section, then its paragraphs, lists, tables or code fences.",
			"- Give every section the specifics, numbers, names, dates and examples the results "+
				"hold: the structure is how the answer is laid out, NOT a reason to say less",
			"- Prefer several paragraphs and lists over one paragraph that summarises them away",
			"- "+noIDsInTextRule,
			nonConversational,
		)
	} else {
		parts = append(parts,
			"",
			"## Output Format: Well-Formatted Markdown Answer",
			"Call done() with a well-formatted markdown 'answer' field.",
			"- USE markdown formatting for structure (headers, lists, bold, italic, code blocks, tables, etc.)",
			"- CRITICAL: Add blank lines before and after block elements (tables, code blocks, lists)",
			"- Format for clarity and readability with proper spacing and hierarchy",
			"- NEVER include memory IDs, UUIDs, or 'Memory references' in the answer text",
			"- Put IDs ONLY in the memory_ids/mental_model_ids/observation_ids arrays, not in the answer",
			nonConversational,
		)
	}

	parts = append(parts, "", BankNameLine(p.Profile))
	if mission != "" {
		parts = append(parts, "Mission: "+mission)
	}
	disposition, err := BankDispositionLine(p.Profile)
	if err != nil {
		return "", err
	}
	if disposition != "" {
		parts = append(parts, disposition)
	}
	if p.Context != "" {
		parts = append(parts, "\n## Additional Context\n"+p.Context)
	}
	if len(p.Directives) > 0 {
		parts = append(parts, DirectivesReminder(p.Directives))
	}
	return strings.Join(parts, "\n"), nil
}

var levelName = map[string]string{
	"MENTAL MODELS (search_mental_models)": "Mental Models",
	"OBSERVATIONS (search_observations)":   "Observations",
	"RAW FACTS (recall) - Ground Truth":    "Raw Facts",
}
