package core

import (
	"math"
	"math/big"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// ScopePattern is one alternative of a strategy's scopes: tag globs and how they match ("all":
// the scope carries every glob, other tags allowed; "exact": nothing else either).
type ScopePattern struct {
	Tags      []string `json:"tags"`
	TagsMatch string   `json:"tags_match"`
}

// Matches reports whether the pattern claims the scope with these tags.
func (p ScopePattern) Matches(factTags []string) (bool, error) {
	if p.TagsMatch == "exact" {
		return scopeMatchesGlobs(p.Tags, factTags)
	}
	return scopeContainsGlobs(p.Tags, factTags)
}

// Strategy is one consolidation_strategies entry; a nil setting leaves the bank-wide value.
type Strategy struct {
	Scopes                                          []ScopePattern `json:"scopes"`
	ObservationsMission                             *string        `json:"observations_mission"`
	MaxObservationsPerScope                         *int64         `json:"max_observations_per_scope"`
	ConsolidationSourceFactsMaxTokens               *int64         `json:"consolidation_source_facts_max_tokens"`
	ConsolidationSourceFactsMaxTokensPerObservation *int64         `json:"consolidation_source_facts_max_tokens_per_observation"`
}

// Claims reports whether any of the strategy's patterns matches the scope.
func (s *Strategy) Claims(factTags []string) (bool, error) {
	for _, p := range s.Scopes {
		ok, err := p.Matches(factTags)
		if err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// pyInt is v as a Python int (bool excluded); an int beyond int64 saturates (DV4-20).
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case *big.Int:
		if x.IsInt64() {
			return x.Int64(), true
		}
		if x.Sign() > 0 {
			return math.MaxInt64, true
		}
		return math.MinInt64, true
	}
	return 0, false
}

func get(m *pyjson.OrderedMap, key string) any {
	v, _ := m.Get(key)
	return v
}

// globList is v as a non-empty list of non-empty strings.
func globList(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok || len(l) == 0 {
		return nil, false
	}
	out := make([]string, len(l))
	for i, g := range l {
		s, ok := g.(string)
		if !ok || s == "" {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func parseScopePattern(raw any) (*ScopePattern, error) {
	m, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return nil, nil
	}
	tags, ok := globList(get(m, "tags"))
	if !ok {
		return nil, nil
	}
	mode := get(m, "tags_match")
	if err := pyval.Hashable(mode); err != nil {
		return nil, err
	}
	match, _ := mode.(string)
	if match != "all" && match != "exact" {
		match = "all"
	}
	return &ScopePattern{Tags: tags, TagsMatch: match}, nil
}

// ParseStrategies parses a raw consolidation_strategies value; malformed entries, patterns and
// settings are dropped, and so is an entry left with no pattern or no setting. Order is priority.
func ParseStrategies(raw any) ([]Strategy, error) {
	l, ok := raw.([]any)
	if !ok {
		return nil, nil
	}
	var out []Strategy
	for _, entry := range l {
		m, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		rawScopes, ok := get(m, "scopes").([]any)
		if !ok {
			continue
		}
		var s Strategy
		for _, r := range rawScopes {
			p, err := parseScopePattern(r)
			if err != nil {
				return nil, err
			}
			if p != nil {
				s.Scopes = append(s.Scopes, *p)
			}
		}
		if len(s.Scopes) == 0 {
			continue
		}
		if mission, ok := get(m, "observations_mission").(string); ok && pyfmt.Strip(mission) != "" {
			s.ObservationsMission = &mission
		}
		for _, setting := range []struct {
			name string
			dst  **int64
		}{
			{"max_observations_per_scope", &s.MaxObservationsPerScope},
			{"consolidation_source_facts_max_tokens", &s.ConsolidationSourceFactsMaxTokens},
			{"consolidation_source_facts_max_tokens_per_observation", &s.ConsolidationSourceFactsMaxTokensPerObservation},
		} {
			if n, ok := pyInt(get(m, setting.name)); ok {
				*setting.dst = &n
			}
		}
		if s.ObservationsMission == nil && s.MaxObservationsPerScope == nil &&
			s.ConsolidationSourceFactsMaxTokens == nil && s.ConsolidationSourceFactsMaxTokensPerObservation == nil {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

// scopeMatchesGlobs is exact cover: every tag matched by some glob and every glob matching some
// tag; the untagged scope never matches.
func scopeMatchesGlobs(globs, tags []string) (bool, error) {
	set := scopeSet(tags)
	if len(set) == 0 {
		return false, nil
	}
	for _, t := range set {
		hit, err := anyMatch([]string{t}, globs)
		if err != nil || !hit {
			return false, err
		}
	}
	for _, g := range globs {
		hit, err := anyMatch(set, []string{g})
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

// scopeContainsGlobs is containment: every glob matches some tag, extra tags allowed.
func scopeContainsGlobs(globs, tags []string) (bool, error) {
	if len(tags) == 0 {
		return false, nil
	}
	for _, g := range globs {
		hit, err := anyMatch(tags, []string{g})
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

func anyMatch(tags, globs []string) (bool, error) {
	for _, t := range tags {
		for _, g := range globs {
			ok, err := fnmatch(t, g)
			if err != nil || ok {
				return ok, err
			}
		}
	}
	return false, nil
}

type scopeLimitRule struct {
	globs []string
	limit int64
}

func parseScopeLimitRules(raw any) []scopeLimitRule {
	l, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []scopeLimitRule
	for _, entry := range l {
		m, ok := entry.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		globs, ok := globList(get(m, "scope"))
		if !ok {
			continue
		}
		limit, ok := pyInt(get(m, "limit"))
		if !ok {
			continue
		}
		out = append(out, scopeLimitRule{globs: globs, limit: limit})
	}
	return out
}

// ScopeConfig is the part of a resolved bank config one consolidation scope reads.
type ScopeConfig struct {
	ConsolidationStrategies                         any
	ObservationScopeLimits                          any
	ObservationsMission                             *string
	MaxObservationsPerScope                         int64
	ConsolidationSourceFactsMaxTokens               int64
	ConsolidationSourceFactsMaxTokensPerObservation int64
}

// StrategyForScope is the first strategy, in list order, that claims the scope, or nil.
func StrategyForScope(c *ScopeConfig, factTags []string) (*Strategy, error) {
	strategies, err := ParseStrategies(c.ConsolidationStrategies)
	if err != nil {
		return nil, err
	}
	for i := range strategies {
		ok, err := strategies[i].Claims(factTags)
		if err != nil {
			return nil, err
		}
		if ok {
			return &strategies[i], nil
		}
	}
	return nil, nil
}

// EffectiveScopeLimit is the observation cap of one scope: the winning strategy's, else the first
// matching deprecated observation_scope_limits rule's, else the bank-wide one; -1 without config.
func EffectiveScopeLimit(c *ScopeConfig, factTags []string) (int64, error) {
	if c == nil {
		return -1, nil
	}
	s, err := StrategyForScope(c, factTags)
	if err != nil {
		return 0, err
	}
	if s != nil && s.MaxObservationsPerScope != nil {
		return *s.MaxObservationsPerScope, nil
	}
	for _, rule := range parseScopeLimitRules(c.ObservationScopeLimits) {
		ok, err := scopeMatchesGlobs(rule.globs, factTags)
		if err != nil {
			return 0, err
		}
		if ok {
			return rule.limit, nil
		}
	}
	return c.MaxObservationsPerScope, nil
}

// ConfigForScope is a copy of the config with the winning strategy's settings and the scope's
// effective cap; nil stays nil.
func ConfigForScope(c *ScopeConfig, factTags []string) (*ScopeConfig, error) {
	if c == nil {
		return nil, nil
	}
	scoped := *c
	s, err := StrategyForScope(c, factTags)
	if err != nil {
		return nil, err
	}
	if s != nil {
		if s.ObservationsMission != nil {
			scoped.ObservationsMission = s.ObservationsMission
		}
		if s.ConsolidationSourceFactsMaxTokens != nil {
			scoped.ConsolidationSourceFactsMaxTokens = *s.ConsolidationSourceFactsMaxTokens
		}
		if s.ConsolidationSourceFactsMaxTokensPerObservation != nil {
			scoped.ConsolidationSourceFactsMaxTokensPerObservation = *s.ConsolidationSourceFactsMaxTokensPerObservation
		}
	}
	if scoped.MaxObservationsPerScope, err = EffectiveScopeLimit(c, factTags); err != nil {
		return nil, err
	}
	return &scoped, nil
}

// ScopeCount is one existing observation scope and its observation count.
type ScopeCount struct {
	Tags  []string
	Count int
}

// pySliceEnd is len(xs[:n]) for a list of length l.
func pySliceEnd(l, n int) int {
	if n < 0 {
		n += l
	}
	return max(0, min(n, l))
}

// PreviewStrategies reports which scopes each raw strategy would claim, positionally aligned with
// rawStrategies (a strategy the server would drop stays, inactive), under the first-wins rule.
func PreviewStrategies(rawStrategies []any, scopes []ScopeCount, sampleLimit int, complete bool) (apiresp.ConsolidationStrategiesPreview, error) {
	var res apiresp.ConsolidationStrategiesPreview
	active := make([]bool, len(rawStrategies))
	for i, entry := range rawStrategies {
		parsed, err := ParseStrategies([]any{entry})
		if err != nil {
			return res, err
		}
		active[i] = len(parsed) > 0
	}
	hits := make([][][]int, len(rawStrategies))
	for i, entry := range rawStrategies {
		var rules []any
		if m, ok := entry.(*pyjson.OrderedMap); ok {
			rules, _ = get(m, "scopes").([]any)
		}
		for _, r := range rules {
			p, err := parseScopePattern(r)
			if err != nil {
				return res, err
			}
			var h []int
			if p != nil {
				for k, sc := range scopes {
					ok, err := p.Matches(sc.Tags)
					if err != nil {
						return res, err
					}
					if ok {
						h = append(h, k)
					}
				}
			}
			hits[i] = append(hits[i], h)
		}
	}
	winners := make([]*int, len(scopes))
	for i := range rawStrategies {
		if !active[i] {
			continue
		}
		for _, h := range hits[i] {
			for _, k := range h {
				if winners[k] == nil {
					w := i
					winners[k] = &w
				}
			}
		}
	}
	sample := func(indices []int) []apiresp.StrategyScopePreview {
		out := []apiresp.StrategyScopePreview{}
		for _, k := range indices[:pySliceEnd(len(indices), sampleLimit)] {
			tags := scopes[k].Tags
			if tags == nil {
				tags = []string{}
			}
			out = append(out, apiresp.StrategyScopePreview{Tags: tags, Count: scopes[k].Count, HandledBy: winners[k]})
		}
		return out
	}
	res.Strategies = []apiresp.StrategyPreview{}
	for i := range rawStrategies {
		sp := apiresp.StrategyPreview{Active: active[i], Rules: []apiresp.StrategyRulePreview{}}
		for _, h := range hits[i] {
			rule := apiresp.StrategyRulePreview{MatchCount: len(h), Samples: sample(h)}
			for _, k := range h {
				if winners[k] == nil || *winners[k] != i {
					rule.TakenCount++
				}
				rule.ObservationCount += scopes[k].Count
			}
			sp.Rules = append(sp.Rules, rule)
		}
		for _, w := range winners {
			if w != nil && *w == i {
				sp.ClaimedCount++
			}
		}
		res.Strategies = append(res.Strategies, sp)
	}
	var unclaimed []int
	for k, w := range winners {
		if w == nil {
			unclaimed = append(unclaimed, k)
			res.Default.ObservationCount += scopes[k].Count
		}
	}
	res.Default.MatchCount = len(unclaimed)
	res.Default.Samples = sample(unclaimed)
	res.ScopesScanned = len(scopes)
	res.Complete = complete
	return res, nil
}
