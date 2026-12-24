package decision

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const (
	rankPrefix      = "Which candidate answers the question: "
	cutInstructions = "How far down this ranked list does genuine relevance to the question extend? " +
		"Count a candidate as relevant only if it helps answer the question."
	sufficiencyInstructions = "Does the evidence above answer the question? Judge only what the evidence states, " +
		"not what could be guessed from it."
	impactInstructions = "Is the new memory about the page's topic, or about anything the topic depends on (a " +
		"dependency, vendor, date, person or system the topic relies on)? A memory that could " +
		"threaten, block, delay or change what the topic is about counts, even when it never names " +
		"the topic. Answer no only when it concerns a different subject altogether."

	optionOverhead  = 7
	listingOverhead = 10
	maxOptions      = 250
	shortlistSize   = 12
	maxQueryTokens  = 2_000
	// A listwise request the endpoint finds too long is asked again within maxQuestionTokens, then half of that,
	// down to minQuestionTokens.
	maxQuestionTokens = 26_000
	minQuestionTokens = 3_000
	uncut             = math.MaxInt
)

var (
	impactOptions = []Option{
		{"yes", "Yes, it concerns the page's topic or something it depends on"},
		{"maybe", "Possibly, it might affect the topic or something it relies on"},
		{"unsure", "Unclear whether it bears on the topic"},
		{"depends", "It concerns something the topic relies on (a vendor, dependency, date, person or system)"},
		{"no", "No, a different subject altogether: nothing this page covers or relies on"},
	}
	cutLevels = []string{
		"Only the first candidate is relevant",
		"The first two are relevant",
		"The first three are relevant",
		"The first five are relevant",
		"The first ten are relevant",
		"All of the listed candidates are relevant",
	}
	cutDepths         = []int{1, 2, 3, 5, 10, math.MaxInt}
	sufficiencyLevels = []string{
		"The evidence does not answer the question",
		"The evidence answers part of the question; something it asks is missing",
		"The evidence fully answers the question",
	}
)

func pictureRef(n int) string { return "[[picture-" + strconv.Itoa(n) + "]]" }

func (m *Model) truncate(text string, tokens int) string { return m.enc.Truncate(text, tokens).Text }

// fitted is text cut to tokens when it is longer.
func (m *Model) fitted(text string, tokens int) string {
	if !m.enc.SurelyFits(text, tokens) && m.enc.Count(text) > tokens {
		return m.truncate(text, tokens)
	}
	return text
}

func (m *Model) countAll(texts ...string) int {
	n := 0
	for _, t := range texts {
		n += m.enc.Count(t)
	}
	return n
}

// withinWindow calls build with the full token budget, and with a smaller one each time the endpoint finds the request
// longer than its window.
func withinWindow[T any](m *Model, build func(budget int) (T, error)) (T, error) {
	budget := uncut
	if m.maxTokens != nil {
		budget = *m.maxTokens
	}
	for {
		v, err := build(budget)
		if err == nil {
			return v, nil
		}
		retryAt := budget / 2
		if budget == uncut {
			retryAt = maxQuestionTokens
		}
		if !overflowed(err) || retryAt < minQuestionTokens {
			return v, err
		}
		budget = retryAt
		slog.Warn(fmt.Sprintf("Decision model: request overflowed the window, retrying at %d tokens", budget))
	}
}

func (m *Model) askOne(ctx context.Context, scope, state string, q Question, assets []asset) (Answer, error) {
	a, err := m.ask(ctx, scope, state, []Question{q}, assets)
	if err != nil {
		return Answer{}, err
	}
	answer, ok := a.Get(q.Key)
	if !ok {
		return Answer{}, keyError(q.Key)
	}
	return answer, nil
}

func keyError(key string) error { return remote.Raise("KeyError", "'%s'", key) }

// RankOptions are the optional parts of a Rank.
type RankOptions struct {
	// Prune gives every document past the point where relevance ends the score 0.
	Prune bool
	// Shortlist is how many ranked documents the cut looks at; 0 takes the default.
	Shortlist int
	// MinKeep is the fewest documents a cut keeps.
	MinKeep int
}

// Rank scores docs against query by one question that has every document as an option. The scores are positions, 1 for
// the best.
func (m *Model) Rank(ctx context.Context, query string, docs []string, o RankOptions) ([]float64, error) {
	if len(docs) == 0 {
		return []float64{}, nil
	}
	shortlist := cmp.Or(o.Shortlist, shortlistSize)
	if m.maxTokens != nil {
		query = m.fitted(query, min(maxQueryTokens, max(50, (*m.maxTokens-200)/2)))
	}
	order, err := withinWindow(m, func(budget int) ([]int, error) { return m.rank(ctx, query, docs, budget, shortlist) })
	if err != nil {
		return nil, err
	}
	keep := len(order)
	if o.Prune {
		if keep, err = withinWindow(m, func(budget int) (int, error) { return m.cut(ctx, query, docs, order, budget, shortlist) }); err != nil {
			return nil, err
		}
	}
	keep = max(keep, min(o.MinKeep, len(order)))
	scores := make([]float64, len(docs))
	for pos, i := range order[:keep] {
		scores[i] = float64(len(order)-pos) / float64(len(order))
	}
	return scores, nil
}

func (m *Model) rankOnce(ctx context.Context, query string, docs []string, indices []int) ([]int, error) {
	if len(indices) < 2 {
		return slices.Clone(indices), nil
	}
	q := Question{Key: "rank", Type: Choice, Instructions: rankPrefix + query, Options: make([]Option, len(indices))}
	for pos, i := range indices {
		q.Options[pos] = Option{"c" + strconv.Itoa(pos), docs[i]}
	}
	a, err := m.askOne(ctx, "decision_rank", "Question: "+query, q, nil)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]float64, len(a.Probabilities))
	for _, p := range a.Probabilities {
		byKey[p.Key] = p.P
	}
	type ranked struct {
		index int
		p     float64
	}
	l := make([]ranked, len(indices))
	for pos, i := range indices {
		p, ok := byKey[q.Options[pos].Key]
		if !ok {
			return nil, keyError(q.Options[pos].Key)
		}
		l[pos] = ranked{i, p}
	}
	slices.SortStableFunc(l, func(a, b ranked) int { return cmp.Compare(b.p, a.p) })
	out := make([]int, len(l))
	for i, r := range l {
		out[i] = r.index
	}
	return out, nil
}

// rank orders the whole pool, in rounds when it exceeds the option or token limit: the best of each group meet in a
// final, the others keep their input order behind it.
func (m *Model) rank(ctx context.Context, query string, docs []string, budget, shortlist int) ([]int, error) {
	count := m.enc.Count
	if budget == uncut {
		count = func(string) int { return 0 }
	}
	net := max(50, budget-m.enc.Count("Question: "+query)-m.enc.Count(rankPrefix+query)-30)
	docs = slices.Clone(docs)
	tokens := make([]int, len(docs))
	var groups [][]int
	var current []int
	used := 0
	for i := range docs {
		tokens[i] = count(docs[i])
		if tokens[i]+optionOverhead > net {
			docs[i] = m.truncate(docs[i], max(10, net-optionOverhead))
			tokens[i] = m.enc.Count(docs[i])
		}
		item := tokens[i] + optionOverhead
		if len(current) > 0 && (len(current) >= maxOptions || used+item > net) {
			groups = append(groups, current)
			current, used = nil, 0
		}
		current = append(current, i)
		used += item
	}
	groups = append(groups, current)
	if len(groups) == 1 {
		return m.rankOnce(ctx, query, docs, groups[0])
	}
	ranked, err := parallel(ctx, len(groups), func(ctx context.Context, i int) ([]int, error) {
		return m.rankOnce(ctx, query, docs, groups[i])
	})
	if err != nil {
		return nil, err
	}
	quota := max(1, min(shortlist, maxOptions/len(ranked)))
	var finalists, rest []int
	for _, g := range ranked {
		n := min(quota, len(g))
		finalists, rest = append(finalists, g[:n]...), append(rest, g[n:]...)
	}
	if len(finalists) > maxOptions {
		rest = append(rest, finalists[maxOptions:]...)
		finalists = finalists[:maxOptions]
	}
	slices.Sort(rest)
	total := 0
	for _, i := range finalists {
		total += tokens[i] + optionOverhead
	}
	if total > net {
		limit := max(10, floorDiv(net-len(finalists)*optionOverhead, len(finalists)))
		for _, i := range finalists {
			if tokens[i] > limit {
				docs[i] = m.truncate(docs[i], limit)
			}
		}
	}
	best, err := m.rankOnce(ctx, query, docs, finalists)
	return append(best, rest...), err
}

func floorDiv(a, b int) int { return int(math.Floor(float64(a) / float64(b))) }

// cut is how many of the ranked documents are relevant.
func (m *Model) cut(ctx context.Context, query string, docs []string, order []int, budget, shortlist int) (int, error) {
	listed := order[:min(shortlist, len(order))]
	prefix := "Question: " + query + "\n\nCandidates, already ranked best first:\n"
	available := max(100, budget-m.countAll(cutInstructions)-m.countAll(cutLevels...)-50-m.enc.Count(prefix))
	texts, tokens := make([]string, len(listed)), make([]int, len(listed))
	count := m.enc.Count
	if budget == uncut {
		count = func(string) int { return 0 }
	}
	total := len(listed) * listingOverhead
	for pos, i := range listed {
		texts[pos], tokens[pos] = docs[i], count(docs[i])
		total += tokens[pos]
	}
	limit := uncut
	if total > available {
		limit = max(10, floorDiv(available-len(listed)*listingOverhead, len(listed)))
	}
	for pos := range texts {
		if tokens[pos] > limit {
			texts[pos] = m.truncate(texts[pos], limit)
		}
		texts[pos] = "[" + strconv.Itoa(pos+1) + "] " + texts[pos]
	}
	a, err := m.askOne(ctx, "decision_cut", prefix+strings.Join(texts, "\n\n"),
		Question{Key: "depth", Type: Score, Instructions: cutInstructions, Levels: cutLevels}, nil)
	if err != nil {
		return 0, err
	}
	if a.Score == nil {
		return 0, remote.Raise("ValueError", "the decision model answered the cut question with no score")
	}
	level := min(float64(len(cutDepths)-1), max(0, math.RoundToEven(*a.Score)))
	return min(cutDepths[int(level)], len(listed)), nil
}

// Sufficient reports whether evidence already answers query. pictures are the ones the evidence names by label.
func (m *Model) Sufficient(ctx context.Context, query, evidence string, pictures []Picture) (bool, error) {
	assets := m.shown(pictures)
	var refs strings.Builder
	for _, a := range assets {
		refs.WriteString("\n" + a.Label + ": " + a.ref)
	}
	prefix := "Question: " + query + "\n\nEvidence:\n"
	overhead := m.countAll(sufficiencyInstructions) + m.countAll(sufficiencyLevels...) + 50 + m.enc.Count(prefix) + m.enc.Count(refs.String())
	q := Question{Key: "sufficient", Type: Score, Instructions: sufficiencyInstructions, Levels: sufficiencyLevels}
	a, err := withinWindow(m, func(budget int) (Answer, error) {
		state := prefix + m.fitted(evidence, max(100, budget-overhead))
		if len(assets) > 0 {
			state += "\n\nPictures:" + refs.String()
		}
		return m.askOne(ctx, "decision_evidence_sufficiency", state, q, assets)
	})
	if err != nil {
		return false, err
	}
	var level int
	if key, ok := a.MostLikely(); ok {
		if level, err = strconv.Atoi(strings.TrimSpace(key)); err != nil {
			return false, remote.Raise("ValueError", "invalid literal for int() with base 10: '%s'", key)
		}
	} else if a.Score != nil {
		level = int(math.RoundToEven(*a.Score))
	} else {
		return false, remote.Raise("ValueError", "the decision model answered the sufficiency question with no score")
	}
	return level >= len(sufficiencyLevels)-1, nil
}

// CouldChangePage reports whether memory could change a page about topic that now reads page; a doubt is a yes.
func (m *Model) CouldChangePage(ctx context.Context, topic, page, memory string) (bool, error) {
	prefix := "Page topic: " + topic + "\n\nNew memory: " + memory + "\n\nThe page as it reads now:\n"
	overhead := m.countAll(impactInstructions, prefix) + 50
	for _, o := range impactOptions {
		overhead += m.enc.Count(o.Description)
	}
	a, err := withinWindow(m, func(budget int) (Answer, error) {
		return m.askOne(ctx, "decision_page_impact", prefix+m.fitted(page, max(100, budget-overhead)),
			Question{Key: "impact", Type: Choice, Instructions: impactInstructions, Options: impactOptions}, nil)
	})
	if err != nil {
		return false, err
	}
	if a.Choice != nil && *a.Choice != "" {
		return *a.Choice != "no", nil
	}
	key, _ := a.MostLikely()
	return key != "no", nil
}
