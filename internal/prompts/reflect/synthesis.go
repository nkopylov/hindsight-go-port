package reflect

import (
	"fmt"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/retain"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
	"github.com/nkopylov/hindsight-go-port/prompts"
)

var (
	finalInstructions         = prompts.Text("reflect/final_instructions")
	doneInstructions          = prompts.Text("reflect/done_instructions")
	finalSystemBase           = prompts.Text("reflect/final_system_base")
	finalLanguageRule         = prompts.Text("reflect/final_language_rule")
	documentShapeInstructions = prompts.Text("reflect/document_shape_instructions")
	lengthDirective           = prompts.Text("reflect/length_directive")
	claimsInstructions        = prompts.Text("reflect/claims_instructions")
	reduceEvidence            = prompts.Text("reflect/reduce_evidence")
	reduceInstructions        = prompts.Text("reflect/reduce_instructions")
	doneRequestStop           = prompts.Text("reflect/done_request_stop")
	doneRequestAnswer         = prompts.Text("reflect/done_request_answer")
	mmRefreshContext          = prompts.Text("reflect/mm_refresh_context")
	mmRefreshContextTime      = prompts.Text("reflect/mm_refresh_context_time")

	// ClaimsSystemPrompt is the system prompt of a split-synthesis map call.
	ClaimsSystemPrompt = prompts.Text("reflect/claims_system")
	// RoundSearchQuerySystemPrompt is the system prompt that distils a request into one search query.
	RoundSearchQuerySystemPrompt = prompts.Text("reflect/round_search_query_system")
)

const (
	finalPromptContextFraction = 0.8
	maxSharedSiblingFraction   = 0.5
	minSplitChunkTokens        = 1024
)

var splittableResultKeys = [...]string{"observations", "memories", "results"}

// HistoryEntry is one tool result kept for the standalone synthesis: the tool, its arguments
// (nil when absent) and its presented output, a JSON value as pyjson decodes it.
type HistoryEntry struct {
	Tool   string
	Input  any
	Output any
}

func (e HistoryEntry) with(output any) HistoryEntry {
	e.Output = output
	return e
}

// RenderHistoryBlock is one history entry as a fenced compact-JSON block.
func RenderHistoryBlock(e HistoryEntry) string {
	out, err := pyjson.Dumps(e.Output, pyjson.Options{DefaultStr: true})
	if err != nil {
		out = pyval.Repr(e.Output)
	}
	return "\n### From " + e.Tool + ":\n```json\n" + out + "\n```"
}

func cutEntryToBudget(enc *tokenizer.Encoding, e HistoryEntry, budget int) HistoryEntry {
	s, err := pyjson.Dumps(e.Output, pyjson.Options{Indent: pyjson.Spaces(2), DefaultStr: true})
	if err != nil {
		s = pyval.Repr(e.Output)
	}
	runes := []rune(s)
	cutOutput := func(n int) HistoryEntry {
		m := pyjson.NewOrderedMap()
		m.Set("truncated", true)
		m.Set("content", string(runes[:n]))
		return e.with(m)
	}
	n := len(runes)
	cut := cutOutput(n)
	tokens := enc.Count(RenderHistoryBlock(cut))
	for n > 0 && tokens > budget {
		keep := min(n-1, max(1, int(float64(n*budget)/float64(tokens)*0.95)))
		n = keep
		cut = cutOutput(n)
		tokens = enc.Count(RenderHistoryBlock(cut))
	}
	return cut
}

type splitter struct {
	enc           *tokenizer.Encoding
	budget        int
	chunks        [][]HistoryEntry
	current       []HistoryEntry
	currentTokens int
}

func (s *splitter) count(e HistoryEntry) int { return s.enc.Count(RenderHistoryBlock(e)) }

func (s *splitter) closeCurrent() {
	if len(s.current) > 0 {
		s.chunks = append(s.chunks, s.current)
		s.current = nil
		s.currentTokens = 0
	}
}

func (s *splitter) appendBlock(e HistoryEntry, tokens int) {
	if len(s.current) > 0 && s.currentTokens+tokens > s.budget {
		s.closeCurrent()
	}
	s.current = append(s.current, e)
	s.currentTokens += tokens
}

func (s *splitter) appendCut(e HistoryEntry) {
	cut := cutEntryToBudget(s.enc, e, s.budget)
	s.appendBlock(cut, s.count(cut))
}

func withKey(shared *pyjson.OrderedMap, key string, v any) *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	for k, x := range shared.All() {
		m.Set(k, x)
	}
	m.Set(key, v)
	return m
}

type pair struct {
	k string
	v any
}

func joinList(items []any) any { return append([]any{}, items...) }

func joinDict(items []any) any {
	m := pyjson.NewOrderedMap()
	for _, it := range items {
		p := it.(pair)
		m.Set(p.k, p.v)
	}
	return m
}

func (s *splitter) packItems(e HistoryEntry, shared *pyjson.OrderedMap, key string, items []any, join func([]any) any) {
	var piece []any
	extend := func(item any) []any { return append(append([]any{}, piece...), item) }
	for _, item := range items {
		candidate := e.with(withKey(shared, key, join(extend(item))))
		if len(piece) > 0 && s.count(candidate) > s.budget {
			partial := e.with(withKey(shared, key, join(piece)))
			s.appendBlock(partial, s.count(partial))
			piece = nil
			candidate = e.with(withKey(shared, key, join([]any{item})))
		}
		single := s.count(candidate)
		if len(piece) == 0 && single > s.budget {
			s.appendCut(candidate)
		} else {
			piece = append(piece, item)
		}
	}
	if len(piece) > 0 {
		partial := e.with(withKey(shared, key, join(piece)))
		s.appendBlock(partial, s.count(partial))
	}
}

// SplitContextHistory packs the history into chunks that each fit the synthesis budget. A block
// over the budget is split on its result entries (a big sibling of that list packed on its own),
// and only an indivisible over-budget entry is cut. Non-empty history gives at least one chunk.
func SplitContextHistory(enc *tokenizer.Encoding, history []HistoryEntry, maxContextTokens int) [][]HistoryEntry {
	s := &splitter{enc: enc, budget: max(minSplitChunkTokens, int(float64(maxContextTokens)*finalPromptContextFraction))}
	for _, e := range history {
		tokens := s.count(e)
		if tokens <= s.budget {
			s.appendBlock(e, tokens)
			continue
		}
		output, isDict := e.Output.(*pyjson.OrderedMap)
		splitKey := ""
		if isDict {
			for _, k := range splittableResultKeys {
				if l, ok := get(output, k).([]any); ok && len(l) > 0 {
					splitKey = k
					break
				}
			}
		}
		if splitKey == "" {
			s.appendCut(e)
			continue
		}
		allowance := int(float64(s.budget) * maxSharedSiblingFraction)
		var big []string
		bigSet := map[string]bool{}
		for k, v := range output.All() {
			if k == splitKey {
				continue
			}
			one := pyjson.NewOrderedMap()
			one.Set(k, v)
			if s.count(HistoryEntry{Tool: e.Tool, Output: one}) > allowance {
				big = append(big, k)
				bigSet[k] = true
			}
		}
		shared := pyjson.NewOrderedMap()
		for k, v := range output.All() {
			if k != splitKey && !bigSet[k] {
				shared.Set(k, v)
			}
		}
		s.packItems(e, shared, splitKey, get(output, splitKey).([]any), joinList)
		for _, k := range big {
			switch v := get(output, k).(type) {
			case *pyjson.OrderedMap:
				var items []any
				for kk, vv := range v.All() {
					items = append(items, pair{kk, vv})
				}
				s.packItems(e, shared, k, items, joinDict)
			case []any:
				s.packItems(e, shared, k, v, joinList)
			default:
				s.appendCut(e.with(withKey(shared, k, v)))
			}
		}
	}
	s.closeCurrent()
	return s.chunks
}

func get(m *pyjson.OrderedMap, k string) any {
	v, _ := m.Get(k)
	return v
}

func bankIdentitySection(p BankProfile, additionalContext string) []string {
	parts := []string{"## Memory Bank Context\nName: " + p.name()}
	if p.Mission != "" {
		parts = append(parts, "Mission: "+p.Mission)
	}
	if len(p.Disposition) > 0 {
		if tl := traitList(p.Disposition); len(tl) > 0 {
			parts = append(parts, "Disposition: "+strings.Join(tl, ", "))
		}
	}
	if additionalContext != "" {
		parts = append(parts, "\n## Additional Context\n"+additionalContext)
	}
	return parts
}

// LengthDirective is the soft visible-length line of a synthesis prompt: a target for a document
// (a page's length budget), a ceiling for an answer; "" for nil.
func LengthDirective(maxTokens *int, asDocument bool) string {
	if maxTokens == nil {
		return ""
	}
	target := fmt.Sprintf("Keep the answer under %d tokens. Write only as much as the question needs: "+
		"a simple question gets a short answer. ", *maxTokens)
	if asDocument {
		target = fmt.Sprintf("Aim for a complete, self-contained answer of approximately %d tokens. ", *maxTokens)
	}
	return lengthDirective + target + "Finishing cleanly matters more than length: end on a complete sentence and NEVER stop " +
		"mid-word, mid-list, or mid-code-fence. If you near the budget, wrap up gracefully rather " +
		"than cutting off."
}

// FinalPrompt is the user message of the forced synthesis: bank identity, the history blocks
// newest first within the token budget (shown oldest first), the question and the instructions.
func FinalPrompt(enc *tokenizer.Encoding, query string, history []HistoryEntry, p BankProfile, additionalContext string,
	maxContextTokens int, maxTokens *int, language string, asDocument bool) string {
	parts := bankIdentitySection(p, additionalContext)
	if len(history) > 0 {
		parts = append(parts, "\n## Retrieved Data (synthesize and reason from this data)")
		budget := int(float64(maxContextTokens) * finalPromptContextFraction)
		var rendered []string
		truncated := false
		for i := len(history) - 1; i >= 0; i-- {
			block := RenderHistoryBlock(history[i])
			tokens := enc.Count(block)
			if tokens > budget {
				truncated = true
				break
			}
			rendered = append(rendered, block)
			budget -= tokens
		}
		for i := len(rendered) - 1; i >= 0; i-- {
			parts = append(parts, rendered[i])
		}
		if truncated {
			parts = append(parts, "\n*Note: Some earlier tool results were omitted to stay within the context window.*")
		}
	} else {
		parts = append(parts, "\n## Retrieved Data\nNo data was retrieved.")
	}
	parts = append(parts, "\n## Question\n"+query, "\n## Instructions\n"+finalInstructions)
	if maxTokens != nil {
		parts = append(parts, LengthDirective(maxTokens, asDocument))
	}
	return strings.Join(parts, "\n") + retain.OutputLanguageDirective(language)
}

// DoneRequestPrompt is the closing user turn asking for the answer as a done call.
func DoneRequestPrompt(query string, maxTokens *int, language string, asDocument bool) string {
	parts := []string{
		"## Answer now",
		doneRequestStop,
		doneRequestAnswer,
		"\n## Question\n" + query,
		"\n## Instructions\n" + doneInstructions,
	}
	if asDocument {
		parts = append(parts, documentShapeInstructions)
	}
	if maxTokens != nil {
		parts = append(parts, LengthDirective(maxTokens, asDocument))
	}
	return strings.Join(parts, "\n") + retain.OutputLanguageDirective(language)
}

// ChunkClaimsPrompt is the user message of one split-synthesis map call.
func ChunkClaimsPrompt(query string, chunk []HistoryEntry) string {
	parts := []string{"## Retrieved Data (extract relevant claims from this data)"}
	for _, e := range chunk {
		parts = append(parts, RenderHistoryBlock(e))
	}
	parts = append(parts, "\n## Question\n"+query, claimsInstructions)
	return strings.Join(parts, "\n")
}

// ReducePrompt is the user message that writes the answer from every map call's claims.
func ReducePrompt(query string, claimSections []string, p BankProfile, additionalContext string, maxTokens *int,
	language string, asDocument bool) string {
	parts := bankIdentitySection(p, additionalContext)
	parts = append(parts, reduceEvidence)
	for i, s := range claimSections {
		parts = append(parts, fmt.Sprintf("\n### Evidence pass %d:\n%s", i+1, s))
	}
	parts = append(parts, "\n## Question\n"+query, reduceInstructions+finalInstructions)
	if maxTokens != nil {
		parts = append(parts, LengthDirective(maxTokens, asDocument))
	}
	return strings.Join(parts, "\n") + retain.OutputLanguageDirective(language)
}

// FinalSystemPrompt is the system prompt of the forced synthesis and the reduce call; mission ""
// means the default role.
func FinalSystemPrompt(mission, language string, directives []Directive, tz *time.Location, clk clock.Clock) (string, error) {
	if tz == nil {
		tz = time.UTC
	}
	role := defaultFinalRole
	if mission != "" {
		role = pyfmt.Strip(mission)
	}
	base, err := pyfmt.Format(finalSystemBase, nil, map[string]any{
		"role_section": role, "grounding_boundary": groundingBoundary, "no_ids_rule": noIDsInTextRule,
	})
	if err != nil {
		return "", err
	}
	rule := finalLanguageRule
	if len(directives) > 0 {
		rule += "\n- If a directive above specifies a response language, follow the directive — " +
			"it takes precedence over this default."
	}
	parts := []string{DirectivesSection(directives), base, retain.DefaultLanguageSection(rule, language),
		DirectivesReminder(directives), CurrentDatetimeSection(clk.Now(), tz)}
	var kept []string
	for _, p := range parts {
		if s := pyfmt.Strip(p); s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, "\n\n"), nil
}

// MentalModelRefreshContext is the reflect context of a mental-model refresh, full or delta.
func MentalModelRefreshContext(name string, delta bool) string {
	head, err := pyfmt.Format(mmRefreshContext, nil, map[string]any{"name": name})
	if err != nil {
		panic(err)
	}
	if delta {
		return head
	}
	return head + mmRefreshContextTime
}
