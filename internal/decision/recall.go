package decision

import (
	"cmp"
	"context"
	"math"
	"regexp"
	"slices"
	"strconv"
)

const (
	keepInstructions   = "Showing this memory to someone answering the question would help them, rather than distract them."
	repeatInstructions = "Memory B is a repeat of Memory A."

	maxSharedContextTokens = 4_000
	maxMemoryTokens        = 4_000
	pruneBelow             = 0.2
	pruneBelowBest         = 0.4
	repeatAbove            = 0.5
	alikeFrom              = 0.65
	maxRepeatPairs         = 100
)

var datePrefixRe = regexp.MustCompile(`^\[Date: [^\]]*\]`)

// RecallOptions are what one recall asks beyond the order.
type RecallOptions struct {
	// Prune gives a document that would not help the score 0, Dedup one that repeats a better one.
	Prune, Dedup bool
	// SharedContext is what all documents have in common.
	SharedContext string
	// Kinds are the documents' fact types: only two of one type are compared for repeats.
	Kinds []string
	// Vectors waits for the documents' stored embeddings, nil for a document without one. Without Vectors, or when it
	// returns nil, every pair is compared.
	Vectors func() [][]float32
}

// capped is text cut to limit tokens, never past a quarter of a request.
func (m *Model) capped(text string, limit int) string {
	if m.maxTokens == nil {
		return text
	}
	return m.fitted(text, min(limit, *m.maxTokens/4))
}

// RankRecall scores docs against query by one question per document: whether showing it would help. The scores are
// positions, 1 for the best.
func (m *Model) RankRecall(ctx context.Context, query string, docs []string, o RecallOptions) ([]float64, error) {
	state := "Question: " + m.capped(query, maxQueryTokens)
	if shared := m.capped(o.SharedContext, maxSharedContextTokens); shared != "" {
		state = shared + "\n\n" + state
	}
	questions := make([]Question, len(docs))
	for i, d := range docs {
		questions[i] = Question{Key: "m" + strconv.Itoa(i), Type: Noul,
			Parts: []Part{{"task", keepInstructions}, {"memory", m.capped(d, maxMemoryTokens)}}}
	}
	found, err := m.AskAll(ctx, "decision_recall_rerank", state, questions)
	if err != nil {
		return nil, err
	}
	answers := make([]float64, len(docs))
	best := 0.0
	for i, q := range questions {
		if a, _ := found.Get(q.Key); a.Noul != nil {
			answers[i] = *a.Noul
		}
		best = max(best, answers[i])
	}
	scores := positions(answers)
	if o.Prune {
		floor := max(pruneBelow, pruneBelowBest*best)
		for i, a := range answers {
			if scores[i] != 1 && a < floor {
				scores[i] = 0
			}
		}
	}
	if !o.Dedup {
		return scores, nil
	}
	repeats := m.repeatQuestions(docs, scores, o)
	if len(repeats) == 0 {
		return scores, nil
	}
	questions = make([]Question, len(repeats))
	for i, r := range repeats {
		questions[i] = r.question
	}
	if found, err = m.AskAll(ctx, "decision_recall_dedup", state, questions); err != nil {
		return nil, err
	}
	said := map[[2]int]bool{}
	for _, r := range repeats {
		if a, _ := found.Get(r.question.Key); a.Noul != nil && *a.Noul >= repeatAbove {
			said[r.pair] = true
		}
	}
	var kept []int
	for _, i := range byScore(scores) {
		if slices.ContainsFunc(kept, func(above int) bool { return said[[2]int{above, i}] }) {
			scores[i] = 0
		} else {
			kept = append(kept, i)
		}
	}
	return scores, nil
}

// positions scores each answer by its place, the best 1; equal answers keep their order.
func positions(answers []float64) []float64 {
	order := make([]int, len(answers))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(answers[b], answers[a]) })
	scores := make([]float64, len(answers))
	for pos, i := range order {
		scores[i] = float64(len(answers)-pos) / float64(len(answers))
	}
	return scores
}

// byScore is the documents still in the pool, best first.
func byScore(scores []float64) []int {
	var out []int
	for i, s := range scores {
		if s > 0 {
			out = append(out, i)
		}
	}
	slices.SortStableFunc(out, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	return out
}

type repeat struct {
	pair     [2]int // the better-ranked document first
	question Question
}

func (m *Model) repeatQuestions(docs []string, scores []float64, o RecallOptions) []repeat {
	var vectors [][]float32
	if o.Vectors != nil {
		vectors = o.Vectors()
	}
	var out []repeat
	ranked := byScore(scores)
	dates, norms, texts := make([]string, len(docs)), make([]float64, len(docs)), make([]*string, len(docs))
	for _, i := range ranked {
		dates[i] = datePrefixRe.FindString(docs[i])
		if vectors != nil {
			norms[i] = norm(vectors[i])
		}
	}
	text := func(i int) string {
		if texts[i] == nil {
			t := m.capped(docs[i], maxMemoryTokens)
			texts[i] = &t
		}
		return *texts[i]
	}
	for pos, i := range ranked {
		for _, above := range ranked[:pos] {
			if dates[above] != dates[i] && dates[above] != "" && dates[i] != "" || o.Kinds != nil && o.Kinds[above] != o.Kinds[i] {
				continue
			}
			if vectors != nil && !alike(vectors[above], vectors[i], norms[above], norms[i]) {
				continue
			}
			out = append(out, repeat{[2]int{above, i}, Question{Key: "r" + strconv.Itoa(above) + "_" + strconv.Itoa(i), Type: Noul,
				Parts: []Part{{"task", repeatInstructions}, {"memory_a", text(above)}, {"memory_b", text(i)}}}})
			if len(out) == maxRepeatPairs {
				return out
			}
		}
	}
	return out
}

func norm(v []float32) float64 {
	sum := 0.0
	for _, x := range v {
		sum += float64(float64(x) * float64(x))
	}
	return max(math.Sqrt(sum), 1e-12)
}

// alike reports embeddings, given with their norms, close enough to ask whether their texts repeat each other.
func alike(a, b []float32, normA, normB float64) bool {
	if a == nil || len(a) != len(b) {
		return false
	}
	dot := 0.0
	for i, x := range a {
		dot += float64(float64(x) * float64(b[i]))
	}
	return dot/(normA*normB) >= alikeFrom
}
