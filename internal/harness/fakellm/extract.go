package fakellm

import (
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Markers of the retain user message: the content starts after
// contentHeader and ends at the first trailer.
const contentHeader = "\nContent:\n"

var contentTrailers = []string{
	"\n\nAFTER THIS CHUNK (",
	"\n\nExtract facts ONLY from what the Content says.",
	"\n\nWrite each fact in the language",
	"\n\nExtract only what the extraction instructions above ask for.",
}

var assistantSpeakers = setOf("assistant", "agent", "ai", "bot", "ассистент", "assistent")

const (
	minFactWords    = 3
	entitiesPerFact = 6
)

// retainContent is the chunk text of a retain user message.
func retainContent(user string) string {
	i := strings.Index(user, "\nEvent Date: ")
	if i < 0 {
		i = 0
	}
	j := strings.Index(user[i:], contentHeader)
	if j < 0 {
		return ""
	}
	content := user[i+j+len(contentHeader):]
	end := len(content)
	for _, t := range contentTrailers {
		if k := strings.Index(content, t); k >= 0 && k < end {
			end = k
		}
	}
	return reFaultMarker.ReplaceAllString(content[:end], "")
}

type candidate struct {
	speaker, text string
}

// maxFacts is the per-chunk fact cap: verbose and verbatim keep more of the chunk than concise.
func maxFacts(system string) int {
	if strings.HasPrefix(system, "Extract facts from text into structured format with FIVE required dimensions") {
		return 20
	}
	return 10
}

// extractAnswer builds {"facts": [...]} for a retain extraction request from its user content.
func extractAnswer(r *chatRequest, s schema) obj {
	user := r.first("user")
	ref, hasRef := parseEventDate(user)
	content := retainContent(user)

	var cands []candidate
	var speakers []string
	for _, u := range utterances(content) {
		if u.speaker != "" {
			speakers = append(speakers, u.speaker)
		}
		for _, sent := range sentences(u.text) {
			if wordCount(sent) >= minFactWords {
				cands = append(cands, candidate{u.speaker, sent})
			}
		}
	}
	var all []string
	for _, c := range cands {
		all = append(all, c.text)
	}
	known := knownNames(all, speakers)
	if limit := maxFacts(r.first("system")); len(cands) > limit {
		picked := make([]candidate, limit)
		for i := range limit {
			picked[i] = cands[i*len(cands)/limit]
		}
		cands = picked
	}

	item := s.prop("facts").items()
	facts := make([]any, 0, len(cands))
	for i, c := range cands {
		facts = append(facts, item.build(factFields(c, i, known, ref, hasRef)))
	}
	out := pyjson.NewOrderedMap()
	for _, k := range s.propNames() {
		if k == "facts" {
			out.Set(k, facts)
		} else {
			out.Set(k, s.prop(k).minimal(0))
		}
	}
	if !has(out, "facts") {
		out.Set("facts", facts)
	}
	return out
}

func factFields(c candidate, index int, known map[string]bool, ref time.Time, hasRef bool) map[string]any {
	what := c.text
	if c.speaker != "" {
		what = c.speaker + ": " + c.text
	}
	ents := entities(what, known, entitiesPerFact)
	if mentionsFirstPerson(c.text) && !containsFold(ents, "user") {
		ents = append(ents, "user")
	}
	entAny := make([]any, len(ents))
	for i, e := range ents {
		entAny[i] = e
	}
	f := map[string]any{
		"what":             what,
		"when":             "N/A",
		"where":            where(c.text, ents),
		"who":              who(ents),
		"why":              "N/A",
		"fact_kind":        "conversation",
		"occurred_start":   nil,
		"occurred_end":     nil,
		"fact_type":        factType(c),
		"entities":         entAny,
		"causal_relations": nil,
		"from_attachments": nil,
	}
	if d, ok := findDate(c.text, ref, hasRef); ok {
		start, end := d.iso()
		f["when"] = d.text
		f["fact_kind"] = "event"
		f["occurred_start"] = start
		f["occurred_end"] = end
	}
	if index > 0 && hasCausalCue(c.text) {
		rel := pyjson.NewOrderedMap()
		rel.Set("target_index", int64(index-1))
		rel.Set("relation_type", "caused_by")
		f["causal_relations"] = []any{rel}
	}
	return f
}

func factType(c candidate) string {
	if c.speaker != "" {
		if assistantSpeakers[pyfmt.CaseFold(c.speaker)] {
			return "assistant"
		}
		return "world"
	}
	if ws := words(c.text); len(ws) > 0 {
		switch pyfmt.CaseFold(ws[0].text) {
		case "i", "я", "ich":
			return "assistant"
		}
	}
	return "world"
}

var placePrepositions = setOf("in", "at", "on", "from", "near", "to", "в", "во", "на", "из", "im", "am", "bei", "aus", "nach")

// where is the first entity right after a place preposition, else "N/A".
func where(sent string, ents []string) string {
	ws := words(sent)
	for i := 1; i < len(ws); i++ {
		if !placePrepositions[pyfmt.CaseFold(ws[i-1].text)] {
			continue
		}
		for _, e := range ents {
			if strings.HasPrefix(sent[ws[i].start:], e) {
				return e
			}
		}
	}
	return "N/A"
}

func who(ents []string) string {
	if len(ents) == 0 {
		return "N/A"
	}
	return strings.Join(ents, ", ")
}

func containsFold(xs []string, x string) bool {
	for _, e := range xs {
		if pyfmt.CaseFold(e) == x {
			return true
		}
	}
	return false
}
