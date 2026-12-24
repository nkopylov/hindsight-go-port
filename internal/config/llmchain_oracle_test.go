//go:build oracle

package config

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
)

var chainPrefixes = []string{"", "RETAIN_", "REFLECT_", "CONSOLIDATION_", "MENTAL_MODEL_REFRESH_"}

// compareChainEnv parses env on both sides: same values, or both refuse with the same text.
func compareChainEnv(t *testing.T, o *oracle.Pool, env []string) (accepted bool) {
	t.Helper()
	py, perr := pyFromEnv(t, o, env)
	c, gerr := Parse(env)
	var ue *UnsupportedError
	if errors.As(gerr, &ue) && strings.Contains(ue.Msg, "NaN/Infinity") {
		return false
	}
	var oe *oracle.Error
	if gerr != nil && strings.HasPrefix(gerr.Error(), "invalid JSON: ") && errors.As(perr, &oe) && oe.Class == "JSONDecodeError" {
		return false
	}
	switch {
	case (perr == nil) != (gerr == nil):
		t.Errorf("%q: python err %v, go err %v", env, perr, gerr)
	case perr != nil:
		if errors.As(perr, &oe) && oe.Msg != gerr.Error() {
			t.Errorf("%q:\n python %q\n go     %q", env, oe.Msg, gerr)
		}
	default:
		for _, d := range compareValues(py, c) {
			t.Errorf("%q: %s", env, d)
		}
	}
	return perr == nil
}

// TestOracleLLMMembers sets random values on the settings of chain members 1..3 of every operation.
func TestOracleLLMMembers(t *testing.T) {
	o := startOracle(t)
	r := rand.New(rand.NewPCG(20261222, 1))
	names := []string{"openai", "openai", "ollama", "Gemini", "gemini", "anthropic", "mock", "a.b:C", "", "ChatGPT", "groq", "x",
		"bedrock", "vertexai", "fireworks", "openai-responses", "openai-codex", "nous"}
	suffixes := []string{"MODEL", "BASE_URL", "REASONING_EFFORT", "EXTRA_BODY", "DEFAULT_HEADERS", "CACHE_AFFINITY",
		"GEMINI_SERVICE_TIER", "TIMEOUT", "TIMEOUT", "MAX_RETRIES", "MAX_RETRIES", "API_KEY",
		"BEDROCK_SERVICE_TIER", "VERTEXAI_PROJECT_ID", "VERTEXAI_REGION", "VERTEXAI_SERVICE_ACCOUNT_KEY", "CODEX_HOME"}
	accepted := 0
	const n = 1500
	for range n {
		env := []string{"HINDSIGHT_API_LLM_API_KEY=k"}
		if r.IntN(4) == 0 {
			env = append(env, "ANTHROPIC_FEDERATION_RULE_ID=r")
		}
		for _, prefix := range chainPrefixes {
			if r.IntN(3) > 0 {
				continue
			}
			for _, i := range []string{"1", "2", "3"} {
				base := "HINDSIGHT_API_" + prefix + "LLM_" + i + "_"
				if r.IntN(6) > 0 {
					env = append(env, base+"PROVIDER="+names[r.IntN(len(names))])
				}
				if r.IntN(8) > 0 {
					env = append(env, base+"API_KEY=k"+i)
				}
				for range r.IntN(3) {
					env = append(env, base+suffixes[r.IntN(len(suffixes))]+"="+randomValues[r.IntN(len(randomValues))])
				}
			}
		}
		if compareChainEnv(t, o, env) {
			accepted++
		}
	}
	t.Logf("members: %d of %d environments accepted", accepted, n)
}

// TestOracleLLMStrategy compares written and random strategies: values, and refusals with their text.
func TestOracleLLMStrategy(t *testing.T) {
	o := startOracle(t)
	cases := []string{
		"", "  ", "failover", "{", `{"mode":"failover"`, "[]", "3", `"failover"`, "null", "true", "1.5", "{}",
		` {"mode":"failover"} `, `{"mode":"round-robin"}`, `{"mode":"round-robin","weights":[3,1]}`,
		`{"mode":"Failover"}`, `{"mode":"it's"}`, `{"mode":null}`, `{"mode":1}`, `{"mode":""}`,
		`{"mode":"failover","weights":[1]}`, `{"mode":"failover","weights":null,"routes":null}`,
		`{"mode":"round-robin","weights":[]}`, `{"mode":"round-robin","weights":[1,0]}`, `{"mode":"round-robin","weights":[1,true,1.0,"2",null]}`,
		`{"mode":"round-robin","weights":{"a":1}}`, `{"mode":"round-robin","routes":[]}`,
		`{"mode":"metadata"}`, `{"mode":"metadata","routes":[]}`, `{"mode":"metadata","routes":[{"key":"tier","value":"gold","member":1}]}`,
		`{"mode":"metadata","routes":[{"key":"","value":"","member":-1}]}`, `{"mode":"metadata","routes":[{"membr":1,"zz":2}]}`,
		`{"mode":"metadata","routes":[{"key":1,"value":true,"member":true}]}`, `{"mode":"metadata","routes":["a",{},null]}`,
		`{"mode":"metadata","routes":"a"}`, `{"mode":"metadata","weights":[1],"routes":[]}`,
		`{"mode":"failover","cooldown_seconds":0}`, `{"mode":"failover","cooldown_seconds":-1}`, `{"mode":"failover","cooldown_seconds":1.0}`,
		`{"mode":"failover","cooldown_seconds":null}`, `{"mode":"failover","cooldown_seconds":"60"}`, `{"mode":"failover","cooldown_seconds":7200}`,
		`{"cooldown_seconds":-5,"mode":"x","extra":1,"wieghts":[]}`, `{"mode":"failover","mode":"metadata"}`, `{"mode":"failover",}`, `{"mode":"bad\n'q\""}`,
		`{"mode":"failover","cooldown_seconds":NaN}`, "\u00a0{\"mode\":\"failover\"}\u00a0", `{'mode':'failover'}`,
	}
	r := rand.New(rand.NewPCG(20261222, 2))
	pick := func(l ...string) string { return l[r.IntN(len(l))] }
	scalar := func() string { return pick("1", "2", "0", "-1", "true", "1.0", `"a"`, `""`, "null", "[]", "{}", "[1]") }
	for range 1200 {
		var parts []string
		add := func(k, v string) { parts = append(parts, `"`+k+`":`+v) }
		if r.IntN(12) > 0 {
			add("mode", pick(`"failover"`, `"round-robin"`, `"round-robin"`, `"metadata"`, `"metadata"`, scalar()))
		}
		if r.IntN(3) == 0 {
			add("weights", pick("[1,2]", "["+scalar()+","+scalar()+"]", scalar()))
		}
		if r.IntN(3) == 0 {
			add("routes", pick(`[{"key":"k","value":"v","member":1}]`, `[{"key":`+scalar()+`,"value":`+scalar()+`,"member":`+scalar()+`}]`,
				`[{"key":"k","value":"v","member":0},`+scalar()+`]`, `[{"value":"v","x":1}]`, scalar()))
		}
		if r.IntN(4) == 0 {
			add("cooldown_seconds", scalar())
		}
		if r.IntN(10) == 0 {
			add("colour", scalar())
		}
		r.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
		cases = append(cases, "{"+strings.Join(parts, ",")+"}")
	}
	accepted := 0
	for i, v := range cases {
		if compareChainEnv(t, o, []string{"HINDSIGHT_API_LLM_API_KEY=k", "HINDSIGHT_API_" + chainPrefixes[i%len(chainPrefixes)] + "LLM_STRATEGY=" + v}) {
			accepted++
		}
	}
	t.Logf("strategies: %d of %d accepted", accepted, len(cases))
}
