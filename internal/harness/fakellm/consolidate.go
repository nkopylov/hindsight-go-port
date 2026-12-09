package fakellm

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Thresholds on the word-set similarity between a new fact and an existing observation.
const (
	repeatsSimilarity = 0.9 // Jaccard
	changesSimilarity = 0.6 // overlap coefficient
)

var (
	reFactLine     = regexp.MustCompile(`^\[(F\d+)\] (.*)$`)
	reTemporalTail = regexp.MustCompile(` \((?:occurred_start|occurred_end|mentioned_at)=[^()]*\)$`)
)

type newFact struct {
	id, sentence string
	closest      []closestObs
}

type closestObs struct {
	id     string
	marked bool
}

type observation struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func section(user, header string) string {
	i := strings.Index(user, header)
	if i < 0 {
		return ""
	}
	rest := user[i+len(header):]
	if j := strings.Index(rest, "\n### "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func parseNewFacts(user string) []newFact {
	var out []newFact
	for _, line := range strings.Split(section(user, "### New facts\n"), "\n") {
		if m := reFactLine.FindStringSubmatch(line); m != nil {
			text := reTemporalTail.ReplaceAllString(m[2], "")
			if i := strings.Index(text, " | "); i >= 0 {
				text = text[:i]
			}
			out = append(out, newFact{id: m[1], sentence: strings.TrimSpace(text)})
			continue
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "closest existing observations:")
		if !ok || len(out) == 0 {
			continue
		}
		for _, part := range strings.Split(rest, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, tail, _ := strings.Cut(part, " ")
			out[len(out)-1].closest = append(out[len(out)-1].closest, closestObs{id: id, marked: strings.Contains(tail, "stated after")})
		}
	}
	return out
}

func parseObservations(user string) map[string]string {
	body := strings.TrimSpace(section(user, "### Existing observations\n"))
	dec := json.NewDecoder(strings.NewReader(body))
	var obs []observation
	if dec.Decode(&obs) != nil {
		return nil
	}
	m := make(map[string]string, len(obs))
	for _, o := range obs {
		m[o.ID] = o.Text
	}
	return m
}

// subject is the first entity of text, a sentence-initial name included, else its first three words.
func subject(text string) string {
	known := map[string]bool{}
	for _, w := range words(text) {
		known[w.text] = true
	}
	if ents := entities(text, known, 1); len(ents) > 0 {
		return ents[0]
	}
	ws := words(text)
	if len(ws) == 0 {
		return ""
	}
	return text[:ws[min(len(ws), 3)-1].end]
}

// consolidateAnswer judges each new fact against its closest observations: near-identical text
// repeats; the first similar one changes to the fact's sentence unless an observation already says
// it (so no two observations end up with one text); the rest are unrelated. A fact nothing repeats
// or changes adds its sentence as a new observation.
func consolidateAnswer(r *chatRequest, s schema) obj {
	user := r.first("user")
	pool := parseObservations(user)
	created := map[string]string{}
	texts := map[string]bool{}
	for _, t := range pool {
		texts[pyfmt.CaseFold(t)] = true
	}
	var entries []any
	for _, f := range parseNewFacts(user) {
		e := pyjson.NewOrderedMap()
		e.Set("fact_id", f.id)
		e.Set("about", subject(f.sentence))
		if wordCount(f.sentence) < minFactWords {
			e.Set("kind", "momentary")
			e.Set("existing", []any{})
			e.Set("adds", "no")
			e.Set("new", []any{})
			e.Set("same_as_fact", nil)
			entries = append(entries, e)
			continue
		}
		e.Set("kind", "lasting")
		existing := []any{}
		touched, changed := false, false
		key := pyfmt.CaseFold(f.sentence)
		for _, c := range f.closest {
			text, ok := pool[c.id]
			if !ok {
				continue
			}
			ch := pyjson.NewOrderedMap()
			ch.Set("observation_id", c.id)
			ch.Set("observation_about", subject(text))
			jac, overlap := similarity(f.sentence, text)
			switch {
			case jac >= repeatsSimilarity:
				ch.Set("effect", "repeats")
				ch.Set("observation_text", text)
				ch.Set("text", "")
				touched = true
			case overlap >= changesSimilarity && !changed && !texts[key]:
				ch.Set("effect", "changes")
				ch.Set("observation_text", text)
				if c.marked {
					ch.Set("text", "")
				} else {
					ch.Set("text", f.sentence)
					texts[key] = true
				}
				touched, changed = true, true
			default:
				ch.Set("effect", "unrelated")
				ch.Set("observation_text", "")
				ch.Set("text", "")
			}
			existing = append(existing, ch)
		}
		e.Set("existing", existing)
		twin, dup := created[key]
		switch {
		case touched, texts[key] && !dup:
			e.Set("adds", "no")
			e.Set("new", []any{})
			e.Set("same_as_fact", nil)
		case dup:
			e.Set("adds", "no")
			e.Set("new", []any{})
			e.Set("same_as_fact", twin)
		default:
			e.Set("adds", "yes")
			e.Set("new", []any{f.sentence})
			e.Set("same_as_fact", nil)
			created[key] = f.id
			texts[key] = true
		}
		entries = append(entries, e)
	}
	if entries == nil {
		entries = []any{}
	}
	item := s.prop("facts").items()
	for i, e := range entries {
		entries[i] = conform(item, e.(obj))
	}
	out := pyjson.NewOrderedMap()
	out.Set("facts", entries)
	out.Set("deletes", []any{})
	return out
}

// conform keeps o's values where they fit the item schema and fills the rest minimally, in schema order.
func conform(item schema, o obj) obj {
	if item.node == nil {
		return o
	}
	sem := map[string]any{}
	for k, v := range o.All() {
		sem[k] = v
	}
	return item.build(sem)
}

var (
	reDedupNew      = regexp.MustCompile(`(?m)^\[NEW\] (.*)$`)
	reDedupExisting = regexp.MustCompile(`(?m)^\[EXISTING\] (.*)$`)
)

// dedupAnswer merges a new observation into an existing one only when they are near-identical.
func dedupAnswer(r *chatRequest, s schema) obj {
	var all strings.Builder
	for _, m := range r.Messages {
		all.WriteString(m.text())
		all.WriteString("\n")
	}
	text := all.String()
	var newText, oldText string
	if m := reDedupNew.FindStringSubmatch(text); m != nil {
		newText = m[1]
	}
	if m := reDedupExisting.FindStringSubmatch(text); m != nil {
		oldText = m[1]
	}
	sem := map[string]any{"action": "keep", "text": "", "reason": "fake: the observations differ"}
	if jac, _ := similarity(newText, oldText); newText != "" && jac >= repeatsSimilarity {
		sem = map[string]any{"action": "merge", "text": newText, "reason": "fake: the observations say the same"}
	}
	return s.build(sem)
}
