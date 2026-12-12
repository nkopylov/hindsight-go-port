package core

import (
	"math"
	"reflect"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	generic             = "Record only industry-level trends. Name no specific company."
	bankMission         = "Record what the user worked on."
	bankSourceFacts     = 4096
	bankSourceFactsPerO = 256
)

func pj(t *testing.T, text string) any {
	t.Helper()
	v, err := pyjson.LoadsString(text)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func cfg(t *testing.T, strategies, scopeLimits string) *ScopeConfig {
	mission := bankMission
	return &ScopeConfig{ConsolidationStrategies: pj(t, strategies), ObservationScopeLimits: pj(t, scopeLimits),
		ObservationsMission: &mission, MaxObservationsPerScope: 50,
		ConsolidationSourceFactsMaxTokens: bankSourceFacts, ConsolidationSourceFactsMaxTokensPerObservation: bankSourceFactsPerO}
}

func scoped(t *testing.T, c *ScopeConfig, tags ...string) *ScopeConfig {
	t.Helper()
	s, err := ConfigForScope(c, tags)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mission(t *testing.T, c *ScopeConfig, tags ...string) string {
	t.Helper()
	return *scoped(t, c, tags...).ObservationsMission
}

func limit(t *testing.T, c *ScopeConfig, tags ...string) int64 {
	t.Helper()
	n, err := EffectiveScopeLimit(c, tags)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func parse(t *testing.T, raw string) []Strategy {
	t.Helper()
	s, err := ParseStrategies(pj(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func i64(n int64) *int64 { return &n }

func pat(tags ...string) ScopePattern { return ScopePattern{Tags: tags, TagsMatch: "all"} }

func TestParseStrategiesUpstream(t *testing.T) {
	g := `"` + generic + `"`
	for _, raw := range []string{
		`null`, `"not-a-list"`, `{}`, `[null]`, `["string-entry"]`,
		`[{"scopes": [], "observations_mission": ` + g + `}]`,
		`[{"scopes": [{"tags": []}], "observations_mission": ` + g + `}]`,
		`[{"scopes": ["company:*"], "observations_mission": ` + g + `}]`,
		`[{"scopes": [["company:*"]], "observations_mission": ` + g + `}]`,
		`[{"scopes": [{"tag": ["company:*"]}], "observations_mission": ` + g + `}]`,
		`[{"scopes": "company:*", "observations_mission": ` + g + `}]`,
		`[{"scopes": [{"tags": ["company:*", 3]}], "observations_mission": ` + g + `}]`,
		`[{"observations_mission": ` + g + `}]`,
		`[{"scopes": [{"tags": ["company:*"]}]}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "observations_mission": ""}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "   "}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "observations_mission": 42}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": "20"}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": true}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "consolidation_source_facts_max_tokens": "2048"}]`,
		`[{"scopes": [{"tags": ["company:*"]}], "consolidation_source_facts_max_tokens_per_observation": false}]`,
		`[{"scopes": [{"tags": ["company:*"], "tags_match": "exact"}]}]`,
	} {
		if got := parse(t, raw); len(got) != 0 {
			t.Errorf("%s: %+v, want none", raw, got)
		}
	}

	gm, ub := generic, "User brief."
	got := parse(t, `[
		{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`"},
		{"scopes": [{"tags": ["team:*"]}], "max_observations_per_scope": 20},
		{"scopes": [{"tags": ["user:*"]}], "observations_mission": "User brief.", "max_observations_per_scope": 5},
		{"scopes": [{"tags": ["bad"]}]}]`)
	want := []Strategy{
		{Scopes: []ScopePattern{pat("company:*")}, ObservationsMission: &gm},
		{Scopes: []ScopePattern{pat("team:*")}, MaxObservationsPerScope: i64(20)},
		{Scopes: []ScopePattern{pat("user:*")}, ObservationsMission: &ub, MaxObservationsPerScope: i64(5)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("either setting or both: %+v", got)
	}

	got = parse(t, `[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`", "max_observations_per_scope": "20"}]`)
	if !reflect.DeepEqual(got, []Strategy{{Scopes: []ScopePattern{pat("company:*")}, ObservationsMission: &gm}}) {
		t.Errorf("one bad setting: %+v", got)
	}

	got = parse(t, `[{"scopes": [{"tags": ["company:*"]}, {"tags": []}, {"tags": ["org:*", "shared"]}], "observations_mission": "`+generic+`"}]`)
	if !reflect.DeepEqual(got, []Strategy{{Scopes: []ScopePattern{pat("company:*"), pat("org:*", "shared")}, ObservationsMission: &gm}}) {
		t.Errorf("unusable scope: %+v", got)
	}
}

func TestBigIntSettingSaturates(t *testing.T) {
	got := parse(t, `[{"scopes": [{"tags": ["a"]}], "max_observations_per_scope": 99999999999999999999,
		"consolidation_source_facts_max_tokens": -99999999999999999999}]`)
	if len(got) != 1 || *got[0].MaxObservationsPerScope != math.MaxInt64 || *got[0].ConsolidationSourceFactsMaxTokens != math.MinInt64 {
		t.Errorf("%+v", got)
	}
}

func TestStrategyMissionUpstream(t *testing.T) {
	c := cfg(t, `[{"scopes": [{"tags": ["company:*"]}, {"tags": ["org:*", "shared"]}], "observations_mission": "`+generic+`"}]`, `null`)
	if mission(t, c, "company:acme") != generic || mission(t, c, "org:eng", "shared") != generic ||
		mission(t, c, "user:dana") != bankMission || mission(t, c, "org:eng") != bankMission {
		t.Error("one strategy claims every scope it lists")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`"}]`, `null`)
	if mission(t, c, "company:acme") != generic {
		t.Error("claimed scope overrides the bank mission")
	}
	if mission(t, c, "user:dana") != bankMission || mission(t, c) != bankMission {
		t.Error("unclaimed scope falls back to the bank mission")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:acme"]}], "observations_mission": "Acme-specific brief."},
		{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`"}]`, `null`)
	if mission(t, c, "company:acme") != "Acme-specific brief." || mission(t, c, "company:other") != generic {
		t.Error("first claiming strategy wins")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`"},
		{"scopes": [{"tags": ["team:*"]}], "observations_mission": "Team brief."}]`, `null`)
	if mission(t, c, "company:acme") != generic || mission(t, c, "team:exec") != "Team brief." || mission(t, c, "user:dana") != bankMission {
		t.Error("federation scopes resolve independently")
	}

	if mission(t, cfg(t, `null`, `null`), "company:acme") != bankMission {
		t.Error("no strategies")
	}
	if s, err := ConfigForScope(nil, []string{"company:acme"}); s != nil || err != nil {
		t.Error("no config")
	}
}

func TestEffectiveScopeLimitUpstream(t *testing.T) {
	c := cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": 20}]`, `[{"scope": ["company:*"], "limit": 99}]`)
	if limit(t, c, "company:acme") != 20 {
		t.Error("strategies take precedence over the deprecated limits")
	}
	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "max_observations_per_scope": 20}]`, `[{"scope": ["run_*"], "limit": 1}]`)
	if limit(t, c, "run_7") != 1 || limit(t, c, "user:dana") != 50 {
		t.Error("deprecated limits apply where no strategy claims")
	}
	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`"}]`, `[{"scope": ["company:*"], "limit": 99}]`)
	if mission(t, c, "company:acme") != generic || limit(t, c, "company:acme") != 99 {
		t.Error("mission-only strategy leaves the cap to the deprecated field")
	}
	if n, _ := EffectiveScopeLimit(nil, []string{"a"}); n != -1 {
		t.Error("no config is unlimited")
	}
}

func TestSourceFactsLimitsUpstream(t *testing.T) {
	c := cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "consolidation_source_facts_max_tokens": 1024,
		"consolidation_source_facts_max_tokens_per_observation": 64}]`, `null`)
	if s := scoped(t, c, "company:acme"); s.ConsolidationSourceFactsMaxTokens != 1024 || s.ConsolidationSourceFactsMaxTokensPerObservation != 64 {
		t.Errorf("company: %+v", s)
	}
	if s := scoped(t, c, "user:dana"); s.ConsolidationSourceFactsMaxTokens != bankSourceFacts || s.ConsolidationSourceFactsMaxTokensPerObservation != bankSourceFactsPerO {
		t.Errorf("user: %+v", s)
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "consolidation_source_facts_max_tokens": 1024}]`, `null`)
	s := scoped(t, c, "company:acme")
	if s.ConsolidationSourceFactsMaxTokens != 1024 || s.ConsolidationSourceFactsMaxTokensPerObservation != bankSourceFactsPerO ||
		*s.ObservationsMission != bankMission || s.MaxObservationsPerScope != 50 {
		t.Errorf("each setting falls back on its own: %+v", s)
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:*"]}], "observations_mission": "`+generic+`", "max_observations_per_scope": 5,
		"consolidation_source_facts_max_tokens": 1024}]`, `null`)
	scoped(t, c, "company:acme")
	if *c.ObservationsMission != bankMission || c.MaxObservationsPerScope != 50 || c.ConsolidationSourceFactsMaxTokens != bankSourceFacts {
		t.Errorf("resolving a scope mutated the bank config: %+v", c)
	}
}

const (
	acmeCapOnly  = `{"scopes": [{"tags": ["company:acme"]}], "max_observations_per_scope": 5}`
	allCompanies = `{"scopes": [{"tags": ["company:*"]}], "observations_mission": "` + generic +
		`", "max_observations_per_scope": 20, "consolidation_source_facts_max_tokens": 1024}`
)

func TestContestedScopeUpstream(t *testing.T) {
	c := cfg(t, `[`+acmeCapOnly+`, `+allCompanies+`]`, `null`)
	acme := scoped(t, c, "company:acme")
	if acme.MaxObservationsPerScope != 5 {
		t.Error("earlier strategy wins")
	}
	if *acme.ObservationsMission != bankMission || acme.ConsolidationSourceFactsMaxTokens != bankSourceFacts {
		t.Error("a later strategy filled the winner's gaps")
	}
	other := scoped(t, c, "company:globex")
	if *other.ObservationsMission != generic || other.MaxObservationsPerScope != 20 || other.ConsolidationSourceFactsMaxTokens != 1024 {
		t.Error("the losing strategy governs the scopes it alone claims")
	}

	c = cfg(t, `[`+allCompanies+`, `+acmeCapOnly+`]`, `null`)
	if acme := scoped(t, c, "company:acme"); acme.MaxObservationsPerScope != 20 || *acme.ObservationsMission != generic {
		t.Error("list order is the priority order")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:acme"]}]}, `+allCompanies+`]`, `null`)
	if mission(t, c, "company:acme") != generic {
		t.Error("an empty strategy blocked a later one")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:acme"]}], "observations_mission": "Acme brief."}, `+allCompanies+`]`,
		`[{"scope": ["company:*"], "limit": 7}]`)
	if limit(t, c, "company:acme") != 7 {
		t.Error("the winner's missing cap falls back past later strategies")
	}
}

func TestTagsMatchUpstream(t *testing.T) {
	companyAndTeam := `[{"scopes": [{"tags": ["company:*", "team:*"]}], "observations_mission": "` + generic + `"}]`
	withMode := func(mode string) string {
		return `[{"scopes": [{"tags": ["company:*", "team:*"], "tags_match": "` + mode + `"}], "observations_mission": "` + generic + `"}]`
	}
	for _, c := range []struct {
		tags    []string
		claimed bool
	}{
		{[]string{"company:acme", "team:exec"}, true},
		{[]string{"user:dana", "team:exec", "company:acme"}, true},
		{[]string{"company:acme"}, false},
		{[]string{"team:exec"}, false},
		{[]string{}, false},
	} {
		if got := mission(t, cfg(t, companyAndTeam, `null`), c.tags...) == generic; got != c.claimed {
			t.Errorf("all: %v claimed %v", c.tags, got)
		}
	}
	for _, c := range []struct {
		tags    []string
		claimed bool
	}{
		{[]string{"company:acme", "team:exec"}, true},
		{[]string{"user:dana", "team:exec", "company:acme"}, false},
		{[]string{"company:acme"}, false},
	} {
		if got := mission(t, cfg(t, withMode("exact"), `null`), c.tags...) == generic; got != c.claimed {
			t.Errorf("exact: %v claimed %v", c.tags, got)
		}
	}

	c := cfg(t, `[{"scopes": [{"tags": ["company:*"]}, {"tags": ["team:*"]}], "observations_mission": "`+generic+`"}]`, `null`)
	if mission(t, c, "company:acme") != generic || mission(t, c, "team:exec") != generic || mission(t, c, "user:dana") != bankMission {
		t.Error("one pattern per tag")
	}

	if mission(t, cfg(t, withMode("exat"), `null`), "user:dana", "team:exec", "company:acme") != generic {
		t.Error("unknown mode falls back to all")
	}

	c = cfg(t, `[{"scopes": [{"tags": ["company:*"], "tags_match": "exact"}, {"tags": ["team:*"]}], "observations_mission": "`+generic+`"}]`, `null`)
	if mission(t, c, "company:acme") != generic || mission(t, c, "company:acme", "user:dana") != bankMission ||
		mission(t, c, "team:exec", "user:dana") != generic {
		t.Error("each pattern has its own mode")
	}
}
